package main

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/buildcontroller"
	"kuso/server/internal/builds"
	"kuso/server/internal/config"
	"kuso/server/internal/crons"
	"kuso/server/internal/db"
	"kuso/server/internal/errorscan"
	ghpkg "kuso/server/internal/github"
	httpsrv "kuso/server/internal/http"
	"kuso/server/internal/incidents"
	"kuso/server/internal/instancepg"
	"kuso/server/internal/instancesecrets"
	"kuso/server/internal/kube"
	"kuso/server/internal/logs"
	"kuso/server/internal/notify"
	"kuso/server/internal/pgupgrade"
	"kuso/server/internal/podusage"
	"kuso/server/internal/previewdb"
	"kuso/server/internal/projects"
	"kuso/server/internal/projectsecrets"
	"kuso/server/internal/registryauth"
	"kuso/server/internal/rehearsal"
	"kuso/server/internal/runs"
	"kuso/server/internal/secrets"
	"kuso/server/internal/spec"
	"kuso/server/internal/status"
	"kuso/server/internal/trash"
	"kuso/server/internal/updater"
	"kuso/server/internal/version"
	"kuso/server/internal/vulnscan"
)

// controlPlane carries what the wiring steps in this package share. main
// builds it once, in order; nothing here is a global.
type controlPlane struct {
	namespace string
	logger    *slog.Logger
	// goSafe starts background work. A field so the wiring test can record
	// what would start, and under which lease, instead of running it.
	goSafe func(logger *slog.Logger, name string, fn func())
	// newKubeClient is kube.NewClient outside tests.
	newKubeClient func() (*kube.Client, error)

	database *db.DB
	logDB    *db.LogDB
	issuer   *auth.Issuer
	auditSvc *audit.Service

	notifyDisp *notify.Dispatcher
	bumpChecks *bumpBuildChecks
	// vulnGate is nil under the KUSO_VULNSCAN_DISABLED kill switch.
	vulnGate *vulnscan.Gate
	// Shared by logship (writes pod kinds) and errorscan (skips build and
	// release-hook lines). They hold different leases; on separate
	// replicas the scanner falls back to its heuristic.
	podKinds *errorscan.PodKinds

	// Everything down to updaterSvc stays nil without a kube client, except
	// ghBridge.
	kubeClient   *kube.Client
	nsResolver   *kube.ProjectNamespaceResolver
	projSvc      *projects.Service
	secSvc       *secrets.Service
	buildSvc     *builds.Service
	registryAuth *registryauth.Store
	// Commit statuses + wait-for-CI gate; bound to the GitHub client later.
	ghBridge          *githubBuildBridge
	logsSvc           *logs.Service
	cfgSvc            *config.Service
	statSvc           *status.Service
	addonSvc          *addons.Service
	upgradeSvc        *pgupgrade.Service
	rehearsalSvc      *rehearsal.Service
	cronSvc           *crons.Service
	runSvc            *runs.Service
	projectSecretSvc  *projectsecrets.Service
	instanceSecretSvc *instancesecrets.Service
	instancePGSvc     *instancepg.Service
	envAddonCloner    *previewdb.Cloner
	ghDeps            *httpsrv.GithubDeps
	previewDisp       *ghpkg.Dispatcher
	specRecon         *spec.Reconciler
	binSvc            *trash.Service
	updaterSvc        *updater.Service

	incidentMgr         *incidents.Manager
	incidentCfgProvider *incidents.DBConfigProvider
	usageStore          *podusage.Store

	// leaderActive flips on as long as this replica holds the lease,
	// off the moment leaderCtx is cancelled. The notify dispatcher
	// reads it on every webhook fan-out so multi-replica installs
	// don't deliver the same event N times to Slack/Discord.
	leaderActive     atomic.Bool
	buildCtrl        *buildcontroller.Service
	singletonsTenure leaseTenure
	clusterTenure    leaseTenure
	// The build poller of the current singletons tenure, so shutdown can
	// let its in-flight async promotions finish before cancelling them.
	activeBuildPoller atomic.Pointer[builds.Poller]
}

