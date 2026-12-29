package main

import (
	"context"
	"os"
	"sync"
	"time"

	"k8s.io/client-go/metadata"

	"kuso/server/internal/audit"
	"kuso/server/internal/buildcontroller"
	"kuso/server/internal/builds"
	"kuso/server/internal/errorscan"
	"kuso/server/internal/health"
	"kuso/server/internal/helmhistory"
	httpsrv "kuso/server/internal/http"
	"kuso/server/internal/instancepg"
	"kuso/server/internal/kube"
	"kuso/server/internal/leader"
	"kuso/server/internal/nodejoin"
	"kuso/server/internal/platformdrift"
	"kuso/server/internal/platformharden"
	"kuso/server/internal/runs"
	"kuso/server/internal/secretguard"
	"kuso/server/internal/serverstate"
	"kuso/server/internal/updater"
	"kuso/server/internal/verdict"
	"kuso/server/internal/version"
)

// startBuildController installs the build informers and the leader check
// they and the notify dispatcher read.
func (cp *controlPlane) startBuildController(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	// Singleton workers. The build poller, daily cleanup, finalizer
	// sweep, preview cleanup, error scanner, health watcher, and
	// platform-harden one-shot all mutate cluster state in ways
	// that aren't safe to run from multiple replicas (double-
	// promote builds, double-emit notify events, double-archive
	// logs, race on cleanup deletes). They live behind a kube
	// Lease lock so exactly one pod runs them at a time. Set
	// KUSO_DISABLE_LEADER_ELECTION=true on single-replica
	// installs that want every singleton to run unconditionally;
	// the readyz probe still serves traffic during election
	// contests so requests aren't blocked on lease acquisition.
	cp.notifyDisp.SetLeaderHook(func() bool {
		// Single-replica installs (KUSO_DISABLE_LEADER_ELECTION) skip
		// election entirely; in that mode treat the local replica as
		// always-leader so webhooks still flow.
		if os.Getenv("KUSO_DISABLE_LEADER_ELECTION") == "true" {
			return true
		}
		return cp.leaderActive.Load()
	})

	// Install informer handlers for build controller + reaper
	// ONCE at boot. The Service.Start is idempotent (sync.Once)
	// and the per-event work is gated on leaderActive — so the
	// handler exists across the whole process lifetime but only
	// the lease holder reconciles. Doing this here instead of
	// inside startSingletons fixes the cross-leader-tenure
	// handler-accumulation bug: a flapping lease used to attach
	// a fresh handler every acquire, each holding its own
	// `running` map, producing N parallel reconciles per CR
	// event after N flaps.
	if kc.Cache != nil {
		if os.Getenv("KUSO_BUILD_CONTROLLER_DISABLED") != "true" {
			cp.buildCtrl = &buildcontroller.Service{
				Kube:         kc,
				Cache:        kc.Cache,
				Namespace:    cp.namespace,
				Logger:       logger,
				LeaderActive: &cp.leaderActive,
			}
			cp.buildCtrl.Start(ctx)
		}
	}
}

// electSingletons runs startSingletons while this replica holds the lease.
func (cp *controlPlane) electSingletons(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	if os.Getenv("KUSO_DISABLE_LEADER_ELECTION") == "true" {
		// Replicas=1 escape hatch: skip the lease lock and start
		// every singleton against the parent ctx. Use only for
		// single-replica deploys that don't want a Lease object
		// in their kube namespace.
		cp.startSingletons(ctx)
	} else {
		go leader.RunWhenLeader(ctx, leader.Config{
			Namespace: cp.namespace,
			LockName:  "kuso-server-singletons",
			Identity:  os.Getenv("HOSTNAME"),
			Client:    kc.LeaseClient(),
			Logger:    logger,
			Run:       cp.startSingletons,
		})
	}
}

