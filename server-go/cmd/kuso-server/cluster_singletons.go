package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"k8s.io/client-go/metadata"

	"kuso/server/internal/addons"
	"kuso/server/internal/alerts"
	"kuso/server/internal/backupgate"
	"kuso/server/internal/backuphealth"
	"kuso/server/internal/backupjobs"
	"kuso/server/internal/backupscope"
	"kuso/server/internal/builds"
	"kuso/server/internal/clusterstate"
	"kuso/server/internal/cronwatch"
	"kuso/server/internal/deps"
	"kuso/server/internal/drains"
	"kuso/server/internal/driftrepair"
	"kuso/server/internal/envisolation"
	ghpkg "kuso/server/internal/github"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/imagerelease"
	"kuso/server/internal/incidents"
	"kuso/server/internal/kube"
	"kuso/server/internal/leader"
	"kuso/server/internal/logship"
	"kuso/server/internal/nodemetrics"
	"kuso/server/internal/nodewatch"
	"kuso/server/internal/notify"
	"kuso/server/internal/pitr"
	"kuso/server/internal/pkgupdates"
	"kuso/server/internal/projectmetrics"
	"kuso/server/internal/projects"
	"kuso/server/internal/reconcilehealth"
	"kuso/server/internal/registrybackup"
	"kuso/server/internal/remediate"
	"kuso/server/internal/reqlog"
	"kuso/server/internal/scaledown"
	"kuso/server/internal/serverstate"
	"kuso/server/internal/uptime"
	"kuso/server/internal/verdict"
	"kuso/server/internal/volbackup"
	"kuso/server/internal/vulnscan"
)

// electClusterSingletons runs startKubeSingletons while this replica
// holds the lease.
func (cp *controlPlane) electClusterSingletons(ctx context.Context) {
	logger := cp.logger
	if os.Getenv("KUSO_DISABLE_LEADER_ELECTION") == "true" {
		cp.startKubeSingletons(ctx)
	} else {
		go leader.RunWhenLeader(ctx, leader.Config{
			Namespace: cp.namespace,
			LockName:  "kuso-server-cluster-singletons",
			Identity:  os.Getenv("HOSTNAME"),
			Client:    cp.kubeClient.LeaseClient(),
			Logger:    logger,
			Run:       cp.startKubeSingletons,
			// Spread the two singleton groups across replicas so
			// adding a replica adds loop capacity (SCL-6).
			PreferNotHolding: "kuso-server-singletons",
			HasPeers:         func() bool { return kusoServerPeers(cp.kubeClient, cp.namespace) > 1 },
		})
	}
}

