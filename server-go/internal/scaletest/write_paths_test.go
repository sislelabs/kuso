// Package scaletest holds what one call may cost on a full cluster.
package scaletest

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"kuso/server/internal/addons"
	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
	"kuso/server/internal/projects"
	"kuso/server/internal/secretguard"
)

const (
	home = "kuso"
	crds = "/apis/application.kuso.sislelabs.com/v1alpha1/"

	fleetProjects = 100
	fleetServices = 5 // per project
	callers       = 20

	// headroom is well under what is left of the 614MiB GOMEMLIMIT at this
	// size (it idles at ~430).
	headroom = 100 << 20
)

type fixture struct {
	srv      *kubetest.Server
	kube     *kube.Client
	projects *projects.Service
	addons   *addons.Service
	builds   *builds.Service
}

func obj(kind, name, project string, labels map[string]any, spec map[string]any) map[string]any {
	lbls := map[string]any{kube.LabelProject: project}
	for k, v := range labels {
		lbls[k] = v
	}
	spec["project"] = project
	return map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": home, "labels": lbls},
		"spec":     spec,
	}
}

func seedService(srv *kubetest.Server, project, short string) {
	vars := make([]any, 30)
	for i := range vars {
		vars[i] = map[string]any{"name": fmt.Sprintf("VAR_%d", i), "value": strings.Repeat("v", 40)}
	}
	fqn := project + "-" + short
	secret := func(name, typ string, kb int) {
		srv.Put("/api/v1/secrets", map[string]any{"apiVersion": "v1", "kind": "Secret", "type": typ,
			"metadata": map[string]any{"name": name, "namespace": home}, "data": map[string]any{"v": strings.Repeat("QUFB", kb*256)}})
	}
	secret("sh.helm.release.v1."+fqn+".v1", "helm.sh/release.v1", 4)
	srv.Put("/api/v1/secrets", map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{"name": fqn + "-secrets", "namespace": home, "labels": map[string]any{kube.LabelProject: project, kube.LabelService: short}},
		"data":     map[string]any{"API_KEY": "QUFB"}})
	srv.Put(crds+"kusoservices", obj("KusoService", fqn, project, map[string]any{kube.LabelService: short, kube.LabelEnv: "production"},
		map[string]any{"runtime": "dockerfile", "port": int64(8080), "envVars": vars,
			"repo":             map[string]any{"url": "https://github.com/acme/" + project, "defaultBranch": "main"},
			"subscribedAddons": []any{"db0"}}))
	srv.Put(crds+"kusocrons", obj("KusoCron", fqn+"-nightly", project, map[string]any{kube.LabelService: fqn},
		map[string]any{"service": fqn, "schedule": "0 3 * * *", "env": vars}))
	for b := range 4 {
		o := obj("KusoBuild", fmt.Sprintf("%s-b%d", fqn, b), project, map[string]any{kube.LabelService: fqn, builds.LabelBuildState: builds.BuildStateDone},
			map[string]any{"service": fqn, "branch": "main", "ref": strings.Repeat(fmt.Sprint(b), 40), "done": true,
				"image": map[string]any{"repository": "reg/" + project + "/" + short, "tag": fmt.Sprintf("t%d", b)}})
		o["metadata"].(map[string]any)["annotations"] = map[string]any{builds.AnnBuildPhase: "succeeded"}
		srv.Put(crds+"kusobuilds", o)
	}
	for _, group := range []string{"production", "qa", "uat"} {
		o := obj("KusoEnvironment", fqn+"-"+group, project, map[string]any{kube.LabelService: short, kube.LabelEnv: group},
			map[string]any{"service": fqn, "kind": "production", "branch": "main", "port": int64(8080),
				"host":             fmt.Sprintf("%s-%s.%s.kuso.test", short, group, project),
				"image":            map[string]any{"repository": "reg/" + project + "/" + short, "tag": "t3"},
				"envVars":          vars,
				"subscribedAddons": []any{"db0"},
				"envFromSecrets":   []any{project + "-db0-conn", fqn + "-secrets"}})
		// What helm-operator leaves on an env: 11.5 of its 13.5 KB.
		o["status"] = map[string]any{"deployedRelease": map[string]any{"name": "x", "manifest": strings.Repeat("kind: Deployment\n", 680)}}
		srv.Put(crds+"kusoenvironments", o)
		secret("sh.helm.release.v1."+fqn+"-"+group+".v1", "helm.sh/release.v1", 16)
		secret(fqn+"-"+group+"-tls", "kubernetes.io/tls", 6)
	}
}