// startSingletons starts the kuso-server-singletons loops for one lease
// tenure.
func (cp *controlPlane) startSingletons(workCtx context.Context) {
	gen := cp.singletonsTenure.begin(func() { cp.leaderActive.Store(true) })
	// Liveness registry for THIS lease's ticking loops (runs-poller,
	// errorscan, health, instancepg). Each is registered next to its
	// own start guard below with the SAME "register only when it will
	// run+beat" discipline the cluster-singletons lease uses: the
	// registration lives inside the KUSO_*_DISABLED guard, so a
	// disabled loop is never enrolled and can't false-fail /healthz.
	// Drop only THIS lease's loops on cancel — a blanket
	// UnregisterLoops() would strand the sibling cluster-singletons
	// lease's loops in the shared process-global registry.
	//
	// EXCLUSIONS (registered by neither this closure nor liveness):
	//   - platformharden.Run — NOT a loop. It applies hardening once
	//     and returns, so it can't stamp a fixed-interval heartbeat;
	//     enrolling it would guarantee a false "stuck" the moment it
	//     finishes. Correctly left out.
	//   - updaterSvc.Run + the one-shot boot migrations
	//     (log-partition, shared-env-keys, subscribed-addons),
	//     preview/finalizer/daily cleanup — out of this remediation's
	//     scope; left as-is.
	cp.startLeaderRepairs(workCtx)
	cp.startBuildPoller(workCtx, gen)
	cp.startHealth(workCtx)
	cp.startSweeps(workCtx)
	cp.startSpecRepairs(workCtx)
	cp.startScanners(workCtx)
	cp.singletonsTenure.endWith(workCtx, gen, func() {
		serverstate.UnregisterLoop(
			serverstate.LoopRunsPoller,
			serverstate.LoopErrorScan,
			serverstate.LoopHealth,
			serverstate.LoopInstancePG,
			serverstate.LoopAuditCheckpoint,
		)
	})
}

// startLeaderRepairs starts the updater and picks up what the last leader
// left half done.
func (cp *controlPlane) startLeaderRepairs(workCtx context.Context) {
	logger := cp.logger
	// Updater poll loop: leader-only. Every replica used to run
	// it, so an N-replica deploy made N GitHub calls per tick
	// against one shared rate limit and raced N operator-
	// Deployment patches. The updater's HTTP surface still works
	// on every replica — only this loop is gated.
	if cp.updaterSvc != nil {
		cp.goSafe(logger, "updater", func() { cp.updaterSvc.Run(workCtx) })
	}
	// Just became leader: sweep every in-flight KusoBuild once so a
	// build created during the ~15s lease transfer (when both the
	// outgoing and incoming leader skip its Add event) gets its Job
	// rendered now, instead of stalling until the informer's 10-min
	// resync. Idempotent — reconcile no-ops when the Job exists.
	if cp.buildCtrl != nil {
		cp.buildCtrl.ResyncActive(workCtx)
	}
	// Resume interrupted preview-DB clone seeds. seedAsync runs in a
	// plain goroutine with in-memory state; a restart between clone
	// creation and seed completion used to strand a half-seeded (empty)
	// clone until the next PR resync. Clones still carrying the
	// seed-pending annotation get their seed re-kicked here; ones whose
	// seed Job already succeeded just get the stale marker cleared.
	// Leader-gated like the other singleton sweeps so multi-replica
	// installs don't double-seed, and idempotent across acquisitions.
	cp.goSafe(logger, "resume-pending-seeds", func() { cp.envAddonCloner.RunSeedResume(workCtx) })
	// One-shot backfills for addon state written before two fixes:
	// named-env clones missing their source annotation, and
	// instance-backed conn Secrets in custom project namespaces
	// that still carry a bare (unresolvable) instance host.
	// Idempotent; leader-gated so replicas don't race the writes.
	if cp.addonSvc != nil {
		cp.goSafe(logger, "addon-boot-heal", func() {
			hl := logger.With("component", "addon-boot-heal")
			if n, err := cp.addonSvc.HealCloneSourceAnnotations(workCtx, hl); err != nil {
				hl.Warn("clone source backfill", "stamped", n, "err", err)
			} else {
				hl.Info("clone source backfill done", "stamped", n)
			}
			if n, err := cp.addonSvc.HealInstanceConnHosts(workCtx, hl); err != nil {
				hl.Warn("instance conn host heal", "healed", n, "err", err)
			} else {
				hl.Info("instance conn host heal done", "healed", n,
					"note", "consuming pods pick up rewritten hosts on their next restart")
			}
		})
	}
	// Control-plane DB outages, reported once it is back. Not in the
	// liveness registry: it beats on no fixed tick.
	cp.goSafe(logger, "db-outage-report", func() {
		httpsrv.ReportDBOutages(workCtx, cp.notifyDisp.EmitDurable, 5*time.Second)
	})
	// Variables Secrets deleted outside kuso: put back, and say so.
	// Not in the liveness registry: it beats on no fixed tick.
	cp.goSafe(logger, "secretguard", func() {
		(&secretguard.Guard{
			Kube: cp.kubeClient, Namespace: cp.namespace, Notify: cp.notifyDisp,
			Logger:          logger.With("component", "secretguard"),
			MissingFromCopy: cp.projSvc.VarsMissingFromCopy,
		}).Run(workCtx)
	})
}

