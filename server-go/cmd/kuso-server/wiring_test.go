package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"maps"
	"net/http/httptest"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"kuso/server/internal/db"
	"kuso/server/internal/incidents"
	"kuso/server/internal/kube"
	"kuso/server/internal/serverstate"
)

const (
	everyReplica   = "every replica"
	singletons     = "kuso-server-singletons"
	clusterSingles = "kuso-server-cluster-singletons"
)

// wantLoops is every background task a fully enabled server starts, by the
// lease that gates it. The value is the liveness loop it beats for, "" for
// tasks that beat on no fixed tick. A new loop belongs here.
var wantLoops = map[string]map[string]string{
	everyReplica: {
		"notify": "", "jwt-secret-notice": "", "config": "", "podusage": "", "podusage-persist": "", "db-watch": "", "deferred-indexes": "",
		"heal-managed-secret-mounts": "", "heal-cron-egress": "", "heal-image-promoted-at": "", "warn-env-expansions": "",
		"heal-ingress-auth-markers": "", "heal-production-conn-refs": "", "heal-project-cron-secrets": "", "registry-addrs": "",
	},
	singletons: {
		"health":           serverstate.LoopHealth,
		"errorscan":        serverstate.LoopErrorScan,
		"runs-poller":      serverstate.LoopRunsPoller,
		"instancepg":       serverstate.LoopInstancePG,
		"audit-checkpoint": serverstate.LoopAuditCheckpoint,
		// The build poller has its own heartbeat (serverstate.SetLeading).
		"build-poller": "",
		"updater":      "", "resume-pending-seeds": "", "addon-boot-heal": "", "db-outage-report": "", "secretguard": "",
		"heartbeat": "", "preview-cleanup": "", "finalizer-sweep": "", "helm-history": "", "controlplane-backup-key": "", "ssh-keys": "",
		"daily-cleanup": "", "log-partition-migration": "", "platformharden": "", "propagation-repair": "", "env-group-ops": "",
		"rename-repair": "", "service-history": "", "schedule-heal": "", "addon-mounts-repair": "", "trash-purge": "", "platform-manifests": "",
		"shared-env-keys-migration": "", "subscribed-addons-migration": "", "production-rule-notice": "",
	},
	clusterSingles: {
		"nodemetrics":        serverstate.LoopNodeMetrics,
		"projectmetrics":     serverstate.LoopProjectMetrics,
		"nodewatch":          serverstate.LoopNodeWatch,
		"drift-repair":       serverstate.LoopDriftRepair,
		"uptime":             serverstate.LoopUptime,
		"deps":               serverstate.LoopDeps,
		"deploy-check":       serverstate.LoopDeployCheck,
		"vulnscan-sweep":     serverstate.LoopVulnScan,
		"scaledown":          serverstate.LoopScaledown,
		"activator-failover": serverstate.LoopActivatorFailover,
		"imagerelease":       serverstate.LoopImageRelease,
		"pkgupdates":         serverstate.LoopPkgUpdates,
		"cronwatch":          serverstate.LoopCronWatch,
		"logship":            serverstate.LoopLogship,
		"alerts":             serverstate.LoopAlerts,
		"backuphealth":       serverstate.LoopBackupHealth,
		"volbackup":          serverstate.LoopVolumeBackup,
		"incidents":          serverstate.LoopIncidents,
		"remediate":          serverstate.LoopAutoRemediate,
		"envisolation-sync":  "", "vulnscan-worker": "", "drains": "", "backupsecret-heal": "", "backup-scoped-keys": "",
		"backupgate": "", "backup-jobs": "", "restore-finisher": "", "restore-tests": "", "clusterstate": "", "registrybackup": "", "credential-recovery": "",
		"collation-watch": "", "addon-upgrade": "", "addon-workload-heal": "", "rehearsals": "", "pitr": "", "host-claim-audit": "",
	},
}