func seedProject(srv *kubetest.Server, project string) {
	srv.Put(crds+"kusoprojects", map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoProject",
		"metadata": map[string]any{"name": project, "namespace": home},
		"spec":     map[string]any{"defaultRepo": map[string]any{"url": "https://github.com/acme/" + project, "defaultBranch": "main"}},
	})
	for a := range 3 {
		srv.Put(crds+"kusoaddons", obj("KusoAddon", fmt.Sprintf("%s-db%d", project, a), project, nil, map[string]any{"kind": "postgres"}))
	}
}

// newFixture seeds 100 projects, 500 services, 1,500 envs, 300 addons, 500
// crons and 2,000 builds in one namespace, as a default install has them.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Setenv("KUSO_DOMAIN", "kuso.test")
	srv, cfg := kubetest.NewServer(t)
	for p := range fleetProjects {
		project := fmt.Sprintf("p%02d", p)
		seedProject(srv, project)
		for s := range fleetServices {
			seedService(srv, project, fmt.Sprintf("svc%d", s))
		}
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	k := &kube.Client{Clientset: cs, Dynamic: dyn, Config: cfg}
	k.Cache = kube.NewCache(k)
	k.Cache.Start()
	t.Cleanup(k.Cache.Stop)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if !k.Cache.WaitForSync(ctx) {
		t.Fatal("informers did not sync")
	}
	f := &fixture{srv: srv, kube: k, projects: projects.New(k, home), addons: addons.New(k, home), builds: builds.New(k, home)}
	f.projects.AddonConnSecrets = f.addons.ConnSecretsForProject
	f.projects.AutoMountConnSecrets = f.addons.AutoMountConnSecrets
	f.projects.ReferenceableConnSecrets = f.addons.ReferenceableConnSecrets
	f.projects.RefreshEnvAddons = f.addons.RefreshEnvScope
	return f
}

// cost is what callers parallel runs of one op take, per run.
type cost struct {
	alloc, peak int64
	calls       map[string]int
	total       int
}

func (f *fixture) measure(t *testing.T, run func(ctx context.Context, project string) error) cost {
	t.Helper()
	f.srv.Calls()
	debug.FreeOSMemory()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	// Collect often: what peaks is then what calls hold on to, which no
	// GOMEMLIMIT can take from them.
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	sent := f.srv.SentBytes()

	var top atomic.Uint64
	stop := make(chan struct{})
	var sampler sync.WaitGroup
	sampler.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			top.Store(max(top.Load(), m.HeapAlloc))
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	start := time.Now()
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			if err := run(ctx, fmt.Sprintf("p%02d", i)); err != nil {
				t.Errorf("%v", err)
			}
		})
	}
	wg.Wait()
	took := time.Since(start)
	close(stop)
	sampler.Wait()
	runtime.ReadMemStats(&after)

	c := cost{
		alloc: int64(after.TotalAlloc-before.TotalAlloc) / callers,
		peak:  int64(top.Load()) - int64(before.HeapAlloc),
		calls: f.srv.Calls(),
	}
	for _, n := range c.calls {
		c.total += n
	}
	c.total /= callers
	t.Logf("%.1f MB/call, heap peak +%d MB, %d KB sent/call, %d calls/call, %s %v",
		float64(c.alloc)/(1<<20), c.peak>>20, (f.srv.SentBytes()-sent)/callers>>10, c.total, took.Round(time.Millisecond), c.calls)
	return c
}