// startBuildPoller starts the poller, which readyz watches while leading.
func (cp *controlPlane) startBuildPoller(workCtx context.Context, gen uint64) {
	logger := cp.logger
	// Tell readyz this pod is leading AND running the poller, so
	// it enforces the poller heartbeat. Only set when the poller
	// is actually enabled — otherwise readyz would expect a beat
	// that never comes. Cleared on lease loss.
	pollerEnabled := os.Getenv("KUSO_BUILD_POLLER_DISABLED") != "true"
	if pollerEnabled {
		serverstate.SetLeading(true)
	}
	go func() {
		<-workCtx.Done()
		cp.singletonsTenure.end(gen, func() {
			cp.leaderActive.Store(false)
			serverstate.SetLeading(false)
		})
	}()
	if pollerEnabled {
		buildPoller := cp.newBuildPoller()
		cp.activeBuildPoller.Store(buildPoller)
		cp.goSafe(logger, "build-poller", func() { buildPoller.Run(workCtx) })
	}
}

// newBuildPoller builds the poller of one singletons tenure.
func (cp *controlPlane) newBuildPoller() *builds.Poller {
	kc, logger := cp.kubeClient, cp.logger
	buildPoller := &builds.Poller{
		Svc: cp.buildSvc,
		// 5s tick. With BuildKit's warm-cache path
		// completing in 15-25s, a 30s interval meant
		// the build finished before the poller ever
		// observed it Active — so the build CR's
		// phase annotation jumped pending → succeeded
		// and the UI showed PENDING throughout. 5s
		// gives us 3-5 observations during a typical
		// build, the cluster-list cost is one chunk
		// of API server cache per tick (negligible),
		// and the rare 8-min nixpacks build sees the
		// status badge update within seconds of going
		// running.
		Interval:      5 * time.Second,
		Logger:        logger,
		Notifier:      notifyAdapter{cp.notifyDisp},
		LogArchive:    buildArchiveAdapter{cp.database},
		ReleaseRunner: productionReleaseRunner(kc, cp.rehearsalSvc),
		// Pre-deploy snapshot: for opted-in services, snapshot
		// subscribed postgres addons before the release hook runs.
		Snapshotter: func() builds.Snapshotter {
			a := newSnapshotAdapter(kc, cp.namespace)
			a.addons.NSResolver = cp.nsResolver
			return &builds.PredeploySnapshotter{Kinds: a, Jobs: a}
		}(),
		// Image-retention sweep: untag build images past the
		// rollback window so the registry doesn't grow
		// unbounded. NewInClusterImageDeleter returns nil for
		// external-registry clusters → sweep self-disables.
		ImageDeleter: builds.NewInClusterImageDeleter(builds.RegistryHost),
		ImageRecords: imageRecordsAdapter{cp.database},
		// Build reuse copies a sibling's image between repos.
		ImageCopier: builds.NewInClusterImageCopier(builds.RegistryHost),
		// GitHub commit statuses; inert until ghBridge.set.
		CommitStatuses: cp.ghBridge,
		OnBuildCheck:   cp.bumpChecks.react,
	}
	// With deploy checks off no verdict ever replaces the
	// pending deploy check, so bump PRs would never go green.
	if !verdict.Disabled() {
		buildPoller.DeployVerdicts = cp.database
	}
	// Only a non-nil gate goes into the interface: a nil
	// *Gate there would read as "gate present" and panic.
	if cp.vulnGate != nil {
		buildPoller.VulnGate = cp.vulnGate
		buildPoller.VulnGateBlockOnTimeout = os.Getenv("KUSO_VULN_GATE_ON_TIMEOUT") == "block" || cp.vulnGate.FailClosed
	}
	return buildPoller
}