// optionalNil are the dependencies production leaves nil on purpose.
var optionalNil = map[string]string{
	"cp.bumpChecks.deps.Beat":           "defaults to the liveness heartbeat",
	"cp.bumpChecks.deps.Now":            "defaults to time.Now",
	"cp.rehearsalSvc.Now":               "defaults to time.Now",
	"cp.upgradeSvc.Now":                 "defaults to time.Now",
	"cp.vulnGate.Now":                   "defaults to time.Now",
	"cp.vulnGate.Digests.HTTP":          "defaults to its own client",
	"cp.projSvc.Images.Checker":         "nil works",
	"cp.projSvc.Promotions.Remote.HTTP": "defaults to its own client",
	"cp.projSvc.Promotions.CI.glCI":     "built on first use",
	"cp.ghDeps.Dispatcher.WriteAccess":  "nil asks GitHub",
	"cp.rehearsalSvc.Runner.Rehearsals": "a rehearsal doesn't wait for one",

	"buildPoller.Snapshotter.Kinds.addons.CloneForEnv":    "the snapshotter only reads addons",
	"buildPoller.Snapshotter.Kinds.addons.MountsChanged":  "the snapshotter only reads addons",
	"buildPoller.Snapshotter.Kinds.addons.RecordRevision": "the snapshotter only reads addons",
}

// startedLoops records goSafe calls instead of running them, by the lease
// whose callback made the call.
type startedLoops struct {
	mu sync.Mutex
	by map[string][]string
}