// startKubeSingletons starts the kuso-server-cluster-singletons loops for
// one lease tenure.
func (cp *controlPlane) startKubeSingletons(workCtx context.Context) {
	// Liveness heartbeat registry. Each singleton loop below stamps
	// a beat once per iteration (serverstate.LoopHeartbeat inside the
	// loop body); we register it here with the interval it actually
	// beats at so the /healthz + /readyz probes can derive per-loop
	// staleness thresholds. Registration is what makes the registry
	// leader-aware: only THIS lease-holder registers loops, so a
	// non-leader pod's probes never gate on loop health. On lease
	// loss (workCtx cancel) we UnregisterLoops so a former tenure's
	// stale beat can't linger. Loops that are event-driven or that
	// tick too rarely to be a fixed-interval liveness signal are
	// EXCLUDED — noted at their construction below.
	//
	// Conditionally-started loops (scaledown, logship) are registered
	// only when actually started, next to their guards — registering
	// a loop that never runs would false-flag it as permanently
	// stuck.
	// Drop only THIS lease's loops on cancel. A blanket
	// UnregisterLoops() would also strand the sibling
	// kuso-server-singletons lease's loops (runs-poller, errorscan,
	// health, instancepg) which register into the same process-global
	// registry. LoopScaledown is listed unconditionally —
	// UnregisterLoop ignores names that were never registered (the
	// KUSO_SCALEDOWN_DISABLED case), so it is safe either way.
	gen := cp.clusterTenure.begin(nil)
	cp.startNodeWatchers(workCtx)
	cp.startDriftWatchers(workCtx)
	depsRun := cp.startDeps(workCtx)
	cp.startDeployChecks(workCtx, depsRun)
	cp.startVulnScan(workCtx)
	cp.startScaledown(workCtx)
	cp.startImageRelease(workCtx)
	cp.startClusterAlerts(workCtx)
	cp.startBackupWatchers(workCtx)
	cp.startAddonWatchers(workCtx)
	cp.startRemediation(workCtx)
	cp.clusterTenure.endWith(workCtx, gen, func() {
		serverstate.UnregisterLoop(
			serverstate.LoopNodeMetrics,
			serverstate.LoopProjectMetrics,
			serverstate.LoopNodeWatch,
			serverstate.LoopScaledown,
			serverstate.LoopImageRelease,
			serverstate.LoopPkgUpdates,
			serverstate.LoopCronWatch,
			serverstate.LoopLogship,
			serverstate.LoopAlerts,
			serverstate.LoopBackupHealth,
			serverstate.LoopVolumeBackup,
			serverstate.LoopIncidents,
			serverstate.LoopAutoRemediate,
			serverstate.LoopUptime,
			serverstate.LoopDeployCheck,
			serverstate.LoopVulnScan,
			serverstate.LoopDriftRepair,
			serverstate.LoopActivatorFailover,
			serverstate.LoopDeps,
		)
	})
}

// startNodeWatchers samples node and project metrics and watches nodes.
func (cp *controlPlane) startNodeWatchers(workCtx context.Context) {
	logger := cp.logger
	serverstate.RegisterLoop(serverstate.LoopNodeMetrics, nodemetrics.SampleInterval)
	sampler := &nodemetrics.Sampler{DB: cp.database, Kube: cp.kubeClient, Logger: logger.With("component", "nodemetrics")}
	cp.goSafe(logger, "nodemetrics", func() { sampler.Run(workCtx) })
	serverstate.RegisterLoop(serverstate.LoopProjectMetrics, projectmetrics.SampleInterval)
	projectSampler := &projectmetrics.Sampler{DB: cp.database, Kube: cp.kubeClient, Logger: logger.With("component", "projectmetrics")}
	cp.goSafe(logger, "projectmetrics", func() { projectSampler.Run(workCtx) })
	serverstate.RegisterLoop(serverstate.LoopNodeWatch, nodewatch.DefaultTickInterval)
	watcher := &nodewatch.Watcher{
		Kube:   cp.kubeClient,
		Notify: cp.notifyDisp,
		Logger: logger.With("component", "nodewatch"),
	}
	cp.goSafe(logger, "nodewatch", func() { watcher.Run(workCtx) })
}

// startDriftWatchers watches live objects, env isolation and uptime.
func (cp *controlPlane) startDriftWatchers(workCtx context.Context) {
	logger := cp.logger
	if cp.addonSvc != nil && cp.kubeClient.Config != nil && !driftrepair.Disabled() {
		if md, err := metadata.NewForConfig(cp.kubeClient.Config); err != nil {
			logger.Warn("drift repair: metadata client", "err", err)
		} else {
			serverstate.RegisterLoop(serverstate.LoopDriftRepair, driftrepair.Interval)
			drift := &driftrepair.Watcher{
				Kube: cp.kubeClient, List: driftrepair.MetadataLister(md), Cached: cp.kubeClient.Cache.ObjectNames, Notify: cp.notifyDisp,
				Logger:     logger.With("component", "drift-repair"),
				OpenAlerts: cp.database.OpenAlerts,
				RepairAddon: func(ctx context.Context, a *kube.KusoAddon) error {
					_, err := cp.addonSvc.Repair(ctx, a.Spec.Project, addons.ShortName(a.Spec.Project, a.Name))
					return err
				},
			}
			cp.goSafe(logger, "drift-repair", func() { drift.Run(workCtx) })
		}
	}
	// Event-driven with a slow safety tick, so no heartbeat.
	isoSyncer := &envisolation.Syncer{
		Kube:     cp.kubeClient,
		HomeNS:   cp.namespace,
		Logger:   logger.With("component", "envisolation-sync"),
		Settings: cp.database,
	}
	cp.goSafe(logger, "envisolation-sync", func() { isoSyncer.Run(workCtx) })
	// Uptime checks: ping every production web service and notify
	// on down/recovered. Registered only when it will run and
	// beat, like scaledown.
	if !uptime.Disabled() {
		serverstate.RegisterLoop(serverstate.LoopUptime, uptime.Interval)
		uptimeWatcher := &uptime.Watcher{
			Cluster:   uptime.KubeCluster{Kube: cp.kubeClient},
			DB:        cp.database,
			Notify:    cp.notifyDisp,
			Namespace: cp.namespace,
			Logger:    logger.With("component", "uptime"),
		}
		cp.goSafe(logger, "uptime", func() { uptimeWatcher.Run(workCtx) })
	}
}