// startHealth starts the health watcher and the external heartbeat.
func (cp *controlPlane) startHealth(workCtx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	if os.Getenv("KUSO_HEALTH_DISABLED") != "true" {
		// Register in the liveness registry only inside the same guard
		// that starts it — the same "register only if it will run+beat"
		// discipline the cluster-singleton loops use. health.New always
		// sets Interval=HeartbeatInterval, so registration + beat agree.
		serverstate.RegisterLoop(serverstate.LoopHealth, health.HeartbeatInterval)
		cp.goSafe(logger, "health", func() {
			hw := health.New(kc, cp.namespace, cp.notifyDisp, logger)
			hw.Store = cp.database
			hw.Forecasts = cp.database
			hw.OpenAlerts = cp.database
			if cp.buildSvc != nil {
				hw.BuildBacklog = cp.buildSvc.QueueBacklog
			}
			hw.Run(workCtx)
		})
	}
	// Not registered in the liveness registry: a failing ping is
	// the external monitor's signal, not a reason to restart us.
	if hb := health.HeartbeatFromEnv(logger, cp.database.DB.PingContext); hb != nil {
		cp.goSafe(logger, "heartbeat", func() { hb.Run(workCtx) })
	}
}

// startSweeps starts the cleanup loops and cluster hardening.
func (cp *controlPlane) startSweeps(workCtx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	// Build controller moved out of startSingletons. It
	// installs informer handlers at boot (one-shot, gated
	// on leaderActive) — the previous shape registered a
	// fresh handler on every leader acquire, leaking N
	// handlers across N re-elections. See the LIFETIME
	// comments in internal/buildcontroller for the bug
	// we're avoiding.
	if os.Getenv("KUSO_PREVIEW_CLEANUP_DISABLED") != "true" {
		cp.goSafe(logger, "preview-cleanup", func() { runPreviewCleanup(workCtx, cp.projSvc, logger) })
	}
	if os.Getenv("KUSO_FINALIZER_SWEEP_DISABLED") != "true" {
		sweepNamespaces := func(c context.Context) []string {
			if cp.buildSvc == nil {
				return []string{cp.namespace}
			}
			return cp.buildSvc.ScanNamespaces(c)
		}
		cp.goSafe(logger, "finalizer-sweep", func() { runFinalizerSweep(workCtx, kc, sweepNamespaces, logger) })
	}
	// Fallback only: on helm-operator v1.42 just the newest
	// release Secret survives an upgrade, so there is normally
	// nothing to prune. KUSO_HELM_HISTORY_PRUNE=dryrun|on turns
	// the sweep on (keeps the newest KUSO_HELM_HISTORY_MAX per
	// release plus any deployed/pending one); default off.
	if pruneMode := helmhistory.ParseMode(os.Getenv("KUSO_HELM_HISTORY_PRUNE")); pruneMode != helmhistory.ModeOff && kc.Config != nil {
		if md, err := metadata.NewForConfig(kc.Config); err != nil {
			logger.Warn("helm history prune: metadata client", "err", err)
		} else {
			pruner := &helmhistory.Pruner{
				Meta: md,
				Mode: pruneMode,
				Keep: envInt("KUSO_HELM_HISTORY_MAX", helmhistory.DefaultKeep),
				Namespaces: func(c context.Context) []string {
					if cp.buildSvc == nil {
						return []string{cp.namespace}
					}
					return cp.buildSvc.ScanNamespaces(c)
				},
				Logger: logger.With("component", "helm-history"),
			}
			cp.goSafe(logger, "helm-history", func() { pruner.Run(workCtx) })
		}
	}
	cp.goSafe(logger, "controlplane-backup-key", func() {
		kctx, kcancel := context.WithTimeout(workCtx, 30*time.Second)
		defer kcancel()
		if created, err := kube.EnsureControlPlaneBackupKey(kctx, kc.Clientset, cp.namespace); err != nil {
			logger.Warn("control-plane backup key: ensure failed; CP dumps stay unencrypted", "err", err)
		} else if created {
			logger.Info("control-plane backup key created; export it with `kuso backup keys export`")
		}
	})
	cp.goSafe(logger, "ssh-keys", func() {
		kctx, kcancel := context.WithTimeout(workCtx, time.Minute)
		defer kcancel()
		if err := (nodejoin.KeyStore{DB: cp.database, Client: kc.Clientset, Namespace: cp.namespace}).CopyToSecrets(kctx); err != nil {
			logger.Warn("ssh keys: not all are copied to Secrets; tried again at the next start", "err", err)
		}
	})
	if os.Getenv("KUSO_DAILY_CLEANUP_DISABLED") != "true" {
		// Maintenance(): the janitor's bulk deletes run without the
		// request-path statement timeout.
		cp.goSafe(logger, "daily-cleanup", func() {
			runDailyCleanup(workCtx, cp.database.Maintenance(), cp.database.Maintenance().AsLogDB(), kc, cp.buildSvc, cp.namespace, logger)
		})
	}
	// Opt-in: convert the regular LogLine table to daily-
	// partitioned. Runs once on the leader; subsequent boots
	// detect the partitioned state and skip. The migration
	// holds an exclusive lock briefly during the rename + a
	// data copy in 100k-row batches; operators should set
	// the flag during a maintenance window. The chunked-DELETE
	// prune fallback continues to work for installs that
	// haven't opted in.
	if os.Getenv("KUSO_LOG_PARTITIONING") == "true" {
		cp.goSafe(logger, "log-partition-migration", func() {
			if err := cp.database.Maintenance().MigrateLogLineToPartitioned(workCtx, logger.With("component", "log-partition")); err != nil {
				logger.Error("log-partition migration stopped; the next start resumes it", "err", err)
			}
		})
	} else {
		cp.goSafe(logger, "log-partition-check", func() {
			if st, err := cp.database.Maintenance().LogPartitionState(workCtx); err == nil && st.CopyPending {
				logger.Warn("log-partition: an interrupted migration left lines in LogLine_legacy that search can't see; set KUSO_LOG_PARTITIONING=true to finish it")
			}
		})
	}
	if os.Getenv("KUSO_PLATFORM_HARDEN_DISABLED") != "true" {
		cp.goSafe(logger, "platformharden", func() {
			platformharden.Run(workCtx, kc, logger)
			platformharden.EnsureIngressLimits(workCtx, kc, logger)
			platformharden.RightSizeSingleNode(workCtx, kc, cp.namespace, logger)
		})
	}
}