// TestWritePathsStayWithinMemory runs each write 20 at a time, each on a
// project of its own, next to 1,500 environments. A write that decodes the
// cluster allocates over 40 MB, and 20 of them killed a 768Mi server (S4-01).
func TestWritePathsStayWithinMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("seeds a full cluster")
	}
	f := newFixture(t)
	two := 2
	ops := []struct {
		name string
		// calls and mb are the apiserver round trips one write may make and
		// the megabytes it may allocate.
		calls, mb int
		run       func(ctx context.Context, project string) error
	}{
		{"create service", 25, 16, func(ctx context.Context, p string) error {
			_, err := f.projects.AddService(ctx, p, projects.CreateServiceRequest{Name: "added", Runtime: "dockerfile", Port: 8080})
			return err
		}},
		{"create environment", 35, 16, func(ctx context.Context, p string) error {
			_, err := f.projects.AddEnvironment(ctx, p, "svc1", projects.CreateEnvRequest{Name: "staging", Branch: "staging"})
			return err
		}},
		{"add domain", 25, 16, func(ctx context.Context, p string) error {
			_, err := f.projects.AddDomain(ctx, p, "svc2", projects.AddDomainRequest{Host: p + ".example.org"})
			return err
		}},
		{"add environment domain", 25, 16, func(ctx context.Context, p string) error {
			_, err := f.projects.AddEnvDomain(ctx, p, "svc2", "qa", p+"-qa.example.org", "")
			return err
		}},
		{"set variable", 40, 16, func(ctx context.Context, p string) error {
			_, err := f.projects.SetEnvVar(ctx, p, "svc0", "GREETING", projects.SetEnvVarRequest{Value: "hello"})
			return err
		}},
		{"set all variables", 40, 16, func(ctx context.Context, p string) error {
			return f.projects.SetEnv(ctx, p, "svc0", []projects.EnvVar{{Name: "URL", Value: "${{ svc1.URL }}"}})
		}},
		// What each variables write costs the leader 10s later (SC-1: it was a
		// sweep of the whole namespace, 2,001 calls).
		{"variables secret change sweep", 10, 4, func(ctx context.Context, p string) error {
			g := &secretguard.Guard{Kube: f.kube, Namespace: home}
			return g.SweepChanged(ctx, home, map[string]bool{p + "-svc0-secrets": true})
		}},
		{"deploy", 25, 16, func(ctx context.Context, p string) error {
			_, err := f.builds.Create(ctx, p, "svc3", builds.CreateBuildRequest{Ref: strings.Repeat("a", 40)})
			return err
		}},
		{"rollback", 25, 16, func(ctx context.Context, p string) error {
			_, err := f.builds.Rollback(ctx, p, "svc4", "production", p+"-svc4-b1", builds.RollbackOptions{})
			return err
		}},
		{"scale", 40, 16, func(ctx context.Context, p string) error {
			_, err := f.projects.PatchService(ctx, p, "svc0", projects.PatchServiceRequest{Scale: &projects.PatchScaleRequest{Min: &two}})
			return err
		}},
		{"create addon", 60, 26, func(ctx context.Context, p string) error {
			_, err := f.addons.Add(ctx, p, addons.CreateAddonRequest{Name: "cache", Kind: "redis"})
			return err
		}},
		{"delete addon", 40, 16, func(ctx context.Context, p string) error { return f.addons.Delete(ctx, p, "cache") }},
		{"clone env group", 150, 45, func(ctx context.Context, p string) error {
			_, err := f.projects.CreateEnvGroup(ctx, p, projects.CreateEnvGroupRequest{Name: "demo"})
			return err
		}},
		{"delete env group", 250, 45, func(ctx context.Context, p string) error { return f.projects.DeleteEnvGroup(ctx, p, "demo") }},
		{"delete environment", 60, 16, func(ctx context.Context, p string) error {
			return f.projects.DeleteEnvironment(ctx, p, p+"-svc1-uat")
		}},
		{"delete service", 80, 16, func(ctx context.Context, p string) error { return f.projects.DeleteService(ctx, p, "added") }},
		{"delete project", 300, 16, func(ctx context.Context, p string) error { return f.projects.Delete(ctx, p) }},
	}
	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			c := f.measure(t, op.run)
			if c.alloc > int64(op.mb)<<20 {
				t.Errorf("one call allocates %d MB, want at most %d", c.alloc>>20, op.mb)
			}
			if c.peak > headroom {
				t.Errorf("%d parallel calls grow the heap by %d MB, want at most %d", callers, c.peak>>20, headroom>>20)
			}
			if c.total > op.calls {
				t.Errorf("one call makes %d apiserver requests, want at most %d", c.total, op.calls)
			}
		})
	}
}
