package main

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// runPreviewCleanup ticks every 5 minutes and deletes preview envs
// whose ttl.expiresAt has passed. Best-effort — kube-side errors
// surface via the logger, never propagate.
func runPreviewCleanup(ctx context.Context, svc *projects.Service, logger *slog.Logger) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	// Each sweep gets its own budget: a slow idle sweep used to leave the
	// TTL sweep a spent context, so expired previews were never deleted.
	tick := func() {
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		warned, reclaimed := svc.SweepIdlePreviews(c, time.Now(), func(name string, err error) {
			logger.Warn("preview-reclaim", "env", name, "err", err)
		})
		cancel()
		if warned+reclaimed > 0 {
			logger.Info("preview-reclaim", "warned", warned, "reclaimed", reclaimed)
		}
		c, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		n, err := svc.SweepExpiredPreviews(c, func(name string, err error) {
			logger.Warn("preview-cleanup", "env", name, "err", err)
		})
		if err != nil {
			logger.Warn("preview-cleanup list", "err", err)
			return
		}
		if n > 0 {
			logger.Info("preview-cleanup deleted", "count", n)
		}
	}
	tick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}

// runDailyCleanup ticks every 24h and prunes long-lived data that
// would otherwise grow without bound on a long-running cluster:
//   - NotificationEvent rows older than KUSO_NOTIFY_RETENTION_DAYS
//     (default 7). The bell-icon feed already row-caps at 200, but
//     low-volume clusters keep ancient events otherwise.
//   - LogLine + LogLineFts rows older than KUSO_LOG_RETENTION_DAYS
//     (default 7). One chatty service can write hundreds of MB/day
//     into FTS5 — without retention, SQLite swells the disk fast.
//   - Finished KusoBuild CRs older than KUSO_BUILD_RETENTION_HOURS
//     (default 24). Clears CRs the helm-operator's watch-selector is
//     already skipping; keeps the etcd-equivalent kine database from
//     accumulating dead build records over weeks.
//   - Orphan sh.helm.release.v1.* secrets whose owning CR is gone.
//     Same goal — kine bloat reduction. Conservative match: only
//     names that look like kuso-shaped releases are touched.
//
// Best-effort: per-step errors log a warning and the loop continues.
// Disabled by KUSO_DAILY_CLEANUP_DISABLED=true.
// runRegistryOrphanSweep untags registry repos of deleted projects and
// services (builds.SweepOrphanRepositories). KUSO_REGISTRY_ORPHAN_SWEEP
// = on (default) | dryrun (log only) | off. It recovers its own panic so
// a registry surprise can't stop the rest of the daily cleanup loop.
func runRegistryOrphanSweep(ctx context.Context, database *db.DB, kc *kube.Client, logger *slog.Logger) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error("registry orphan-sweep panicked", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	mode := builds.ParseOrphanSweepMode(envOr("KUSO_REGISTRY_ORPHAN_SWEEP", string(builds.OrphanSweepOn)))
	if mode == builds.OrphanSweepOff {
		return
	}
	c, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	var archive builds.ImageRecordLister
	if database != nil {
		archive = imageRecordsAdapter{database}
	}
	res, err := builds.SweepOrphanRepositories(c, kc, builds.NewInClusterRegistryInventory(builds.RegistryHost), archive,
		mode, builds.OrphanSweepGrace, time.Now(), logger)
	if err != nil {
		logger.Warn("registry orphan-sweep aborted", "mode", mode, "err", err)
		return
	}
	logger.Info("registry orphan-sweep done", "mode", res.Mode, "reposScanned", res.ReposScanned,
		"reposOrphaned", res.ReposOrphaned, "reposSwept", res.ReposSwept, "manifests", res.Manifests,
		"manifestsKept", res.ManifestsKept, "reposTooYoung", res.ReposTooYoung,
		"reposBuilding", res.ReposBuilding, "reposErrored", res.ReposSkippedErr)
}