// startSpecRepairs finishes interrupted writes and migrates old specs.
func (cp *controlPlane) startSpecRepairs(workCtx context.Context) {
	logger := cp.logger
	// Replays service saves whose env writes didn't all land. Not in
	// the heartbeat registry: a pass over a stuck cluster can outlast
	// its interval.
	if cp.projSvc != nil {
		cp.goSafe(logger, "propagation-repair", func() { cp.projSvc.RunPropagationRepair(workCtx) })
		// Env-group creates and deletes a server died in.
		cp.goSafe(logger, "env-group-ops", func() { cp.projSvc.RunEnvGroupOps(workCtx) })
		// Service renames a server died in, or couldn't undo.
		cp.goSafe(logger, "rename-repair", func() { cp.projSvc.RunRenameRepair(workCtx) })
	}
	if m := cp.historyMover(); m != nil {
		cp.goSafe(logger, "service-history", func() { m.Run(workCtx) })
	}
	// Likewise for addon adds and deletes cut off before every env of
	// the project had followed.
	if cp.addonSvc != nil {
		cp.goSafe(logger, "addon-mounts-repair", func() { cp.addonSvc.RunMountsRepair(workCtx) })
	}
	// Purges recycle bin items whose time is up. Not in the heartbeat
	// registry, for the reason propagation-repair isn't.
	if cp.binSvc.Enabled() {
		cp.goSafe(logger, "trash-purge", func() { cp.binSvc.Run(workCtx) })
	}
	if cp.cronSvc != nil {
		cp.goSafe(logger, "schedule-heal", func() { cp.cronSvc.HealSchedules(workCtx, logger.With("component", "schedule-heal")) })
	}
	cp.goSafe(logger, "platform-manifests", func() {
		cp.deliverPlatformManifests(workCtx)
	})
	// Per-service shared-secret subscription migration
	// (v0.16.11). Seeds spec.sharedEnvKeys for any service
	// still on the legacy "nil = mount all" path; idempotent
	// + bounded — finishes in seconds even for large clusters
	// since it only touches services where the field is nil.
	// Best-effort: failure on any one service doesn't fail the
	// migration; we just log and move on.
	if os.Getenv("KUSO_SHARED_ENV_KEYS_MIGRATION_DISABLED") != "true" {
		cp.goSafe(logger, "shared-env-keys-migration", func() {
			mctx, mcancel := context.WithTimeout(workCtx, 10*time.Minute)
			defer mcancel()
			cp.projSvc.MigrateLegacySharedEnvKeys(mctx, logger.With("component", "shared-env-keys-migration"))
		})
	}
	// Addon-mount subscription migration (v0.16.23). Seeds
	// spec.SubscribedAddons for any service still on the
	// legacy auto-mount-all path. Same shape as the shared-
	// env-keys migration — idempotent + bounded — runs after
	// the shared-env-keys one so both fields settle before the
	// env-CR pod rolls.
	if os.Getenv("KUSO_SUBSCRIBED_ADDONS_MIGRATION_DISABLED") != "true" {
		cp.goSafe(logger, "subscribed-addons-migration", func() {
			mctx, mcancel := context.WithTimeout(workCtx, 10*time.Minute)
			defer mcancel()
			cp.projSvc.MigrateLegacySubscribedAddons(mctx, logger.With("component", "subscribed-addons-migration"))
		})
	}
}