// startDeps starts dependency bumps and returns the worker, or nil.
func (cp *controlPlane) startDeps(workCtx context.Context) depsTrigger {
	logger := cp.logger
	// Dependency bumps: Renovate Jobs per GitHub App installation.
	// Needs the App to mint tokens, so it runs (and is registered)
	// only when the App is configured; it beats even when the
	// instance switch is off.
	var depsRun depsTrigger
	if cp.ghDeps != nil && cp.ghDeps.Client != nil && cp.cfgSvc != nil {
		serverstate.RegisterLoop(serverstate.LoopDeps, deps.TickInterval)
		depsWorker := &deps.Worker{
			Kube:      cp.kubeClient,
			Namespace: cp.namespace,
			Image:     deps.ImageFromEnv(),
			Author:    deps.DefaultAuthor,
			Settings:  func() deps.Settings { return deps.SettingsFrom(cp.cfgSvc.Settings()) },
			Mint:      cp.ghDeps.Client.MintDepsToken,
			Identity:  cp.ghDeps.Client.AppBotIdentity,
			Logger:    logger.With("component", "deps"),

			MissingPermissions: cp.ghDeps.Client.MissingDepsPermissions,
		}
		if cp.ghDeps.Cache != nil {
			depsCache := cp.ghDeps.Cache
			depsWorker.Installation = func(ctx context.Context, owner, repo string) (int64, error) {
				return ghpkg.ResolveInstallationForRepo(ctx, depsCache, owner, repo)
			}
		}
		depsRun = depsWorker
		cp.bumpChecks.setDeps(depsWorker)
		cp.goSafe(logger, "deps", func() {
			depsWorker.Run(workCtx)
			cp.bumpChecks.clearDeps(depsWorker)
		})
	}
	return depsRun
}

// startDeployChecks starts the deploy verdicts.
func (cp *controlPlane) startDeployChecks(workCtx context.Context, depsRun depsTrigger) {
	logger := cp.logger
	// Deploy checks: a verdict for every new version once its
	// window ends, the guard, and the PR report.
	if !verdict.Disabled() && cp.projSvc != nil && cp.buildSvc != nil {
		serverstate.RegisterLoop(serverstate.LoopDeployCheck, verdict.Interval)
		deployCheck := &verdict.Watcher{
			Cluster:     verdict.KubeCluster{Kube: cp.kubeClient},
			DB:          cp.database,
			Requests:    cp.logDB,
			Actions:     deployCheckActions{proj: cp.projSvc, builds: cp.buildSvc},
			Reporter:    &prReporter{gh: cp.ghBridge, builds: cp.buildSvc, kube: cp.kubeClient, db: cp.database, logger: logger.With("component", "pr-report"), deps: depsRun, notify: cp.notifyDisp},
			Bumps:       &bumpGuard{forge: bridgeForge{gh: cp.ghBridge}, builds: cp.buildSvc, notify: cp.notifyDisp, logger: logger.With("component", "bump-guard")},
			Notify:      cp.notifyDisp,
			Audit:       cp.auditSvc,
			Logger:      logger.With("component", "deploy-check"),
			SampleEvery: reqlog.LoadConfig().SampleEvery,
			RequestLog:  requestLogOn(cp.kubeClient),
		}
		cp.goSafe(logger, "deploy-check", func() { deployCheck.Run(workCtx) })
	}
}

