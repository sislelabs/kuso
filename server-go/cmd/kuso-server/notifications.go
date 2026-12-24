package main

import (
	"context"
	"os"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/errorscan"
	"kuso/server/internal/marketplace"
	"kuso/server/internal/notify"
	"kuso/server/internal/serverstate"
	"kuso/server/internal/vulnscan"
)

// wireNotify starts the notify dispatcher and what only needs the database.
func (cp *controlPlane) wireNotify(ctx context.Context, jwtProblem string) {
	logger := cp.logger
	cp.ghBridge = &githubBuildBridge{}
	// Notify dispatcher is independent of kube — it only needs the DB
	// for config + an HTTP client. Constructing it outside the kube
	// branch means /api/notifications/{id}/test still works on
	// kube-less dev installs.
	cp.notifyDisp = notify.New(cp.database, logger, 256)
	cp.goSafe(logger, "notify", func() { cp.notifyDisp.Run(ctx) })
	cp.bumpChecks = &bumpBuildChecks{logger: logger.With("component", "bump-build-check"), notify: cp.notifyDisp}
	if jwtProblem != "" {
		cp.notifyDisp.Emit(notify.Event{
			Type:        notify.EventAlertFired,
			Title:       "⚠ Insecure JWT secret",
			Description: jwtProblem + ".\nAnyone who knows it can sign in as any user. Set a new 32+ character random JWT_SECRET in Secret kuso/kuso-server-secrets and restart kuso-server (this logs everyone out), or re-run hack/install.sh.",
			Body:        jwtProblem,
			Severity:    "error",
			Extra:       map[string]string{"rule_id": serverstate.InsecureJWTRuleID},
		})
	} else {
		cp.goSafe(logger, "jwt-secret-notice", func() {
			if err := closeInsecureJWT(ctx, cp.notifyDisp); err != nil {
				logger.Warn("close the insecure JWT notice", "err", err)
			}
		})
	}

	// The catalog is embedded, so a template manifest that fails to parse
	// is a release bug; log it loudly at boot rather than on first browse.
	if err := marketplace.Validate(); err != nil {
		logger.Error("marketplace: embedded catalog is invalid; the marketplace will be unavailable", "err", err)
	}

	// Vulnerability promotion gate (docs/VULN_SCANNING.md). It only
	// reads and enqueues; the cluster-singletons leader runs the scans.
	// nil under the KUSO_VULNSCAN_DISABLED kill switch.
	cp.podKinds = errorscan.NewPodKinds()
	if !vulnscan.Disabled() {
		cp.vulnGate = &vulnscan.Gate{DB: cp.database, Digests: vulnscan.RegistryDigests{}, Logger: logger.With("component", "vulngate"),
			FailClosed: os.Getenv("KUSO_VULN_GATE_FAIL_CLOSED") == "true"}
	}
	// Outbox worker pool — drains the NotificationOutbox table with
	// exponential backoff. The dispatcher's Emit path enqueues one
	// row per matching channel; workers compete via FOR UPDATE SKIP
	// LOCKED so the leader gate on each worker keeps fan-out single-
	// replica without losing parallelism inside that replica.
	cp.notifyDisp.StartOutboxWorkers(ctx, 0) // 0 = default (10 workers)
}

// closeInsecureJWT ends the alert a boot with an unsafe secret opened.
func closeInsecureJWT(ctx context.Context, d *notify.Dispatcher) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return d.EmitIfOpen(ctx, notify.EventAlertFired, func(o db.NotificationEvent) bool {
		return o.Extra["rule_id"] == serverstate.InsecureJWTRuleID
	}, notify.AlertResolved("Insecure JWT secret", "kuso-server started with a safe JWT_SECRET.",
		map[string]string{"rule_id": serverstate.InsecureJWTRuleID}))
}

// startLoginAttemptPruner keeps the login rate-limit table bounded.
func (cp *controlPlane) startLoginAttemptPruner(ctx context.Context) {
	logger := cp.logger
	// Login rate-limiter pruner. The DB-backed limiter writes one row
	// per active source IP; rows past their resetAt window are inert
	// but eventually pile up. A slow ticker keeps the table bounded
	// without contending with the hot-path INSERT-on-conflict.
	//
	// Deliberately NOT leader-gated: this starts before leader election
	// is wired, and the work is an idempotent bounded DELETE. With N
	// replicas it runs N times every 5 minutes — wasteful, not
	// incorrect, and cheap enough that reordering boot to gate it would
	// buy less than it risks. Contrast the build poller and updater
	// loop, which are gated because duplicate runs there DO cause harm
	// (double promotion, duplicate notifications, racing patches).
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if _, err := cp.database.PruneLoginAttempts(pctx); err != nil {
					logger.Warn("prune login attempts", "err", err)
				}
				cancel()
			}
		}
	}()
}