// deliverPlatformManifests updates the platform's own Deployments, CronJobs
// and ConfigMaps to this release. Without leader election a rolling update
// runs two servers at once, so it then takes a lease of its own.
func (cp *controlPlane) deliverPlatformManifests(workCtx context.Context) {
	logger := cp.logger.With("component", "platform-manifests")
	// Not cp.updaterSvc: it is nil when update checks are off, and a Job
	// started before that still counts.
	jobs := updater.New(cp.database, cp.kubeClient, cp.namespace, version.Version(), logger)
	d := &platformdrift.Deliverer{Kube: cp.kubeClient, Namespace: cp.namespace, Logger: logger, Busy: jobs.RollingImages,
		Builds: func(ctx context.Context) (int, error) { return buildsInFlight(ctx, cp.kubeClient) }}
	if os.Getenv("KUSO_DISABLE_LEADER_ELECTION") != "true" {
		d.Run(workCtx)
		return
	}
	leader.RunWhenLeader(workCtx, leader.Config{
		Namespace: cp.namespace,
		LockName:  "kuso-platform-delivery",
		Identity:  os.Getenv("HOSTNAME"),
		Client:    cp.kubeClient.LeaseClient(),
		Logger:    logger,
		Run:       d.Run,
	})
}

// startScanners starts error scanning, run tracking and audit checkpoints.
func (cp *controlPlane) startScanners(workCtx context.Context) {
	logger := cp.logger
	if os.Getenv("KUSO_ERRORSCAN_DISABLED") != "true" {
		serverstate.RegisterLoop(serverstate.LoopErrorScan, errorscan.HeartbeatInterval)
		cp.goSafe(logger, "errorscan", func() {
			(&errorscan.Scanner{
				DB:        cp.database,
				Logger:    logger,
				Interval:  errorscan.HeartbeatInterval,
				BatchSize: 500,
				// Batches grow with the backlog so one tick can
				// drain up to MaxLag (SCL-5).
				MaxBatchSize: 5000,
				TickBudget:   25 * time.Second,
				Pods:         cp.podKinds,
				OnSkip:       errorScanSkipNotifier(cp.notifyDisp),
			}).Run(workCtx)
		})
	}
	// Runs phase-write poller. Observes Job terminal
	// transitions and stamps run-phase / completedAt /
	// message annotations onto the parent KusoRun CR so
	// the UI + CLI can render "this run succeeded" vs
	// "this run failed with <msg>" without relying on raw
	// kube. Leader-gated by living inside startSingletons.
	if cp.runSvc != nil && os.Getenv("KUSO_RUNS_POLLER_DISABLED") != "true" {
		serverstate.RegisterLoop(serverstate.LoopRunsPoller, runs.HeartbeatInterval)
		cp.goSafe(logger, "runs-poller", func() {
			(&runs.Poller{
				Svc:          cp.runSvc,
				Interval:     runs.HeartbeatInterval,
				Logger:       logger.With("component", "runs-poller"),
				RunRetention: time.Duration(envInt("KUSO_RUN_RETENTION_DAYS", 7)) * 24 * time.Hour,
			}).Run(workCtx)
		})
	}
	// instance-pg reconciler: harvests the cluster PG addon's
	// conn Secret and writes the admin DSN into instance-secrets.
	// Leader-gated because the DSN write races across replicas;
	// the addon-CR read informs the same managed-addon state for
	// every replica, so the worker only needs to run once.
	if os.Getenv("KUSO_INSTANCEPG_DISABLED") != "true" && cp.instancePGSvc != nil {
		serverstate.RegisterLoop(serverstate.LoopInstancePG, instancepg.HeartbeatInterval)
		cp.goSafe(logger, "instancepg", func() { cp.instancePGSvc.Run(workCtx, 0) })
	}
	cp.goSafe(logger, "production-rule-notice", func() { announceProductionRule(workCtx, cp.database, cp.notifyDisp.Emit, logger) })
	// Audit hash-chain checkpoints go out through notify so the
	// chain heads exist somewhere the DB credentials can't reach.
	// Run beats every tick, including no-op ones.
	if cp.auditSvc.Enabled && !audit.CheckpointsDisabled() {
		serverstate.RegisterLoop(serverstate.LoopAuditCheckpoint, audit.CheckpointTick)
		cp.goSafe(logger, "audit-checkpoint", func() {
			(&audit.Checkpointer{
				Svc:      cp.auditSvc,
				Notify:   cp.notifyDisp,
				Interval: audit.CheckpointInterval(),
				Logger:   logger.With("component", "audit-checkpoint"),
			}).Run(workCtx)
		})
	}
}

// leaseTenure numbers leader-lease tenures. A tenure's cleanup runs in a
// goroutine woken by its workCtx; after a renew failure the elector can
// reacquire before that goroutine runs, and an unguarded cleanup would
// then switch off the NEW tenure (leaderActive=false, loops unregistered)
// until the next flap. end only acts if no newer tenure has begun.
type leaseTenure struct {
	mu  sync.Mutex
	gen uint64
}

func (t *leaseTenure) begin(start func()) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gen++
	if start != nil {
		start()
	}
	return t.gen
}

func (t *leaseTenure) end(gen uint64, cleanup func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.gen == gen {
		cleanup()
	}
}

// endWith ends the tenure once workCtx does. Call it after everything is
// started: a lease lost during a slow start would otherwise be cleaned up
// before the last loops registered, and nothing would remove those again.
func (t *leaseTenure) endWith(workCtx context.Context, gen uint64, cleanup func()) {
	go func() {
		<-workCtx.Done()
		t.end(gen, cleanup)
	}()
}