func (s *startedLoops) goSafe(_ *slog.Logger, name string, _ func()) {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	gate, elected := everyReplica, false
	for {
		f, more := frames.Next()
		switch {
		case strings.HasSuffix(f.Function, ").startSingletons"):
			gate = singletons
		case strings.HasSuffix(f.Function, ").startKubeSingletons"):
			gate = clusterSingles
		case strings.HasPrefix(f.Function, "kuso/server/internal/leader."):
			elected = true
		}
		if !more {
			break
		}
	}
	if gate != everyReplica && !elected {
		gate += " without holding the lease"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.by[gate] = append(s.by[gate], name)
}

func (s *startedLoops) names(gate string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(slices.Values(s.by[gate]))
}

// The whole of start() runs here, against a fake cluster and the test
// database, with only the loop bodies left out: a service that isn't handed
// on, or a loop that no longer starts or moved out from under its lease,
// otherwise just stops a feature silently.
func TestWiring(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	database, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"JWT_SECRET":                strings.Repeat("0f1e2d3c", 8),
		"GITHUB_APP_ID":             "1",
		"GITHUB_APP_PRIVATE_KEY":    string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		"HOSTNAME":                  "wiring-test",
		"KUSO_HEARTBEAT_URL":        "http://127.0.0.1:1/",
		"KUSO_HELM_HISTORY_PRUNE":   "on",
		"KUSO_LOG_PARTITIONING":     "true",
		"KUSO_BUILD_MAX_CONCURRENT": "2",
	} {
		t.Setenv(k, v)
	}

	lists := map[schema.GroupVersionResource]string{
		{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}: "CustomResourceDefinitionList",
	}
	for _, gvr := range []schema.GroupVersionResource{kube.GVRProjects, kube.GVRServices, kube.GVREnvironments, kube.GVRAddons, kube.GVRBuilds, kube.GVRCrons, kube.GVRRuns} {
		lists[gvr] = "KusoList"
	}
	kc := &kube.Client{
		Clientset: kfake.NewClientset(),
		Dynamic:   dynamicfake.NewSimpleDynamicClientWithCustomListKinds(kruntime.NewScheme(), lists),
		Config:    &rest.Config{Host: "http://127.0.0.1:1"},
	}
	started := &startedLoops{by: map[string][]string{}}
	cp := &controlPlane{
		namespace:     "kuso",
		logger:        slog.New(slog.DiscardHandler),
		goSafe:        started.goSafe,
		newKubeClient: func() (*kube.Client, error) { return kc, nil },
	}
	handler := &swapHandler{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	jwtSecret, previous := cp.newIssuer()
	cp.useDatabase(database)
	cp.wireIssuer()
	cp.start(ctx, ctx, handler, ":0", jwtSecret, previous)

	waitFor(t, "both leases to start their loops", func() bool {
		return len(started.names(singletons)) >= len(wantLoops[singletons]) &&
			len(started.names(clusterSingles)) >= len(wantLoops[clusterSingles])
	})

	t.Run("loops", func(t *testing.T) {
		for gate, want := range wantLoops {
			if got, want := started.names(gate), slices.Sorted(maps.Keys(want)); !slices.Equal(got, want) {
				t.Errorf("%s: missing %v, unexpected %v", gate, without(want, got), without(got, want))
			}
		}
		for gate, names := range started.by {
			if wantLoops[gate] == nil {
				t.Errorf("loops started %s: %v", gate, names)
			}
		}
	})
	t.Run("heartbeats", func(t *testing.T) {
		var want, got []string
		for _, loops := range wantLoops {
			for _, beat := range loops {
				if beat != "" {
					want = append(want, beat)
				}
			}
		}
		for _, l := range serverstate.LoopStaleness() {
			got = append(got, l.Name)
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("registered for liveness: missing %v, unexpected %v", without(want, got), without(got, want))
		}
		if _, leading := serverstate.PollerStuckFor(); !leading {
			t.Error("readyz doesn't enforce the build poller heartbeat")
		}
	})
	t.Run("dependencies", func(t *testing.T) {
		// The client is the test's own fake.
		kubeVisit := visit{reflect.TypeOf(kc), reflect.ValueOf(kc).UnsafePointer()}
		c := wiringCheck{visited: map[visit]bool{kubeVisit: true}, nils: map[string]bool{}}
		c.walk("cp", reflect.ValueOf(cp))
		c.walk("deps", reflect.ValueOf(cp.routerDeps(ctx)))
		c.walk("buildPoller", reflect.ValueOf(cp.activeBuildPoller.Load()))
		c.walk("imageRelease", reflect.ValueOf(cp.newImageReleaseWatcher()))
		got := slices.Sorted(maps.Keys(c.nils))
		want := slices.Sorted(maps.Keys(optionalNil))
		if !slices.Equal(got, want) {
			t.Errorf("not wired: %v; in optionalNil but set or gone: %v", without(got, want), without(want, got))
		}
	})
	t.Run("incident agent image", func(t *testing.T) {
		if got := cp.incidentMgr.Spawner.(*incidents.KubeSpawner).AgentImage; got != incidents.DefaultAgentImage {
			t.Errorf("agent runs %s, want the image the release pins", got)
		}
	})
	t.Run("router", func(t *testing.T) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/projects", nil))
		if rec.Code != 401 {
			t.Errorf("GET /api/projects without a token = %d, want 401 from the router", rec.Code)
		}
	})

	cancel()
	waitFor(t, "lost leases to leave the liveness registry", func() bool {
		_, leading := serverstate.PollerStuckFor()
		return len(serverstate.LoopStaleness()) == 0 && !leading
	})
}

type visit struct {
	typ reflect.Type
	ptr unsafe.Pointer
}

// wiringCheck collects the paths of nil exported dependencies in the kuso
// structs reachable from its roots.
type wiringCheck struct {
	// Keyed by type too: a struct and its first field share an address.
	visited map[visit]bool
	nils    map[string]bool
}

func (c wiringCheck) walk(path string, v reflect.Value) {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.Kind() == reflect.Pointer {
			id := visit{v.Type(), v.UnsafePointer()}
			if c.visited[id] {
				return
			}
			c.visited[id] = true
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct || !strings.HasPrefix(v.Type().PkgPath(), "kuso/server/") {
		return
	}
	for i := range v.NumField() {
		f, field := v.Field(i), v.Type().Field(i)
		if !field.IsExported() && v.Type().PkgPath() != reflect.TypeFor[controlPlane]().PkgPath() {
			continue
		}
		switch f.Kind() {
		case reflect.Pointer, reflect.Interface, reflect.Func:
			name := path + "." + field.Name
			if f.IsNil() {
				c.nils[name] = true
				continue
			}
			c.walk(name, f)
		}
	}
}

func without(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(s string) bool { return slices.Contains(b, s) })
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("timed out waiting for %s", what)
			return
		}
	}
}