// startVulnScan starts the image scan queue and sweep.
func (cp *controlPlane) startVulnScan(workCtx context.Context) {
	logger := cp.logger
	// Vulnerability scanning: the queue worker (scan Jobs, one at
	// a time) and the nightly sweep. Only the sweep beats every
	// tick, so only it is registered for liveness; the worker's
	// state is all in Postgres and a new leader resumes it.
	if !vulnscan.Disabled() {
		serverstate.RegisterLoop(serverstate.LoopVulnScan, vulnscan.SweepInterval)
		vulnSweeper := &vulnscan.Sweeper{
			DB:      cp.database,
			Cluster: vulnscan.KubeCluster{Kube: cp.kubeClient},
			Notify:  cp.notifyDisp,
			Logger:  logger.With("component", "vulnscan"),
			Updater: &vulnscan.AddonUpdater{
				DB:        cp.database,
				Cluster:   vulnscan.KubeCluster{Kube: cp.kubeClient},
				Addons:    vulnscan.KubeAddons{Kube: cp.kubeClient},
				Resolver:  vulnscan.PublicDigests{},
				Notify:    cp.notifyDisp,
				Logger:    logger.With("component", "addon-image-updater"),
				Kube:      cp.kubeClient.Clientset,
				Namespace: cp.namespace,
			},
		}
		vulnWorker := &vulnscan.Worker{
			Kube:      cp.kubeClient.Clientset,
			Namespace: cp.namespace,
			Store:     cp.database,
			OnFailed:  vulnSweeper.OnScanFailed,
			Logger:    logger.With("component", "vulnscan-worker"),
		}
		cp.goSafe(logger, "vulnscan-sweep", func() { vulnSweeper.Run(workCtx) })
		cp.goSafe(logger, "vulnscan-worker", func() { vulnWorker.Run(workCtx) })
	}
}

// startScaledown starts scale-to-zero and its activator failover.
func (cp *controlPlane) startScaledown(workCtx context.Context) {
	logger := cp.logger
	// Scale-to-zero scale-down half: sleeps idle sleep-enabled
	// services (Deployment → 0 replicas) after sleep.afterMinutes
	// of no traffic; the activator (--activator mode) wakes them
	// on the next request. Leader-gated so only one replica
	// scales things. See docs/design/SCALE_TO_ZERO.md.
	// Register ONLY when scaledown will actually run: its Run()
	// early-returns (WITHOUT ever stamping a heartbeat) when
	// KUSO_SCALEDOWN_DISABLED=true. Registering it unconditionally
	// meant a disabled scaledown was measured from registeredAt
	// forever → ~10min after each leader election /healthz 503'd →
	// kubelet restart → lease churn → a permanent control-plane
	// restart loop (strictly worse than the wedged-loop bug this
	// registry was built to catch). Mirror logship's guarded
	// registration: gate RegisterLoop on the SAME condition that
	// gates whether the loop does work. We still always start the
	// goroutine so flipping the env var + restarting is all it
	// takes — the Run() self-noops when disabled, it just isn't
	// enrolled in liveness.
	if os.Getenv("KUSO_SCALEDOWN_DISABLED") != "true" {
		serverstate.RegisterLoop(serverstate.LoopScaledown, scaledown.DefaultTickInterval)
	}
	cp.goSafe(logger, "scaledown", func() {
		(&scaledown.Watcher{
			Kube:      cp.kubeClient,
			Namespace: cp.namespace,
			Logger:    logger.With("component", "scaledown"),
		}).Run(workCtx)
	})
	serverstate.RegisterLoop(serverstate.LoopActivatorFailover, scaledown.FailoverInterval)
	cp.goSafe(logger, "activator-failover", func() {
		(&scaledown.Failover{
			Kube:      cp.kubeClient,
			Namespace: cp.namespace,
			Logger:    logger.With("component", "activator-failover"),
		}).Run(workCtx)
	})
}

