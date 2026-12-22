package main

import (
	"context"
	"os"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/deps"
	"kuso/server/internal/kube"
	"kuso/server/internal/metrics"
	"kuso/server/internal/nodejoin"
	"kuso/server/internal/notify"
	"kuso/server/internal/podreason"
	"kuso/server/internal/secretflow"
	"kuso/server/internal/serverstate"
)

// wireKube builds every service that needs the cluster, starts the
// per-replica workers and contests the singletons lease.
func (cp *controlPlane) wireKube(ctx context.Context, kc *kube.Client) {
	cp.useKubeClient(ctx, kc)
	cp.checkCRDs(ctx)
	cp.startKubeCache()
	cp.prepareNamespaces(ctx)
	cp.wireServices(ctx)
	cp.startConfigAndUpdater(ctx)
	cp.startBuildController(ctx)
	cp.electSingletons(ctx)
	cp.wirePreviews(ctx)
	cp.wireGithubApp()
}

// useKubeClient hands the client to everything that reads the cluster.
func (cp *controlPlane) useKubeClient(ctx context.Context, kc *kube.Client) {
	// Single resolver shared across services so all the per-project
	// namespace lookups hit the same cache. Empty spec.namespace
	// resolves to the home ns, preserving existing single-tenant
	// behaviour without per-call overhead.
	kc.ProjectNamespace = cp.namespace
	secretflow.Install(kc)
	cp.kubeClient = kc
	cp.bumpChecks.requestRun = func(ctx context.Context, project, service string) error {
		return deps.RequestRun(ctx, kc, cp.namespace, project, service)
	}
	// SSH host-key pins for node join must outlive this pod.
	nodejoin.SetKnownHostStore(&nodejoin.SecretKnownHosts{Client: kc.Clientset, Namespace: cp.namespace})
	// Lets the platform-alert fallback page after a restart that
	// happened while the control-plane Postgres was down.
	cp.notifyDisp.SetChannelSnapshotStore(ctx, &notify.SecretChannelSnapshot{Client: kc.Clientset, Namespace: cp.namespace})
	// Runtime gauges for /metrics: DB pool in-use/idle/open and
	// build queue depth + running pods. Pool stats are free
	// (sql.DB.Stats); build stats come from a cluster-wide list
	// cached for 10s so each Prometheus scrape doesn't issue two
	// list calls. Idempotent — registers once per process.
	metrics.RegisterWithMigrations(cp.database.DB, cp.database, kc, 10*time.Second)
}

// checkCRDs reports missing CRDs and degrades the server on stale ones.
func (cp *controlPlane) checkCRDs(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	// CRD preflight: if any of the six kuso CRDs is missing the
	// helm-operator silently no-ops on every reconcile and
	// rendered Ingress / Service / StatefulSet never appears.
	// Log a loud warning at startup so the operator notices
	// before they hit the dashboard. We don't fail boot — the
	// auto-updater's CRD flow may still be in progress.
	if missing := preflightCRDs(ctx, kc); len(missing) > 0 {
		logger.Warn("CRDs missing from cluster — operator will silently no-op", "missing", missing,
			"hint", "kubectl apply -f https://github.com/sislelabs/kuso/releases/download/<version>/crds.yaml")
		// Fail-closed mode for production / strict installs:
		// KUSO_REQUIRE_CRDS=true makes the server refuse to
		// start when any CRD is missing. Off by default so
		// the auto-updater's CRD apply (which lags the image
		// flip by seconds) doesn't crash-loop the pod through
		// a perfectly recoverable transient.
		if os.Getenv("KUSO_REQUIRE_CRDS") == "true" {
			logger.Error("KUSO_REQUIRE_CRDS=true and CRDs are missing — refusing to start",
				"missing", missing)
			os.Exit(2)
		}
	}
	// Stale-CRD check: the auto-updater rolls the server image
	// but does NOT apply CRD changes — the operator does that by
	// hand. When a build embeds new spec fields the live CRD
	// doesn't carry yet, the apiserver silently prunes them on
	// write (the v0.7.x placement data-loss bug was caused by
	// exactly this). Refuse to take traffic until the operator
	// reapplies the latest CRDs.
	//
	// Missing CRDs (not present at all) are handled by
	// preflightCRDs above; this check only fires on present-but-
	// stale, which is the dangerous case.
	schemaCheckCtx, schemaCheckCancel := context.WithTimeout(ctx, 10*time.Second)
	mismatches, err := kc.CheckSchemas(schemaCheckCtx, nil)
	schemaCheckCancel()
	if err != nil {
		logger.Warn("schema preflight: probe failed; proceeding", "err", err)
	} else if len(mismatches) > 0 {
		// Filter out "(CRD not installed)" entries — those are
		// covered by preflightCRDs and don't indicate stale fields.
		var stale []kube.SchemaMismatch
		for _, m := range mismatches {
			if m.Field == "(CRD not installed)" {
				continue
			}
			stale = append(stale, m)
		}
		if len(stale) > 0 {
			logger.Error("CRDs present but stale — apiserver will silently prune fields this build expects to write",
				"mismatches", stale,
				"hint", "kubectl apply -f operator/config/crd/bases/")
			if os.Getenv("KUSO_ALLOW_STALE_CRDS") != "true" {
				// Record on package-level state so readyz returns
				// unready and write middleware refuses /api/*
				// mutations. We deliberately DO NOT os.Exit here:
				// crash-looping a pod with stale CRDs leaves the LB
				// shipping traffic to the old pod with no signal as
				// to why the rollout stalled. Coming up unready
				// gives the operator a banner in the SPA and a
				// useful readyz body for the LB drain.
				mismatchStrs := make([]string, len(stale))
				for i, m := range stale {
					mismatchStrs[i] = m.String()
				}
				serverstate.SetCRDStale(&serverstate.CRDStaleInfo{Mismatches: mismatchStrs})
				logger.Error("starting in degraded mode: readyz=unready, writes refused. apply latest CRDs to recover. override: KUSO_ALLOW_STALE_CRDS=true")
			}
		}
	}
}