// goSafe starts fn in a goroutine with a panic guard.
//
// Every background loop here runs in its own goroutine, and an
// unrecovered panic in ANY goroutine kills the whole process — not just
// that loop. chimw.Recoverer only covers HTTP handler goroutines, so
// before this a nil-map or index panic in, say, the nodewatch tick took
// the entire API server down with it. With the default replicas: 1 that
// is a full control-plane outage until the kubelet restarts the pod.
//
// Recovering here deliberately does NOT restart the loop: a panicking
// loop would most likely panic again immediately, and a hot restart loop
// is worse than a stopped one. Instead the loop stays down and stops
// heartbeating, which the serverstate liveness registry already surfaces
// (/healthz goes unhealthy on a stale beat → the kubelet restarts the
// pod on a clean slate). The panic is logged with its stack first so the
// cause is recoverable from logs.
//
// name must match the serverstate loop name where one exists, so a
// logged panic can be tied to the heartbeat that subsequently goes
// stale.
func goSafe(logger *slog.Logger, name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				if logger != nil {
					logger.Error("background loop panicked; loop stopped (heartbeat will go stale)",
						"loop", name, "panic", r, "stack", string(debug.Stack()))
				}
			}
		}()
		fn()
	}()
}

// start wires the control plane on an open database, puts the router behind
// handler and starts the background work. ctx outlives sigCtx by the worker
// drain.
func (cp *controlPlane) start(ctx, sigCtx context.Context, handler *swapHandler, addr, jwtSecret string, previousJWTSecrets []string) {
	logger := cp.logger
	cp.auditSvc = audit.New(ctx, cp.database)

	jwtProblem := cp.checkJWTSecret(ctx, jwtSecret, previousJWTSecrets)
	cp.seedAdmin(ctx)
	if err := cp.database.EnsureDefaultAlertRules(ctx); err != nil {
		logger.Warn("alerts: seed default rules", "err", err)
	}
	cp.seedSessionSettings(ctx)
	cp.applyUserOverrides(ctx)

	cp.wireNotify(ctx, jwtProblem)
	cp.startLoginAttemptPruner(ctx)

	// Kube client is optional during early development — if config
	// resolution fails (no kubeconfig and no in-cluster), boot without
	// project routes rather than crash. The /healthz + /api/auth/login
	// surface still works for cutover smoke tests.
	if kc, err := cp.newKubeClient(); err != nil {
		logger.Warn("kube: client unavailable, project + secret + build + log routes disabled", "err", err)
	} else {
		cp.wireKube(ctx, kc)
	}

	cp.wireIncidents(ctx)
	cp.startUsageSampling(ctx)
	cp.goSafe(logger, "db-watch", func() { httpsrv.WatchDB(ctx, httpsrv.Deps{DB: cp.database, Logger: logger}, 5*time.Second) })
	handler.set(httpsrv.NewRouter(cp.routerDeps(ctx)))
	logger.Info("kuso-server listening", "addr", addr, "version", version.Version())

	// LogLine indexes are built CONCURRENTLY here, after the listener,
	// rather than in db.Open: on a large table the build outlasts the
	// startupProbe. sigCtx cancellation leaves an INVALID index that the
	// next boot drops and rebuilds.
	cp.goSafe(logger, "deferred-indexes", func() {
		if err := cp.database.BuildDeferredIndexes(sigCtx, logger.With("component", "deferred-indexes")); err != nil {
			logger.Warn("deferred index build failed; log search/alerts may be slow until next boot", "err", err)
		}
	})

	// nodemetrics, nodewatch, logship, and the alerts engine are all
	// singletons — they sample/scan cluster-wide state and write rows
	// keyed by (nodeName, ts). Two replicas would emit duplicate rows
	// (and double-fire alerts). They live under the leader lease too.
	// Contested here rather than next to startSingletons because they
	// need what wireIncidents built.
	if cp.kubeClient != nil {
		cp.electClusterSingletons(ctx)
	}
}