// startImageRelease starts the release trigger of image services.
func (cp *controlPlane) startImageRelease(workCtx context.Context) {
	logger := cp.logger
	irWatcher := cp.newImageReleaseWatcher()
	serverstate.RegisterLoop(serverstate.LoopImageRelease, imagerelease.DefaultTickInterval)
	cp.goSafe(logger, "imagerelease", func() { irWatcher.Run(workCtx) })
}

// newImageReleaseWatcher builds the watcher of one cluster tenure.
func (cp *controlPlane) newImageReleaseWatcher() *imagerelease.Watcher {
	logger := cp.logger
	// Image-path release trigger: runtime=image services skip the build
	// pipeline, so the build poller never runs their release hook. This
	// watcher reconciles envs with a withheld spec.pendingImage — runs the
	// migration Job and promotes pendingImage→image on success. Leader-gated
	// so only one replica drives it.
	irWatcher := &imagerelease.Watcher{
		Kube:      cp.kubeClient,
		Namespace: cp.namespace,
		Logger:    logger.With("component", "imagerelease"),
		Release:   productionReleaseRunner(cp.kubeClient, cp.rehearsalSvc),
		Notify: func(env *kube.KusoEnvironment, msg string) {
			project, group := env.Spec.Project, env.Labels[kube.LabelEnv]
			short := strings.TrimPrefix(env.Spec.Service, project+"-")
			cp.notifyDisp.Emit(notify.Event{
				Type:        notify.EventBuildFailed,
				Project:     project,
				Service:     short,
				Env:         group,
				Title:       fmt.Sprintf("✗ Release failed · %s/%s", project, short),
				Description: "The new image was not deployed; existing pods keep running the previous version.\n" + msg,
				Body:        msg,
				URL:         notify.ServiceLink(project, short, "deployments", ""),
				Severity:    "error",
			})
		},
	}
	if cp.buildSvc != nil {
		irWatcher.Namespaces = cp.buildSvc.ScanNamespaces
		irWatcher.OnPromoted = func(ctx context.Context, env *kube.KusoEnvironment, img kube.KusoImage, build string) error {
			closeReleaseFailure(ctx, cp.notifyDisp, env, logger)
			return cp.buildSvc.FollowImage(ctx, env, img, build)
		}
		a := newSnapshotAdapter(cp.kubeClient, cp.namespace)
		a.addons.NSResolver = cp.buildSvc.NSResolver
		irWatcher.Snapshot = (&builds.PredeploySnapshotter{Kinds: a, Jobs: a}).Snapshot
	}
	return irWatcher
}