func runDailyCleanup(ctx context.Context, database *db.DB, logDB *db.LogDB, kc *kube.Client, buildSvc *builds.Service, namespace string, logger *slog.Logger) {
	notifyDays := envInt("KUSO_NOTIFY_RETENTION_DAYS", 7)
	logDays := envInt("KUSO_LOG_RETENTION_DAYS", 7)
	deadLetterDays := envInt("KUSO_NOTIFY_DEADLETTER_RETENTION_DAYS", 30)
	buildHours := envInt("KUSO_BUILD_RETENTION_HOURS", 24)
	// Deliberately generous: BuildRecord backs the Deployments tab, so
	// this is history a human reads, not machine chatter. 90 days plus a
	// per-service floor keeps the table bounded without ever emptying a
	// quiet service's history.
	buildRecordDays := envInt("KUSO_BUILD_RECORD_RETENTION_DAYS", 90)
	buildRecordKeep := envInt("KUSO_BUILD_RECORD_KEEP_PER_SERVICE", 50)
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	tick := func() {
		// Every step gets its own time, so a slow one doesn't starve the
		// ones after it.
		cancel := func() {}
		defer func() { cancel() }()
		next := func() context.Context {
			cancel()
			var c context.Context
			c, cancel = context.WithTimeout(ctx, 5*time.Minute)
			return c
		}
		now := time.Now()
		if n, err := database.PruneNotificationEvents(next(), now.AddDate(0, 0, -notifyDays)); err != nil {
			logger.Warn("daily-cleanup notify", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup notify pruned", "rows", n, "days", notifyDays)
		}
		// Outbox prune: drop successfully-delivered rows older than the
		// same window. Dead-letter rows (attempts >= cap, no deliveredAt)
		// are kept deadLetterDays so operators can audit what was lost —
		// non-zero dead-letter count is itself the alert.
		if n, err := database.PruneOutboxDelivered(next(), now.AddDate(0, 0, -notifyDays)); err != nil {
			logger.Warn("daily-cleanup outbox", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup outbox pruned", "rows", n, "days", notifyDays)
		}
		// Dead letters get a longer audit window, but not forever: each
		// row is a full event payload.
		if n, err := database.PruneOutboxDeadLetters(next(), now.AddDate(0, 0, -deadLetterDays)); err != nil {
			logger.Warn("daily-cleanup outbox dead letters", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup outbox dead letters pruned", "rows", n, "days", deadLetterDays)
		}
		// Env-var hints carry a raw log line; keep them no longer than logs.
		if n, err := database.PruneEnvHints(next(), now.AddDate(0, 0, -logDays)); err != nil {
			logger.Warn("daily-cleanup env-hints", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup env-hints pruned", "rows", n, "days", logDays)
		}
		// OAuth states past their TTL are dead weight; drop them
		// daily. The window is fixed at 24h (way past any realistic
		// callback latency) so we don't add yet another tunable.
		if n, err := database.PruneOAuthStates(next(), now.Add(-24*time.Hour)); err != nil {
			logger.Warn("daily-cleanup oauth-state", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup oauth-state pruned", "rows", n)
		}
		// Bootstrap tokens: drop rows whose expiresAt is more than
		// 7 days behind us. Consumed/revoked rows stay in the audit
		// trail until then. This ALSO clears the hashed-jti rows so
		// even a long-term DB leak doesn't ship live join handles.
		if n, err := database.PruneNodeBootstrapTokens(next(), now.AddDate(0, 0, -7)); err != nil {
			logger.Warn("daily-cleanup bootstrap-tokens", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup bootstrap-tokens pruned", "rows", n)
		}
		// Error events: same retention as raw logs (default 7 days).
		// Older error groups are no longer actionable; the dashboard's
		// default lookback is 24h anyway.
		if n, err := database.PruneErrorEvents(next(), now.AddDate(0, 0, -logDays)); err != nil {
			logger.Warn("daily-cleanup error-events", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup error-events pruned", "rows", n, "days", logDays)
		}
		// Archived build summaries. BuildRecord was the only unbounded
		// table on the deploy path — one row per build, forever, and the
		// image-retention sweep scans the whole table once per namespace
		// every 6 minutes. Rows whose imageTag is still set are kept
		// regardless of age (they are still rollback-able), as are the
		// newest N per service, so deployment history never empties out.
		if n, err := database.PruneBuildRecords(next(),
			now.AddDate(0, 0, -buildRecordDays), buildRecordKeep); err != nil {
			logger.Warn("daily-cleanup build-records", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup build-records pruned",
				"rows", n, "days", buildRecordDays, "keepPerService", buildRecordKeep)
		}
		// Revoked-token rows beyond their natural expiry. The
		// signature layer rejects expired tokens on its own — once
		// past expiresAt, the revocation row is dead weight.
		if n, err := database.PruneRevokedTokens(next()); err != nil {
			logger.Warn("daily-cleanup revoked-tokens", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup revoked-tokens pruned", "rows", n)
		}
		// GitHub webhook delivery seen-set. GitHub's last retry
		// happens at ~24h; beyond that, replay protection is moot.
		// Keep 48h of headroom for clock skew.
		if n, err := database.PruneGithubDeliveries(next(), now.Add(-48*time.Hour)); err != nil {
			logger.Warn("daily-cleanup github-deliveries", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup github-deliveries pruned", "rows", n)
		}
		if logDB != nil {
			// Partition-aware prune: when LogLine is partitioned (opt-in
			// via KUSO_LOG_PARTITIONING), DROP the day-partitions past
			// retention — O(1), no lock contention with logship inserts.
			// PruneLogPartitionsBefore returns (0, nil) when the table
			// isn't partitioned, so the call is safe on every install
			// and the chunked DELETE fallback below still runs.
			if dropped, err := database.PruneLogPartitionsBefore(next(), now.AddDate(0, 0, -logDays)); err != nil {
				logger.Warn("daily-cleanup log-partitions", "err", err)
			} else if dropped > 0 {
				logger.Info("daily-cleanup log-partitions dropped", "partitions", dropped, "days", logDays)
			}
			if n, err := logDB.PruneLogsOlderThan(next(), now.AddDate(0, 0, -logDays)); err != nil {
				logger.Warn("daily-cleanup logs", "err", err)
			} else if n > 0 {
				logger.Info("daily-cleanup logs pruned", "rows", n, "days", logDays)
			}
			// Provision the next few daily partitions so writes don't
			// hit "no partition for row" when the clock crosses
			// midnight. Idempotent + cheap (one CREATE IF NOT EXISTS
			// per day in the window). No-op when not partitioned.
			if err := database.EnsureLogPartitionWindow(next(), now, 3); err != nil {
				logger.Warn("daily-cleanup log-partition-window", "err", err)
			}
		}
		if kc != nil {
			// Walk every project's execution namespace so multi-tenant
			// installs get their done builds + orphan releases swept.
			// Without this, a project with spec.namespace="customer-x"
			// would accumulate stale CRs forever.
			nss := []string{namespace}
			if buildSvc != nil {
				nss = buildSvc.ScanNamespaces(next())
			}
			totalBuilds, totalOrphans := 0, 0
			for _, ns := range nss {
				if n, err := builds.SweepFinishedBuilds(next(), kc, ns, time.Duration(buildHours)*time.Hour, builds.LogAdapter(logger)); err != nil {
					logger.Warn("daily-cleanup builds", "ns", ns, "err", err)
				} else {
					totalBuilds += n
				}
				if n, err := builds.SweepOrphanHelmReleases(next(), kc, ns, builds.LogAdapter(logger)); err != nil {
					logger.Warn("daily-cleanup orphans", "ns", ns, "err", err)
				} else {
					totalOrphans += n
				}
			}
			if totalBuilds > 0 {
				logger.Info("daily-cleanup builds pruned", "count", totalBuilds, "hours", buildHours, "namespaces", len(nss))
			}
			if totalOrphans > 0 {
				logger.Info("daily-cleanup orphan helm releases pruned", "count", totalOrphans, "namespaces", len(nss))
			}
			runRegistryOrphanSweep(ctx, database, kc, logger)
		}
		// Build log archive prune: anything older than KUSO_BUILD_LOG_
		// RETENTION_DAYS (default 30 — rows are ~25 KB, so this is cheap)
		// except the builds live on some env right now. Tying it to the
		// 7-day pod-log retention deleted the live build's log a week
		// after every deploy. If the live set can't be read, skip the
		// prune rather than guess.
		buildLogDays := envInt("KUSO_BUILD_LOG_RETENTION_DAYS", 30)
		var liveBuilds []string
		liveOK := true
		if buildSvc != nil {
			c := next()
			lb, err := buildSvc.LiveBuildNames(c, buildSvc.ScanNamespaces(c))
			if err != nil {
				logger.Warn("daily-cleanup build-logs: skipped, live builds unknown", "err", err)
				liveOK = false
			}
			liveBuilds = lb
		}
		if liveOK {
			if n, err := database.PruneBuildLogs(next(), now.AddDate(0, 0, -buildLogDays), liveBuilds); err != nil {
				logger.Warn("daily-cleanup build-logs", "err", err)
			} else if n > 0 {
				logger.Info("daily-cleanup build-logs pruned", "rows", n, "days", buildLogDays, "keptLive", len(liveBuilds))
			}
		}
	}
	// Run once at startup so a fresh deploy doesn't have to wait 24h
	// for the first cleanup. Important on a box that's been off for
	// weeks — first boot cleans up the backlog immediately.
	tick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}

// runFinalizerSweep ticks every 5 minutes and clears the
// uninstall-helm-release finalizer from CRs stuck with a
// deletionTimestamp set but no helm release Secret. See §6.5.
// namespaces covers per-project custom namespaces, not just the home one.
func runFinalizerSweep(ctx context.Context, kc *kube.Client, namespaces func(context.Context) []string, logger *slog.Logger) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	logFn := func(msg string, kv ...any) { logger.Info(msg, kv...) }
	sweepNS := func(namespace string) {
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		// All CRDs the helm-operator manages get this finalizer, even
		// KusoBuild — the build chart renders a Job, but the Job is owned
		// by a helm release and the same uninstall finalizer is attached
		// to the CR. If a build is deleted before the chart renders (or
		// after the Job has GC'd), the helm release secret is gone and
		// the finalizer can never be satisfied.
		for _, item := range []struct {
			label string
			gvr   schema.GroupVersionResource
		}{
			{"kusoenvironments", kube.GVREnvironments},
			{"kusoservices", kube.GVRServices},
			{"kusoaddons", kube.GVRAddons},
			{"kusoprojects", kube.GVRProjects},
			// KusoCron / KusoRun are helm-operator-managed too
			// (operator/watches.yaml), so they get the same
			// uninstall-release finalizer. Without them in the sweep, a
			// cron or run deleted after its helm release secret is gone
			// wedges Terminating forever.
			{"kusocrons", kube.GVRCrons},
			{"kusoruns", kube.GVRRuns},
		} {
			cleared, _, err := kc.CleanupStuckHelmFinalizers(c, namespace, item.gvr, logFn)
			if err != nil {
				logger.Warn("finalizer-sweep list", "kind", item.label, "namespace", namespace, "err", err)
				continue
			}
			if cleared > 0 {
				logger.Info("finalizer-sweep cleared", "kind", item.label, "namespace", namespace, "count", cleared)
			}
		}
	}
	tick := func() {
		lc, cancel := context.WithTimeout(ctx, 30*time.Second)
		nss := namespaces(lc)
		cancel()
		for _, ns := range nss {
			sweepNS(ns)
		}
	}
	tick()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick()
		}
	}
}