// startKubeCache starts the shared informers.
func (cp *controlPlane) startKubeCache() {
	kc := cp.kubeClient
	// Shared informer cache over the six kuso CRDs. Keeps the
	// dashboard's read paths off the API server — one WATCH per
	// GVR instead of LIST-on-every-request. Reads against an
	// unsynced informer transparently fall back to the live API,
	// so no boot-time block.
	kc.EnableCache()
	kube.UseForServiceNames(kc.Cache)
	podreason.SetNodeSource(func() []*corev1.Node {
		nodes, _ := kc.Cache.ListNodes()
		return nodes
	})
}

// prepareNamespaces re-labels the home and project namespaces.
func (cp *controlPlane) prepareNamespaces(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	// Stamp the home namespace as kuso-managed on every boot. The
	// BuildKit NetworkPolicy (deploy/buildkitd.yaml) requires this
	// label on the build pod's namespace; install.sh writes it on
	// fresh installs but pre-existing namespaces from older kuso
	// versions never get it, breaking every build after upgrade
	// with BackoffLimitExceeded and no logs. Cheap, idempotent.
	//
	// Since v0.12.x's RBAC split, this call ALSO backfills the
	// kuso-server-managed-ns RoleBinding (LabelNamespaceManaged
	// internally calls ensureManagedNSBinding). Without that
	// binding the kuso-server SA's reduced ClusterRole can't
	// write Secrets into the home ns.
	if err := kc.LabelNamespaceManaged(ctx, cp.namespace); err != nil {
		logger.Warn("home namespace: label managed-by failed (builds may be blocked by BuildKit NetworkPolicy)",
			"ns", cp.namespace, "err", err)
	}
	// Re-ensure every project namespace on boot. EnsureNamespace
	// runs on Project.Create, but existing project namespaces
	// never see that code path again — so this sweep is the
	// upgrade-migration vehicle. It backfills:
	//   - the managed-ns RoleBinding (pre-RBAC-split installs;
	//     without it secret writes 403 forever), and
	//   - the PSA labels, healing namespaces stamped
	//     enforce=restricted by older versions — restricted
	//     rejected every build pod (clone/nixpacks-plan run as
	//     root by design) and would have rejected user service
	//     pods too. See pssLabels in internal/kube/namespaces.go.
	// The home namespace is deliberately excluded: it must carry
	// NO PSA labels (buildkitd runs privileged there) and gets
	// its managed-by label + binding from LabelNamespaceManaged
	// above. Best-effort + idempotent.
	if projects, err := kc.ListKusoProjects(ctx, cp.namespace); err == nil {
		seen := map[string]struct{}{cp.namespace: {}}
		for i := range projects {
			ns := projects[i].Spec.Namespace
			if ns == "" {
				continue
			}
			if _, dup := seen[ns]; dup {
				continue
			}
			seen[ns] = struct{}{}
			if err := kc.EnsureNamespace(ctx, ns); err != nil {
				logger.Warn("project namespace: boot re-ensure failed",
					"ns", ns, "err", err)
			}
		}
	} else {
		logger.Warn("project namespace backfill: list projects failed", "err", err)
	}
}

// preflightCRDs returns the kuso CRDs that DON'T exist on the cluster.
// Empty slice = all good. Errors during the lookup are treated as
// "present" — we don't want a transient apiserver hiccup to spam
// false alarms in the boot log.
func preflightCRDs(ctx context.Context, kc *kube.Client) []string {
	// Keep in sync with the CRD-apply loop in hack/install.sh and the
	// watched kinds in operator/watches.yaml. A kind the operator
	// watches but whose CRD isn't registered crashes the operator on
	// boot (cache-sync failure) — kusoruns was missing from both this
	// list and install.sh, so a fresh install crashlooped the operator
	// with no boot-log warning here to point at the cause.
	want := []string{
		"kusoprojects.application.kuso.sislelabs.com",
		"kusoservices.application.kuso.sislelabs.com",
		"kusoenvironments.application.kuso.sislelabs.com",
		"kusoaddons.application.kuso.sislelabs.com",
		"kusobuilds.application.kuso.sislelabs.com",
		"kusocrons.application.kuso.sislelabs.com",
		"kusoruns.application.kuso.sislelabs.com",
	}
	missing := []string{}
	gvr := schema.GroupVersionResource{
		Group:    "apiextensions.k8s.io",
		Version:  "v1",
		Resource: "customresourcedefinitions",
	}
	for _, name := range want {
		if _, err := kc.Dynamic.Resource(gvr).Get(ctx, name, metav1.GetOptions{}); err != nil {
			if apierrors.IsNotFound(err) {
				missing = append(missing, name)
			}
			// non-NotFound errors get treated as "present" — we
			// don't want a transient apiserver hiccup to spam.
		}
	}
	return missing
}

// kusoServerPeers counts Running kuso-server pods in ns from the pod
// informer. Returns 0 when the cache is cold, which callers treat as
// "no peers" (contest immediately).
func kusoServerPeers(kc *kube.Client, ns string) int {
	if kc == nil || kc.Cache == nil {
		return 0
	}
	pods, ok := kc.Cache.ListPodsByLabel(labels.SelectorFromSet(labels.Set{"app.kubernetes.io/name": "kuso-server"}))
	if !ok {
		return 0
	}
	n := 0
	for _, p := range pods {
		if p.Namespace == ns && p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil {
			n++
		}
	}
	return n
}