// startClusterAlerts starts package updates, cron failures, log shipping and
// the alert engine.
func (cp *controlPlane) startClusterAlerts(workCtx context.Context) {
	logger := cp.logger
	// Host package-update advisory — reads the pkg-probe
	// DaemonSet's node annotations and notifies (warn, edge-
	// triggered, restart-safe via the Setting kv) when a node
	// gains fresh available updates. Leader-gated so only one
	// replica notifies.
	pkgWatcher := &pkgupdates.Watcher{
		DB:     cp.database,
		Kube:   cp.kubeClient,
		Notify: cp.notifyDisp,
		Logger: logger.With("component", "pkgupdates"),
	}
	serverstate.RegisterLoop(serverstate.LoopPkgUpdates, pkgupdates.HeartbeatInterval)
	cp.goSafe(logger, "pkgupdates", func() { pkgWatcher.Run(workCtx) })
	// Cron failure detector — watches Job objects labeled
	// kuso.sislelabs.com/cron and dispatches the per-cron
	// onFailure webhook + a notify event on failure. Cluster-
	// singleton via the same leader gate so duplicate alerts
	// don't fire from multiple replicas.
	cwatcher := &cronwatch.Watcher{
		Kube:    cp.kubeClient,
		Notify:  cp.notifyDisp,
		Logger:  logger.With("component", "cronwatch"),
		BaseURL: os.Getenv("KUSO_PUBLIC_URL"),
	}
	if cp.logDB != nil {
		cwatcher.Logs = cp.logDB
	}
	serverstate.RegisterLoop(serverstate.LoopCronWatch, cronwatch.DefaultTickInterval)
	cp.goSafe(logger, "cronwatch", func() { cwatcher.Run(workCtx) })
	if os.Getenv("KUSO_LOGSHIP_DISABLED") != "true" && cp.logDB != nil {
		serverstate.RegisterLoop(serverstate.LoopLogship, logship.HeartbeatInterval)
		ls := logship.New(cp.logDB, cp.kubeClient, cp.namespace, logger.With("component", "logship"))
		ls.OnLost = lostLogsNotifier(cp.notifyDisp)
		ls.PodKinds = cp.podKinds
		ls.MaintDB = cp.database.Maintenance().AsLogDB()
		ls.Notify = cp.notifyDisp
		// Log drains ride the same lease so each line ships once
		// cluster-wide. Not heartbeat-registered: its loop only
		// reloads config and has no per-tick beat.
		drainFwd := drains.NewForwarder(&drains.SettingStore{DB: cp.database}, logger.With("component", "drains"))
		ls.Tap = drainFwd
		cp.goSafe(logger, "drains", func() { drainFwd.Run(workCtx) })
		cp.goSafe(logger, "logship", func() { ls.Run(workCtx) })
	}
	serverstate.RegisterLoop(serverstate.LoopAlerts, alerts.HeartbeatInterval)
	ae := alerts.New(cp.database, cp.logDB, cp.kubeClient, cp.notifyDisp, logger.With("component", "alerts"))
	cp.goSafe(logger, "alerts", func() { ae.Run(workCtx) })
}

// startBackupWatchers starts backup scheduling, health and restores.
func (cp *controlPlane) startBackupWatchers(workCtx context.Context) {
	logger := cp.logger
	// Control-plane backup health watcher: fires a one-shot
	// notify event on the healthy↔unhealthy edge so a silently-
	// stopped (or never-configured) kuso-DB backup doesn't stay
	// invisible until restore time.
	// One-shot heal: mirror the instance-wide backup Secret into
	// every managed project namespace. EnsureNamespace covers
	// namespaces from here on, but the ones that already exist
	// keep whatever they had -- which before this was nothing,
	// so their nightly backups exited 0 having written nothing
	// while reporting a successful run.
	cp.goSafe(logger, "backupsecret-heal", func() {
		n, err := cp.kubeClient.HealBackupSecrets(workCtx)
		if err != nil {
			logger.Warn("backup secret heal", "healed", n, "err", err)
			return
		}
		if n > 0 {
			logger.Info("backup secret propagated", "namespaces", n)
		}
	})
	cp.goSafe(logger, "backup-scoped-keys", func() {
		(&backupscope.Refresher{
			Kube: cp.kubeClient, Mint: backupscope.Minter{}.Mint, Off: backupscope.Disabled(),
			Logger: logger.With("component", "backupkeys"),
		}).Run(workCtx)
	})
	serverstate.RegisterLoop(serverstate.LoopBackupHealth, backuphealth.DefaultInterval)
	images := registrybackup.NewWorker(cp.database, cp.kubeClient, cp.namespace, logger.With("component", "registrybackup"))
	cp.goSafe(logger, "registrybackup", func() { images.Run(workCtx) })
	cp.goSafe(logger, "backuphealth", func() {
		(&backuphealth.Watcher{
			Images: func(ctx context.Context) (registrybackup.Health, error) {
				s, err := registrybackup.ReadState(ctx, cp.database)
				return s.Judge(time.Now()), err
			},
			Kube:      cp.kubeClient,
			Notify:    cp.notifyDisp,
			Namespace: cp.namespace,
			Logger:    logger.With("component", "backupwatch"),
		}).Run(workCtx)
	})
	serverstate.RegisterLoop(serverstate.LoopVolumeBackup, volbackup.MaxTick)
	cp.goSafe(logger, "volbackup", func() {
		(&volbackup.Reconciler{
			Kube:      cp.kubeClient,
			Namespace: cp.namespace,
			Notify:    cp.notifyDisp,
			Logger:    logger.With("component", "volbackup"),
			Beat:      func() { serverstate.LoopHeartbeat(serverstate.LoopVolumeBackup) },
		}).Run(workCtx)
	})
	cp.goSafe(logger, "backupgate", func() {
		limit := envInt("KUSO_BACKUP_MAX_CONCURRENT", backupgate.DefaultLimit)
		if os.Getenv("KUSO_BACKUP_MAX_CONCURRENT") == "0" {
			limit = 0
		}
		(&backupgate.Gate{Kube: cp.kubeClient, Limit: limit, Logger: logger.With("component", "backupgate")}).Run(workCtx)
	})
	cp.goSafe(logger, "backup-jobs", func() {
		(&backupjobs.Watcher{Kube: cp.kubeClient, Notify: cp.notifyDisp, Logger: logger.With("component", "backup-jobs")}).Run(workCtx)
	})
	if cp.addonSvc != nil && cp.database != nil && cp.kubeClient.Clientset != nil {
		cp.goSafe(logger, "restore-tests", func() {
			log := logger.With("component", "restore-tests")
			(&httphandlers.RestoreTester{
				Backups: &httphandlers.BackupsHandler{Kube: cp.kubeClient, DB: cp.database, Audit: cp.auditSvc, Addons: cp.addonSvc, Namespace: cp.namespace, Logger: log},
				Logger:  log, AnyHour: strings.EqualFold(os.Getenv("KUSO_RESTORE_TESTS"), "anytime"),
			}).Run(workCtx)
		})
	}
	cp.goSafe(logger, "restore-finisher", func() {
		httphandlers.NewBackupHandler(cp.database, cp.kubeClient, cp.namespace, logger.With("component", "restore-finisher")).RunRestoreFinisher(workCtx)
	})
	cp.goSafe(logger, "clusterstate", func() {
		(&clusterstate.Archiver{Kube: cp.kubeClient, Namespace: cp.namespace, Logger: logger.With("component", "clusterstate")}).Run(workCtx)
	})
}

// startAddonWatchers starts addon recovery, upgrades and PITR.
func (cp *controlPlane) startAddonWatchers(workCtx context.Context) {
	logger := cp.logger
	if cp.addonSvc != nil {
		cp.goSafe(logger, "credential-recovery", func() {
			cp.addonSvc.RunCredentialRecovery(workCtx, logger.With("component", "credential-recovery"))
		})
		if cp.kubeClient.Clientset != nil && cp.database != nil {
			cp.goSafe(logger, "addon-workload-heal", func() {
				cp.addonSvc.RunWorkloadHeal(workCtx, logger.With("component", "addon-workload-heal"), cp.database)
			})
		}
		if cp.kubeClient.Clientset != nil {
			cp.goSafe(logger, "addon-proxy-watch", func() {
				cp.addonSvc.RunProxyWatch(workCtx, logger.With("component", "addon-proxy-watch"))
			})
		}
		cp.goSafe(logger, "collation-watch", func() {
			cp.addonSvc.RunCollationWatch(workCtx, logger.With("component", "collation-watch"), func(project, addon, databases string) {
				cp.notifyDisp.Emit(notify.AddonCollationChanged(project, addon, databases))
			}, func(project, addon string) {
				if err := cp.notifyDisp.CollationClean(workCtx, project, addon); err != nil {
					logger.Warn("close the index rebuild notice", "addon", addon, "err", err)
				}
			})
		})
	}
	if cp.upgradeSvc != nil {
		cp.goSafe(logger, "addon-upgrade", func() { cp.upgradeSvc.Run(workCtx) })
	}
	if cp.rehearsalSvc != nil {
		cp.goSafe(logger, "rehearsals", func() { cp.rehearsalSvc.Run(workCtx) })
	}
	cp.goSafe(logger, "pitr", func() {
		w := &pitr.Watcher{
			Kube:      cp.kubeClient,
			Namespace: cp.namespace,
			Notify:    cp.notifyDisp,
			Audit:     cp.auditSvc,
			Logger:    logger.With("component", "pitr"),
		}
		if cp.addonSvc != nil {
			w.Cleanup = cp.addonSvc.CleanupPITR
		}
		w.Run(workCtx)
	})
}

// startRemediation starts incidents and auto-remediation.
func (cp *controlPlane) startRemediation(workCtx context.Context) {
	logger := cp.logger
	// Unattended auto-remediation loop. OPT-IN and OFF by
	// default — the Enabled closure reads the KUSO_AUTO_REMEDIATE
	// env var (set to "1"/"true" to turn it on). When on, it
	// scans control-plane reconcile health every interval and
	// applies the data-safe fix for every Safe issue (auto=true,
	// so the Remediator refuses anything not marked Safe).
	// Leader-gated like the other singletons so only one replica
	// acts. We always construct + start it; the flag is the gate,
	// so flipping the env var (and restarting) is all it takes —
	// no rewiring. Checked at construction AND per-tick so the
	// no-op skip is cheap when disabled.
	autoRemediateEnabled := func() bool {
		v := os.Getenv("KUSO_AUTO_REMEDIATE")
		return v == "1" || strings.EqualFold(v, "true")
	}
	// Incident reaper: transitions incidents stuck in
	// "investigating" past the agent timeout to the terminal
	// timed_out state. Without it, an agent Job that crashed
	// before posting findings held a MaxConcurrent slot forever
	// and every future matching event attached to the corpse
	// instead of respawning — three corpses silently turned the
	// incident system off. Leader-gated like the other
	// singletons so multi-replica installs don't double-reap
	// (the transition is idempotent anyway).
	serverstate.RegisterLoop(serverstate.LoopIncidents, incidents.HeartbeatInterval)
	cp.goSafe(logger, "incidents", func() { cp.incidentMgr.Run(workCtx) })
	serverstate.RegisterLoop(serverstate.LoopAutoRemediate, 5*time.Minute)
	rhScanner := &reconcilehealth.Scanner{Kube: cp.kubeClient, Images: builds.NewInClusterImageDeleter(builds.RegistryHost), RegistryHost: builds.RegistryHost}
	rhRemediator := &remediate.Remediator{Kube: cp.kubeClient, Audit: cp.auditSvc}
	remediateLoop := remediate.NewScannerLoop(
		rhScanner, rhRemediator, cp.namespace, 5*time.Minute,
		autoRemediateEnabled, logger.With("component", "auto-remediate"))
	remediateLoop.GaveUp = func(iss reconcilehealth.Issue, attempts int) {
		cp.notifyDisp.Emit(notify.Event{
			Type:     notify.EventPlatformUnhealthy,
			Severity: "warn",
			Project:  iss.Project,
			Title:    "Auto-remediation gave up on " + iss.Resource,
			Body:     fmt.Sprintf("%s\n\nTried %d times without curing it, and won't try again while the problem lasts. See `kuso health`.", iss.Summary, attempts),
		})
	}
	cp.goSafe(logger, "remediate", func() { remediateLoop.Run(workCtx) })
	cp.goSafe(logger, "host-claim-audit", func() {
		envs, err := cp.kubeClient.ListKusoEnvironments(workCtx, "")
		if err != nil {
			logger.Warn("host claim audit: list envs", "err", err)
			return
		}
		for _, p := range projects.HostClaimProblems(envs) {
			logger.Warn("SECURITY: existing domain would be refused today; it keeps serving, review it", "problem", p)
		}
	})
}
