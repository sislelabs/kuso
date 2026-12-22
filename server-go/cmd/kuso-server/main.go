// Command kuso-server is the kuso control-plane HTTP API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/metadata"

	"kuso/server/internal/activator"
	"kuso/server/internal/addons"
	"kuso/server/internal/alerts"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/backupgate"
	"kuso/server/internal/backuphealth"
	"kuso/server/internal/backupjobs"
	"kuso/server/internal/backupscope"
	"kuso/server/internal/buildcontroller"
	"kuso/server/internal/buildkit"
	"kuso/server/internal/buildkittls"
	"kuso/server/internal/builds"
	"kuso/server/internal/clusterstate"
	"kuso/server/internal/config"
	"kuso/server/internal/crons"
	"kuso/server/internal/cronwatch"
	"kuso/server/internal/db"
	"kuso/server/internal/deps"
	"kuso/server/internal/drains"
	"kuso/server/internal/driftrepair"
	"kuso/server/internal/envisolation"
	"kuso/server/internal/errorscan"
	ghpkg "kuso/server/internal/github"
	"kuso/server/internal/gitremote"
	"kuso/server/internal/health"
	"kuso/server/internal/helmhistory"
	httpsrv "kuso/server/internal/http"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/imagecheck"
	"kuso/server/internal/imagerelease"
	"kuso/server/internal/incidents"
	"kuso/server/internal/instancepg"
	"kuso/server/internal/instancesecrets"
	"kuso/server/internal/kube"
	"kuso/server/internal/leader"
	"kuso/server/internal/logs"
	"kuso/server/internal/logship"
	"kuso/server/internal/marketplace"
	"kuso/server/internal/metrics"
	"kuso/server/internal/nodejoin"
	"kuso/server/internal/nodemetrics"
	"kuso/server/internal/nodewatch"
	"kuso/server/internal/notify"
	"kuso/server/internal/pgupgrade"
	"kuso/server/internal/pitr"
	"kuso/server/internal/pkgupdates"
	"kuso/server/internal/platformdrift"
	"kuso/server/internal/platformharden"
	"kuso/server/internal/podreason"
	"kuso/server/internal/podsizes"
	"kuso/server/internal/podusage"
	"kuso/server/internal/previewdb"
	"kuso/server/internal/projectmetrics"
	"kuso/server/internal/projects"
	"kuso/server/internal/projectsecrets"
	"kuso/server/internal/reconcilehealth"
	"kuso/server/internal/registryauth"
	"kuso/server/internal/rehearsal"
	"kuso/server/internal/releaserun"
	"kuso/server/internal/remediate"
	"kuso/server/internal/reqlog"
	"kuso/server/internal/runs"
	"kuso/server/internal/scaledown"
	"kuso/server/internal/secretflow"
	"kuso/server/internal/secretguard"
	"kuso/server/internal/secrets"
	"kuso/server/internal/serverstate"
	"kuso/server/internal/spec"
	"kuso/server/internal/status"
	"kuso/server/internal/trash"
	"kuso/server/internal/updater"
	"kuso/server/internal/uptime"
	"kuso/server/internal/verdict"
	"kuso/server/internal/version"
	"kuso/server/internal/volbackup"
	"kuso/server/internal/vulnscan"
)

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

func main() {
	addr := flag.String("addr", envOr("KUSO_HTTP_ADDR", ":3000"), "HTTP listen address")
	// Postgres DSN. v0.9 retired SQLite — single backend, single
	// connection pool, native concurrent writes. The install script
	// provisions a kuso-postgres StatefulSet and writes the DSN into
	// a Secret; the deploy yaml mounts it as KUSO_DB_DSN.
	dbDSN := flag.String("db-dsn", envOr("KUSO_DB_DSN", "postgres://kuso:kuso@kuso-postgres:5432/kuso?sslmode=disable"), "Postgres DSN")
	namespace := flag.String("namespace", envOr("KUSO_NAMESPACE", "kuso"), "Kubernetes namespace for Kuso CRs")
	// --activator runs this same image as the scale-to-zero request-
	// holding proxy instead of the full control plane. It needs only a
	// kube client + an HTTP listener — no DB, no router. traefik routes
	// scaled-to-zero traffic here; the activator wakes the target and
	// proxies the held request (see docs/design/SCALE_TO_ZERO.md).
	activatorMode := flag.Bool("activator", envOr("KUSO_ACTIVATOR", "") == "true", "run as the scale-to-zero activator proxy")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level: parseLogLevel(os.Getenv("KUSO_LOG_LEVEL")),
	}))
	slog.SetDefault(logger)

	if *activatorMode {
		runActivator(*addr, logger)
		return
	}

	jwtSecret := os.Getenv("JWT_SECRET")

	issuer, err := auth.NewIssuer(jwtSecret, parseTTL(os.Getenv("JWT_EXPIRESIN")))
	if err != nil {
		logger.Error("auth: bad config", "err", err)
		os.Exit(2)
	}
	previousJWTSecrets := auth.ParseSecretList(os.Getenv("KUSO_JWT_PREVIOUS_SECRETS"))
	issuer.SetPreviousSecrets(previousJWTSecrets)
	if len(previousJWTSecrets) > 0 {
		logger.Info("auth: accepting tokens from previous JWT secrets", "count", len(previousJWTSecrets))
	}

	// sigCtx cancels on SIGTERM / SIGINT; see workerCtx below for the
	// two-tier shutdown.
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The listener comes up before the database: until the router is
	// wired, boot answers the probes (live while it makes progress, never
	// ready) and tells API callers it is waiting for its database. Waiting
	// has no deadline; restarting the pod wouldn't bring Postgres back.
	boot := newBootHandler(time.Now)
	handler := &swapHandler{}
	handler.set(boot)
	srv := &http.Server{
		Addr:    *addr,
		Handler: handler,
		// ReadHeaderTimeout caps the slowloris-style header-trickle
		// vector; ReadTimeout caps the body. WriteTimeout stays 0 so
		// the SSE log streamer + WS log tail aren't capped — each
		// has its own per-request timeout via context.WithTimeout in
		// the handler. IdleTimeout closes idle keep-alive sockets so
		// they don't pin memory forever.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MiB; chimw.RequestID + auth fit in well under
		// BaseContext gives every request a context that derives from
		// the server's lifecycle. On graceful Shutdown, the handler
		// goroutines still in flight see ctx.Done() and unwind — in
		// particular the long-lived log-tail WS goroutines, which
		// would otherwise hang the rolling update past srv.Shutdown's
		// timeout. sigCtx is the right parent: it cancels on
		// SIGTERM/SIGINT, which is exactly when we want WSes to
		// close.
		BaseContext: func(_ net.Listener) context.Context { return sigCtx },
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		logger.Error("http server: listen", "addr", *addr, "err", err)
		os.Exit(1)
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed", "err", err)
			stop()
		}
	}()

	database, err := db.OpenWaiting(sigCtx, *dbDSN, boot.attempt)
	if err != nil {
		if sigCtx.Err() != nil {
			logger.Info("shutdown signal received while waiting for the database")
			return
		}
		logger.Error("db: open", "err", err, "dsn", redactDSN(*dbDSN))
		os.Exit(2)
	}
	defer func() {
		if err := database.Close(); err != nil {
			logger.Error("db: close", "err", err)
		}
	}()
	if ahead, err := database.SchemaAhead(context.Background()); err != nil {
		logger.Warn("db: schema version check", "err", err)
	} else if ahead != "" {
		logger.Error("db: schema is newer than this server; verify it still reads its tables", "problem", ahead)
		serverstate.SetSchemaAhead(ahead)
	}
	// Log search/storage shares the main Postgres DB now. Keep the
	// `*db.LogDB` shim so callers that took the log-DB type continue
	// to compile; it's a thin alias around *db.DB.
	logDB := database.AsLogDB()

	// Wire token-revocation lookups into the auth middleware. Two
	// layers: (1) per-jti RevokedToken (logout, manual revoke);
	// (2) per-user UserTokenInvalidation watermark (role demotion,
	// group removal, deactivation, password reset). Both are sub-ms
	// PK probes on a hot pool.
	//
	// Fail-closed on DB error — previously this checker treated a DB
	// outage as "not revoked" which left logged-out tokens valid for
	// their full 10h TTL whenever Postgres flapped. The new behaviour:
	//
	//   - Per-request DB error → consult a short-TTL (30s) in-memory
	//     cache of last-known-good answers. If we have a cached answer
	//     that's still fresh, use it. Otherwise treat as revoked (401).
	//   - On success → refresh the cache entry.
	//
	// 30s is a deliberate compromise: short enough that a revoked
	// token can't outlive Postgres being down by more than 30s, long
	// enough that a flaky pool burst doesn't 401 every active session.
	issuer.SetRevocationChecker(makeRevocationChecker(failFastRevocationStore{database, serverstate.DBUnavailable}))
	// WebSocket tickets are single-use across replicas, not per process.
	issuer.SetTicketConsumer(database.ConsumeWSTicket)

	// Per-request permission resolution: the JWT is identity only —
	// the effective permission set is recomputed on every request as
	// UserPermissions (custom-role perms) ∪ Compute(tenancy), both
	// behind the 60s tenancy cache. This is what makes a role grant
	// (or revoke) take effect on tokens the user ALREADY holds; the
	// pre-resolver behaviour froze authority at mint time, so a
	// granted role sat inert until the user minted a fresh token —
	// and a revoked one kept working until expiry.
	issuer.SetPermissionResolver(func(ctx context.Context, c *auth.Claims) ([]string, bool) {
		perms, err := auth.EffectivePermissions(ctx, database, c.UserID)
		if err != nil {
			return nil, false
		}
		return perms, true
	})

	issuer.SetTenancyResolver(database.ListUserTenancyCached)
	issuer.SetProductionPolicy(func(ctx context.Context) (bool, error) {
		if serverstate.DBUnavailable() {
			return false, db.ErrUnavailable
		}
		return database.EditorsMayEditProduction(ctx)
	})

	// "Last seen": sessions and CLI tokens outlive the login handlers,
	// so bump User.lastLogin from authenticated traffic too — at most
	// once per user per 5 min, async, never on the request's critical path.
	issuer.SetSeenRecorder(auth.NewThrottledSeenRecorder(5*time.Minute, 10000,
		database.TouchUserLastSeen,
		func(userID string, err error) {
			logger.Debug("auth: touch last seen", "user", userID, "err", err)
		},
	))

	// Two-tier shutdown contexts (R4 audit fix):
	//
	//   sigCtx     — signal-driven; cancels on SIGTERM / SIGINT
	//   workerCtx  — long-lived background workers (build poller,
	//                notify dispatcher, samplers, sweeps). Survives
	//                the signal long enough to finish an in-flight
	//                tick instead of being killed mid-write.
	//
	// On signal: cancel HTTP server (stop accepting new requests)
	// → wait `workerDrain` for workers to finish a tick
	// → cancel workerCtx (forces remaining work to abort).
	//
	// Without this split, a build poller that just patched a CR but
	// hadn't finished writing the LogLine batch had its ctx cancelled
	// mid-Postgres-Exec, leaving the kube state ahead of the audit
	// log. Postgres rolls back the partial write, the operator sees
	// the patched CR but kuso has no record — confusing during
	// post-incident review.
	workerCtx, cancelWorkers := context.WithCancel(context.Background())
	defer cancelWorkers()
	// ctx is the alias most code below uses for "the long-running
	// context" — point it at workerCtx so existing callers extend
	// their lifetime through drain. The HTTP server is shut down
	// via srv.Shutdown directly off the sigCtx.Done channel below.
	ctx := workerCtx

	auditSvc := audit.New(ctx, database)

	// A forgeable JWT secret refuses a fresh install but only warns on an
	// existing one: crash-looping an upgraded instance would take its
	// dashboard down, and rotating the secret logs everyone out, so that
	// stays the operator's call.
	userCount, err := database.CountUsers(ctx)
	if err != nil {
		logger.Error("db: count users", "err", err)
		os.Exit(2)
	}
	jwtProblem, refuseJWT := auth.JWTBootDecision(jwtSecret, userCount == 0, os.Getenv("KUSO_ALLOW_INSECURE_JWT") == "1")
	if refuseJWT {
		logger.Error("auth: refusing to start a fresh install with an insecure JWT secret; set JWT_SECRET to 32+ random bytes (or KUSO_ALLOW_INSECURE_JWT=1 for a throwaway dev box)", "problem", jwtProblem)
		os.Exit(2)
	}
	if jwtProblem != "" {
		serverstate.SetInsecureJWT(jwtProblem)
		logger.Error("SECURITY: insecure JWT secret; tokens can be forged. Rotate it: set a new 32+ char random JWT_SECRET in Secret kuso/kuso-server-secrets and restart kuso-server (everyone is logged out; don't keep the old secret in KUSO_JWT_PREVIOUS_SECRETS), or re-run hack/install.sh",
			"problem", jwtProblem)
	}
	if p := auth.PreviousSecretsWeakness(previousJWTSecrets); p != "" {
		logger.Error("SECURITY: insecure previous JWT secret; it still verifies tokens, so they can be forged. Remove it from KUSO_JWT_PREVIOUS_SECRETS and restart kuso-server", "problem", p)
	}

	// First-boot bootstrap: seed admin role + user from the configured
	// password source when the DB is virgin.
	//
	// Source priority: KUSO_ADMIN_PASSWORD_FILE (mounted Secret file) >
	// KUSO_ADMIN_PASSWORD (env var, with a warning). File-based is the
	// recommended path because the env var is visible to anyone with
	// `kubectl describe pod` or `kubectl exec`.
	//
	// Default re-boot behaviour: DO NOT rotate the hash. The DB is the
	// source of truth and the operator changes the password via the UI.
	// Pre-fix the bootstrap re-applied the env value on every pod start
	// (via EnsureAdminPassword), which silently clobbered any UI password
	// change after the next image roll — both surprising and a footgun.
	//
	// Lost-password recovery: set KUSO_ADMIN_PASSWORD_FORCE_RESET=true,
	// restart the pod once, then remove the flag. This re-applies the
	// configured password to the admin user. The flag is opt-in so the
	// default ("file only seeds, never rotates") stays safe.
	adminPW := readAdminPassword(logger)
	if adminPW != "" {
		username := os.Getenv("KUSO_ADMIN_USERNAME")
		if username == "" {
			username = "admin"
		}
		email := os.Getenv("KUSO_ADMIN_EMAIL")
		hash, err := auth.HashPassword(adminPW, 0)
		if err != nil {
			logger.Error("admin: hash password", "err", err)
			os.Exit(2)
		}
		if err := database.BootstrapAdmin(ctx, username, email, hash); err != nil {
			logger.Error("admin: bootstrap", "err", err)
			os.Exit(2)
		}
		if v := os.Getenv("KUSO_ADMIN_PASSWORD_FORCE_RESET"); v == "true" || v == "1" {
			if _, err := database.EnsureAdminPassword(ctx, username, hash); err != nil {
				logger.Warn("admin: force reset password", "username", username, "err", err)
			} else {
				logger.Warn("admin: KUSO_ADMIN_PASSWORD_FORCE_RESET applied — REMOVE THE FLAG after this boot")
			}
		}
		// v0.5 tenancy: ensure an admin group exists and the seed
		// password admin is in it. Without this an upgrade from a
		// pre-tenancy install leaves no path to administer through
		// the new permissions surface.
		if err := database.EnsureAdminGroup(ctx, username); err != nil {
			logger.Warn("admin: ensure admin group", "err", err)
		}
		logger.Info("admin user ready", "username", username)
	} else {
		// No password admin configured — still ensure the admin
		// group exists so the first OAuth login can populate it.
		if err := database.EnsureAdminGroup(ctx, ""); err != nil {
			logger.Warn("admin: ensure admin group (no seed)", "err", err)
		}
	}
	if err := database.EnsureDefaultAlertRules(ctx); err != nil {
		logger.Warn("alerts: seed default rules", "err", err)
	}

	// Session lifetime is now a live, admin-editable Setting (session.*
	// keys) instead of the boot-only JWT_EXPIRESIN env var. To preserve
	// intent for installs that pinned JWT_EXPIRESIN, seed the DB setting
	// from it ONCE — only when the operator set the env var AND no
	// session setting exists yet. After that the UI is the source of
	// truth; the env var is ignored. Fresh installs with no env var get
	// the 30-day default (db.DefaultSessionSettings) with no row written.
	if raw := strings.TrimSpace(os.Getenv("JWT_EXPIRESIN")); raw != "" {
		if existing, gerr := database.GetSetting(ctx, "session.ttlSeconds"); gerr == nil && existing == "" {
			if d := parseTTL(raw); d > 0 {
				secs := int(d / time.Second)
				if err := database.SetSessionSettings(ctx,
					db.SessionSettings{TTLSeconds: secs, NeverExpire: false},
					"migration:JWT_EXPIRESIN"); err != nil {
					logger.Warn("session: seed from JWT_EXPIRESIN failed", "err", err)
				} else {
					logger.Info("session: seeded lifetime from JWT_EXPIRESIN", "seconds", secs)
				}
			}
		}
	}

	// One-shot escape hatch: KUSO_PROMOTE_USER=<username> attaches
	// the named user to the admin group on every boot until it's
	// unset. Useful when an OAuth user got stuck in pending after
	// upgrading from v0.4.x — operator sets the env var, restarts
	// the server once, removes the env. Idempotent — re-attaching
	// when already a member is a no-op.
	if u := os.Getenv("KUSO_PROMOTE_USER"); u != "" {
		if err := database.PromoteUsernameToAdmin(ctx, u); err != nil {
			logger.Warn("admin: promote env user", "user", u, "err", err)
		} else {
			logger.Info("admin: promoted env user", "user", u)
		}
	}

	// Break-glass for a lost authenticator: KUSO_RESET_TOTP_USER=<username>
	// removes that account's second factor on every boot until it's unset.
	if u := os.Getenv("KUSO_RESET_TOTP_USER"); u != "" {
		switch user, err := database.FindUserByUsername(ctx, u); {
		case err != nil:
			logger.Warn("two-factor: reset env user", "user", u, "err", err)
		default:
			if err := database.DeleteUserTOTP(ctx, user.ID); err != nil && !errors.Is(err, db.ErrNotFound) {
				logger.Warn("two-factor: reset env user", "user", u, "err", err)
			} else {
				logger.Warn("two-factor: KUSO_RESET_TOTP_USER is set; the account has no second factor", "user", u)
			}
		}
	}

	// Approving a user (adding them to a group / giving them an instance
	// role) never used to remove their kuso-pending membership, so
	// approved users kept showing "Pending". New approvals clear it at
	// write time; this one-shot sweep heals rows from before that.
	// Idempotent — a clean DB deletes nothing.
	if n, err := database.HealStalePendingMemberships(ctx); err != nil {
		logger.Warn("users: heal stale pending memberships", "err", err)
	} else if n > 0 {
		logger.Info("users: healed stale pending memberships", "removed", n)
	}

	// Kube client is optional during early development — if config
	// resolution fails (no kubeconfig and no in-cluster), boot without
	// project routes rather than crash. The /healthz + /api/auth/login
	// surface still works for cutover smoke tests.
	var projSvc *projects.Service
	var secSvc *secrets.Service
	var buildSvc *builds.Service
	var registryAuth *registryauth.Store
	// Commit statuses + wait-for-CI gate; bound to the GitHub client below.
	ghBridge := &githubBuildBridge{}
	var logsSvc *logs.Service
	var cfgSvc *config.Service
	var statSvc *status.Service
	var addonSvc *addons.Service
	var upgradeSvc *pgupgrade.Service
	var rehearsalSvc *rehearsal.Service
	var cronSvc *crons.Service
	var runSvc *runs.Service
	var projectSecretSvc *projectsecrets.Service
	var instanceSecretSvc *instancesecrets.Service
	var instancePGSvc *instancepg.Service
	var ghDeps *httpsrv.GithubDeps
	var previewDisp *ghpkg.Dispatcher
	var kubeClient *kube.Client
	var specRecon *spec.Reconciler
	var binSvc *trash.Service
	var updaterSvc *updater.Service

	// Notify dispatcher is independent of kube — it only needs the DB
	// for config + an HTTP client. Constructing it outside the kube
	// branch means /api/notifications/{id}/test still works on
	// kube-less dev installs.
	notifyDisp := notify.New(database, logger, 256)
	goSafe(logger, "notify", func() { notifyDisp.Run(ctx) })
	bumpChecks := &bumpBuildChecks{logger: logger.With("component", "bump-build-check"), notify: notifyDisp}
	if jwtProblem != "" {
		notifyDisp.Emit(notify.Event{
			Type:        notify.EventAlertFired,
			Title:       "⚠ Insecure JWT secret",
			Description: jwtProblem + ".\nAnyone who knows it can sign in as any user. Set a new 32+ character random JWT_SECRET in Secret kuso/kuso-server-secrets and restart kuso-server (this logs everyone out), or re-run hack/install.sh.",
			Body:        jwtProblem,
			Severity:    "error",
			Extra:       map[string]string{"rule_id": serverstate.InsecureJWTRuleID},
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
	var vulnGate *vulnscan.Gate
	// Shared by logship (writes pod kinds) and errorscan (skips build and
	// release-hook lines). They hold different leases; on separate
	// replicas the scanner falls back to its heuristic.
	podKinds := errorscan.NewPodKinds()
	if !vulnscan.Disabled() {
		vulnGate = &vulnscan.Gate{DB: database, Digests: vulnscan.RegistryDigests{}, Logger: logger.With("component", "vulngate"),
			FailClosed: os.Getenv("KUSO_VULN_GATE_FAIL_CLOSED") == "true"}
	}
	// Outbox worker pool — drains the NotificationOutbox table with
	// exponential backoff. The dispatcher's Emit path enqueues one
	// row per matching channel; workers compete via FOR UPDATE SKIP
	// LOCKED so the leader gate on each worker keeps fan-out single-
	// replica without losing parallelism inside that replica.
	notifyDisp.StartOutboxWorkers(ctx, 0) // 0 = default (10 workers)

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
				if _, err := database.PruneLoginAttempts(pctx); err != nil {
					logger.Warn("prune login attempts", "err", err)
				}
				cancel()
			}
		}
	}()

	// The build poller of the current singletons tenure, so shutdown can
	// let its in-flight async promotions finish before cancelling them.
	var activeBuildPoller atomic.Pointer[builds.Poller]

	if kc, err := kube.NewClient(); err != nil {
		logger.Warn("kube: client unavailable, project + secret + build + log routes disabled", "err", err)
	} else {
		// Single resolver shared across services so all the per-project
		// namespace lookups hit the same cache. Empty spec.namespace
		// resolves to the home ns, preserving existing single-tenant
		// behaviour without per-call overhead.
		kc.ProjectNamespace = *namespace
		secretflow.Install(kc)
		kubeClient = kc
		bumpChecks.requestRun = func(ctx context.Context, project, service string) error {
			return deps.RequestRun(ctx, kc, *namespace, project, service)
		}
		// SSH host-key pins for node join must outlive this pod.
		nodejoin.SetKnownHostStore(&nodejoin.SecretKnownHosts{Client: kc.Clientset, Namespace: *namespace})
		// Lets the platform-alert fallback page after a restart that
		// happened while the control-plane Postgres was down.
		notifyDisp.SetChannelSnapshotStore(ctx, &notify.SecretChannelSnapshot{Client: kc.Clientset, Namespace: *namespace})
		// Runtime gauges for /metrics: DB pool in-use/idle/open and
		// build queue depth + running pods. Pool stats are free
		// (sql.DB.Stats); build stats come from a cluster-wide list
		// cached for 10s so each Prometheus scrape doesn't issue two
		// list calls. Idempotent — registers once per process.
		metrics.RegisterWithMigrations(database.DB, database, kc, 10*time.Second)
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
		if err := kc.LabelNamespaceManaged(ctx, *namespace); err != nil {
			logger.Warn("home namespace: label managed-by failed (builds may be blocked by BuildKit NetworkPolicy)",
				"ns", *namespace, "err", err)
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
		if projects, err := kc.ListKusoProjects(ctx, *namespace); err == nil {
			seen := map[string]struct{}{*namespace: {}}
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
		nsResolver := kube.NewProjectNamespaceResolver(kc, *namespace)
		projSvc = projects.New(kc, *namespace)
		projSvc.Notify = notifyDisp.EmitDurable
		// Heal services whose managed <svc>-secrets Secret exists but was
		// never mounted on their env CRs (the pre-fix unified-write gap:
		// values sat in the Secret while pods ran without them). Runs in
		// the background — it lists every project/service and shouldn't
		// gate boot. Idempotent across replicas and restarts.
		goSafe(logger, "heal-managed-secret-mounts", func() { projSvc.HealManagedSecretMounts(ctx, logger) })
		// Restamp service crons' egress fields from their service: crons
		// created before the cron CR carried them would otherwise render
		// with public egress even when the service is private.
		goSafe(logger, "heal-cron-egress", func() { projSvc.HealCronEgress(ctx, logger) })
		// Give runtime=image envs created before they stamped promoted-at a
		// deploy time, so "deployed N ago" isn't blank for them.
		goSafe(logger, "heal-image-promoted-at", func() { projSvc.HealImagePromotedAt(ctx, logger) })
		goSafe(logger, "warn-env-expansions", func() { projSvc.WarnEnvExpansions(ctx, logger) })
		goSafe(logger, "heal-ingress-auth-markers", func() { projSvc.HealIngressAuthMarkers(ctx, logger) })
		goSafe(logger, "heal-production-conn-refs", func() { projSvc.HealProductionConnRefs(ctx, logger) })
		// An image may name the in-cluster registry by its Service address.
		goSafe(logger, "registry-addrs", func() {
			svc, err := kc.Clientset.CoreV1().Services(*namespace).Get(ctx, "kuso-registry", metav1.GetOptions{})
			if err != nil {
				logger.Warn("registry Service lookup failed; images naming it by address aren't checked", "err", err)
				return
			}
			registryauth.SetInClusterAddrs(append([]string{svc.Spec.ClusterIP}, svc.Spec.ClusterIPs...)...)
		})
		secSvc = secrets.New(kc, *namespace)
		secSvc.NSResolver = nsResolver
		// Wire the per-env Secret cleanup hook so DeleteEnvironment in
		// projects can wipe orphan secrets. Set as a func to keep the
		// projects package free of a hard dep on secrets (and to make
		// it trivial to no-op in tests).
		projSvc.SecretsCleanupForEnv = secSvc.DeleteForEnv
		projSvc.SecretsCleanupForService = secSvc.DeleteForService
		if database != nil {
			projSvc.BuildHistoryCleanupForService = func(ctx context.Context, project, service string) error {
				return errors.Join(
					database.DeleteBuildRecordsForService(ctx, project, service),
					database.DeleteBuildLogsForService(ctx, project, service),
				)
			}
			projSvc.BuildHistoryCleanupForProject = func(ctx context.Context, project string) error {
				return errors.Join(
					database.DeleteBuildRecordsForProject(ctx, project),
					database.DeleteBuildLogsForProject(ctx, project),
					database.PurgeProjectState(ctx, project),
				)
			}
		}
		// Revision history: log every successful spec mutation so the
		// History tab + revert path have something to show. Best-
		// effort — a DB miss never fails the user-facing save.
		if database != nil {
			projSvc.RecordRevision = func(ctx context.Context, project, kind, name, summary string, snapshot []byte) {
				actor := auth.ActorName(ctx)
				_ = database.InsertRevision(ctx, db.Revision{
					Project:  project,
					Kind:     kind,
					Name:     name,
					Actor:    actor,
					Summary:  summary,
					Snapshot: snapshot,
				})
			}
			if n, err := podsizes.Seed(ctx, database); err != nil {
				logger.Warn("podsizes: seed presets", "err", err)
			} else if n > 0 {
				logger.Info("podsizes: seeded default presets", "count", n)
			}
			projSvc.DefaultPodResources = func(ctx context.Context) (map[string]any, error) {
				return podsizes.DefaultResources(ctx, database)
			}
			projSvc.PodSizeResources = func(ctx context.Context, name string) (map[string]any, bool, error) {
				return podsizes.ResourcesFor(ctx, database, name)
			}
		}
		registryAuth = &registryauth.Store{Kube: kc, Namespace: *namespace, Host: builds.RegistryHost}
		// Fresh installs create kuso-registry-auth without htpasswd; the
		// registry waits until this fills it.
		go registryAuth.CompleteLoop(ctx, 30*time.Second, logger.Warn)
		builds.SetRegistryAuth(func(ctx context.Context) (string, bool) {
			c, err := registryAuth.Get(ctx)
			if err != nil || c == nil {
				return "", false
			}
			return c.BasicAuth(), true
		})
		buildSvc = builds.New(kc, *namespace)
		buildSvc.NSResolver = nsResolver
		// Branch heads for repos no GitHub App installation covers.
		buildSvc.Remote = &gitremote.Inspector{}
		buildSvc.Images = builds.NewInClusterImageDeleter(builds.RegistryHost)
		projSvc.Promotions = buildSvc
		projSvc.Images = &imagecheck.Resolver{InClusterHost: builds.RegistryHost, InCluster: buildSvc.Images.ResolveTagDigest}
		if vulnGate != nil {
			projSvc.ImageGate = vulnGate
		}
		buildSvc.RegistryAuth = registryAuth
		buildkitTLS := &buildkittls.Store{Kube: kc, Namespace: *namespace}
		go func() {
			buildkitTLS.EnsureLoop(ctx, 30*time.Second, logger.Warn)
			// Upgraded installs run the daemon without client auth until
			// this turns it on (review ISO-1). It waits for an idle build
			// queue so the daemon restart interrupts nothing.
			buildkitTLS.AutoEnableLoop(ctx, 2*time.Minute, func(ctx context.Context) (bool, error) {
				inFlight, err := kc.ListKusoBuildsFiltered(ctx, "", builds.LabelBuildState+"!="+builds.BuildStateDone, nil)
				if err != nil {
					return false, err
				}
				// A build Job is capped at 1h, so a non-done CR older than
				// 3h is a stray that would otherwise hold this off forever.
				cutoff := time.Now().Add(-3 * time.Hour)
				for i := range inFlight {
					if !inFlight[i].Spec.Done && inFlight[i].CreationTimestamp.After(cutoff) {
						return true, nil
					}
				}
				return false, nil
			}, logger)
		}()
		buildSvc.BuildkitTLS = buildkitTLS
		// Cluster-wide concurrent-build cap. Defaults to 2 — sized
		// for the 2-core indie box where 2 kaniko Jobs (1.5 CPU each)
		// already saturate the node. Operators with bigger machines
		// raise this with KUSO_BUILD_MAX_CONCURRENT. To effectively
		// disable the cap on large clusters, set it to a high number
		// (e.g. 999); the envInt helper rejects 0 / negative.
		// MaxConcurrentBuilds is the static fallback. The live value
		// comes from the Settings table (admin-tunable via /settings)
		// — see buildsSettingsAdapter below.
		// Adaptive default: when the operator hasn't pinned the env
		// var, size the static fallback to the cluster's allocatable
		// CPU. The live value still wins (Settings.GetBuildSettings),
		// so an admin who tuned /settings stays tuned; this only
		// changes what a fresh install sees on first boot.
		//
		// Sized to buildkitd capacity, see adaptiveBuildCap.
		defaultBuildCap := adaptiveBuildCap(ctx, kc, *namespace, logger)
		buildSvc.MaxConcurrentBuilds = envInt("KUSO_BUILD_MAX_CONCURRENT", defaultBuildCap)
		// A build node joined or removed moves the cap without a restart.
		if os.Getenv("KUSO_BUILD_MAX_CONCURRENT") == "" {
			go refreshBuildCap(ctx, buildSvc, kc, *namespace, logger)
		}
		buildSvc.AdmitTimeout = time.Duration(envInt("KUSO_BUILD_ADMIT_TIMEOUT_SECONDS", 60)) * time.Second
		buildSvc.Settings = buildsSettingsAdapter{db: database}
		// Notifier on Service emits build.superseded when a new build
		// for the same (project, service) cancels an in-flight one.
		// The Poller has its own Notifier slot for build.{succeeded,
		// failed} events.
		buildSvc.Notifier = notifyAdapter{notifyDisp}
		// Rollback fallback: when retention has GC'd a build's CR, resolve
		// its image from the archived BuildRecord so rollback still works
		// for builds within the image-retention window.
		buildSvc.RecordLookup = buildRecordLookupAdapter{database}
		buildSvc.CI = ghBridge
		// GC the per-(project,service) lock map every 15min. Without
		// this, ephemeral preview-env services (created/torn down on
		// every PR) leave one mutex pointer behind forever — slow
		// memory growth on churn-heavy clusters.
		buildSvc.RunServiceLockGC(ctx)
		projSvc.RunServiceLockGC(ctx)
		logsSvc = logs.New(kc, *namespace)
		logsSvc.NSResolver = nsResolver
		// BuildLogs fallback: when a build:<id> stream lands but the
		// kaniko pod has been GC'd, the stream serves the archived
		// tail from the BuildLog table. Wired here so logs and
		// builds packages stay decoupled (each takes a small
		// interface, main.go is the composition root).
		logsSvc.BuildLogs = database
		logsSvc.BuildHistory = database
		logsSvc.BuildLogRetentionDays = envInt("KUSO_BUILD_LOG_RETENTION_DAYS", 30)
		cfgSvc = config.New(kc, *namespace)
		statSvc = status.New(kc, 5*time.Minute)
		addonSvc = addons.New(kc, *namespace)
		addonSvc.NSResolver = nsResolver
		// Record addon config changes to the revision history (same sink
		// as service revisions) so the History tab can show + revert them.
		if database != nil {
			addonSvc.RecordRevision = func(ctx context.Context, project, kind, name, summary string, snapshot []byte) {
				actor := auth.ActorName(ctx)
				_ = database.InsertRevision(ctx, db.Revision{
					Project: project, Kind: kind, Name: name,
					Actor: actor, Summary: summary, Snapshot: snapshot,
				})
			}
		}
		cronSvc = crons.New(kc, *namespace)
		cronSvc.NSResolver = nsResolver
		// Same revision sink as services (nil when there's no DB).
		cronSvc.RecordRevision = projSvc.RecordRevision
		goSafe(logger, "heal-project-cron-secrets", func() { cronSvc.HealProjectCronSecrets(ctx, logger) })
		runSvc = runs.New(kc, *namespace, logger.With("component", "runs"))
		runSvc.NSResolver = nsResolver
		runSvc.Notifier = runsNotifyAdapter{notifyDisp}
		if database != nil {
			runSvc.LogArchive = database
			runSvc.Sizes = func(ctx context.Context, name string) (map[string]any, string, bool, error) {
				if name == "" {
					var err error
					if name, err = podsizes.DefaultName(ctx, database); err != nil || name == podsizes.None {
						return nil, "", true, err
					}
				}
				res, ok, err := podsizes.ResourcesFor(ctx, database, name)
				return res, name, ok, err
			}
		}
		runSvc.Audit = auditSvc
		runSvc.SandboxQuota = envInt("KUSO_SANDBOX_MAX_PER_PROJECT", runs.DefaultSandboxQuota)
		runSvc.SandboxUserNS = os.Getenv("KUSO_SANDBOX_USERNS") == "true"
		if buildSvc != nil {
			runSvc.Sources = sandboxSources{buildSvc}
		}
		projectSecretSvc = projectsecrets.New(kc, *namespace)
		projectSecretSvc.NSResolver = nsResolver
		instanceSecretSvc = instancesecrets.New(kc, *namespace)
		// Cluster-shared PG. Manages the optional kuso-managed Postgres
		// instance (StatefulSet on this cluster) AND the registration
		// of an external-PG admin DSN. The background Reconcile loop
		// promotes a freshly-provisioned managed PG from "pending" to
		// "ready" by harvesting the helm-chart's conn Secret and
		// writing the admin DSN into instance-secrets. The Run loop
		// is leader-gated below alongside the other singletons so
		// multi-replica installs don't triple-write the admin DSN.
		instancePGSvc = instancepg.New(kc, *namespace, instanceSecretSvc, logger)
		// Wire the addon→env auto-attach hook so a freshly-created
		// service env starts with envFromSecrets pre-populated for
		// every existing project addon. Without this, services added
		// AFTER an addon boot without DATABASE_URL etc. and crashloop.
		upgradeSvc = &pgupgrade.Service{Kube: kc, Addons: addonSvc, Switcher: projSvc, Audit: auditSvc, Logger: logger.With("component", "addon-upgrade")}
		rehearsalSvc = &rehearsal.Service{Store: database, Kube: kc, Addons: addonSvc, Runner: releaserun.New(kc), HomeNS: *namespace, Logger: logger.With("component", "rehearsal")}
		if buildSvc != nil {
			buildSvc.ForgetFailedRehearsals = database.SupersedeFailedRehearsals
		}
		projSvc.AddonConnSecrets = addonSvc.ConnSecretsForProject
		projSvc.AutoMountConnSecrets = addonSvc.AutoMountConnSecrets
		projSvc.RefreshEnvAddons = addonSvc.RefreshEnvScope
		projSvc.ReferenceableConnSecrets = addonSvc.ReferenceableConnSecrets
		// shared-secret unset must drop subscriptions before rolling pods —
		// see projectsecrets.Service.OnKeyRemoved.
		projectSecretSvc.OnKeyRemoved = projSvc.DropSharedKeyFromServices
		// shared-secret set must attach the key to services that subscribed
		// before it existed — see projectsecrets.Service.OnKeySet.
		projectSecretSvc.OnKeySet = projSvc.ResyncSharedKeySubscribers
		// A scoped override of a subscribed shared key must re-resolve the
		// envs, or the inline shared ref keeps winning (ISO-2).
		if secSvc != nil {
			secSvc.OnKeyChanged = func(ctx context.Context, project, service, key string) error {
				return errors.Join(projSvc.ResyncServiceSharedKey(ctx, project, service, key), projSvc.ResyncSecretFiles(ctx, project, service, key))
			}
			secSvc.CheckUnset = projSvc.CheckSecretKeyUnused
		}
		// Same resolver on the crons service so its onFailure webhook
		// secretRef ownership check (HIGH-1) can tell whether a signing-key
		// secret name belongs to the cron's own project.
		cronSvc.AddonConnSecrets = addonSvc.ConnSecretsForProject
		// Env-group clones write instance-shared addon CRs directly (bypassing
		// addons.Add), so wire the provisioner that mints their per-project DB +
		// <addon>-conn secret — without it the cloned service crashloops on a
		// missing DATABASE_URL secretKeyRef (CreateContainerConfigError).
		projSvc.ProvisionInstanceAddon = addonSvc.ProvisionInstanceAddon
		projSvc.PreflightEnvAddonClone = addonSvc.PreflightEnvClone
		// Teardown mirror: on env-group create partial failure, roll back the
		// per-project DB/role + conn secret a successful ProvisionInstanceAddon
		// left behind, so a mid-clone abort doesn't leak them on the shared server.
		projSvc.CleanupInstanceAddon = addonSvc.CleanupInstanceAddon
		projSvc.KeepAddonData = addonSvc.KeepData
		projSvc.DropInstanceDatabase = addonSvc.DropInstanceDatabase
		projSvc.PurgeRetainedDatabases = addonSvc.PurgeRetainedDatabases
		// Per-env addon provisioning: a new named env (staging/qa) gets its OWN
		// addons (own DB/redis/s3) by default — the same isolation PR previews
		// get. Backed by a previewdb cloner (independent of the github/preview
		// path so it's always available for `kuso environment add`).
		envAddonCloner := previewdb.New(ctx, kc, addonSvc, *namespace, logger.With("component", "env-addons"))
		projSvc.EnvAddons = func(ctx context.Context, project, envScope string, kinds []string, seedAll bool) ([]string, map[string]string, error) {
			return envAddonCloner.EnsureEnvAddonsMapped(ctx, project, envScope, previewdb.EnvAddonOpts{Kinds: kinds, SeedAll: seedAll})
		}
		addonSvc.CloneForEnv = func(ctx context.Context, project, envScope string, kinds []string) error {
			_, err := envAddonCloner.EnsureEnvAddons(ctx, project, envScope, previewdb.EnvAddonOpts{Kinds: kinds})
			return err
		}
		projSvc.EnvAddonsFrom = func(ctx context.Context, project, envScope string, kinds []string, seedAll bool, seedFrom string) ([]string, map[string]string, error) {
			return envAddonCloner.EnsureEnvAddonsMapped(ctx, project, envScope, previewdb.EnvAddonOpts{Kinds: kinds, SeedAll: seedAll, SeedFromScope: seedFrom})
		}
		// Env-group clones inherit production's image but get fresh addons:
		// run the release hook (migrations) against them in the background.
		// releaserun's wait-for-addons init container covers the fresh DB
		// still starting up.
		envReleaseRunner := releaserun.New(kc)
		envReleaseLog := logger.With("component", "env-group-release")
		projSvc.RunEnvRelease = func(env *kube.KusoEnvironment) {
			goSafe(envReleaseLog, "env-group-release", func() {
				rctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
				defer cancel()
				var res releaserun.Result
				err := waitForConnSecrets(rctx, kc.Clientset, env.Namespace, env.Spec.EnvFromSecrets, 3*time.Second)
				if err == nil {
					res, err = envReleaseRunner.Run(rctx, env.Namespace, env, env.Spec.Image)
				}
				if err == nil && res.Outcome == releaserun.OutcomeSucceeded {
					envReleaseLog.Info("release hook succeeded", "env", env.Name, "job", res.JobName)
					return
				}
				msg := res.Message
				if err != nil {
					msg = err.Error()
				}
				envReleaseLog.Warn("release hook failed", "env", env.Name, "job", res.JobName, "outcome", res.Outcome, "err", msg)
				short := strings.TrimPrefix(env.Spec.Service, env.Spec.Project+"-")
				group := env.Labels[kube.LabelEnv]
				notifyDisp.Emit(notify.Event{
					Type:        notify.EventRunFailed,
					Project:     env.Spec.Project,
					Service:     short,
					Env:         group,
					Title:       "✗ Release failed · " + notify.Scope(env.Spec.Project, short, group),
					Description: "The env group's fresh database was not migrated, so the service runs against an empty schema.",
					Body:        msg,
					LogTail:     res.LogTail,
					URL:         notify.ServiceLink(env.Spec.Project, short, "deployments", group),
					Severity:    notify.EnvSeverity(group, "error"),
					Fields:      []notify.EventField{{Name: "Reason", Value: msg, Inline: false}},
					Extra:       map[string]string{"kind": "release"}, // closed by the next deploy
				})
			})
		}
		// Spec reconciler — the apply endpoint reuses the same
		// project + addon services for create/update/delete so the
		// validation rules stay in one place.
		specRecon = &spec.Reconciler{Projects: projSvc, Addons: addonSvc, Crons: cronSvc, Secrets: secSvc}

		retention, err := trash.ParseRetention(os.Getenv("KUSO_TRASH_RETENTION"))
		if err != nil {
			logger.Warn("recycle bin: bad KUSO_TRASH_RETENTION; keeping the default", "err", err)
			retention = trash.DefaultRetention
		}
		binLog := logger.With("component", "trash")
		binSvc = &trash.Service{
			DB: database, Kube: kc, Namespace: *namespace, Projects: projSvc, Addons: addonSvc, Retention: retention, Logger: binLog,
			ProjectPurged: func(ctx context.Context, project string) error {
				return httphandlers.PurgeProjectRows(ctx, database, binLog, project)
			},
			Event: func(ctx context.Context, it *db.TrashItem, action, msg string) {
				sev := "critical"
				if action != "trash.purge" {
					sev = "error"
				}
				e := audit.Entry{User: "system", Severity: sev, Action: action, Pipeline: it.Project, Resource: "kuso" + it.Kind, Message: msg}
				if it.Kind != trash.KindProject {
					e.App = it.Name
				}
				auditSvc.Log(ctx, e)
			},
		}

		// Per-replica workers. These are safe to run on every pod —
		// they don't mutate cluster state or write the same DB rows
		// from multiple replicas.
		//
		// - The updater service still polls GH releases on every pod
		//   so /api/system/version returns fresh data from any
		//   replica, but the actual rollout (StartUpdate) creates
		//   a kube Job and is idempotent enough that a duplicate
		//   request from a second pod no-ops.
		// - cfgSvc (Kuso CR cache) is per-pod state.
		if os.Getenv("KUSO_UPDATER_DISABLED") != "true" {
			// Construct unconditionally — the HTTP handler reads state off
			// this service on every replica. Only the POLLING LOOP is a
			// singleton (see startSingletons): it calls the GitHub releases
			// API against one shared rate limit and patches the operator
			// Deployment, so running it on every replica multiplies both.
			updaterSvc = updater.New(database, kc, *namespace, version.Version(), logger)
			updaterSvc.Notify = notifyDisp
		}
		goSafe(logger, "config", func() {
			cfgSvc.Run(ctx, 60*time.Second, func(err error) {
				logger.Warn("config: reload", "err", err)
			})
		})
		addonSvc.NSResolver = nsResolver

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
		// leaderActive flips on as long as this replica holds the lease,
		// off the moment leaderCtx is cancelled. The notify dispatcher
		// reads it on every webhook fan-out so multi-replica installs
		// don't deliver the same event N times to Slack/Discord.
		var leaderActive atomic.Bool
		notifyDisp.SetLeaderHook(func() bool {
			// Single-replica installs (KUSO_DISABLE_LEADER_ELECTION) skip
			// election entirely; in that mode treat the local replica as
			// always-leader so webhooks still flow.
			if os.Getenv("KUSO_DISABLE_LEADER_ELECTION") == "true" {
				return true
			}
			return leaderActive.Load()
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
		var buildCtrl *buildcontroller.Service
		if kc.Cache != nil {
			if os.Getenv("KUSO_BUILD_CONTROLLER_DISABLED") != "true" {
				buildCtrl = &buildcontroller.Service{
					Kube:         kc,
					Cache:        kc.Cache,
					Namespace:    *namespace,
					Logger:       logger,
					LeaderActive: &leaderActive,
				}
				buildCtrl.Start(ctx)
			}
		}

		var singletonsTenure leaseTenure
		startSingletons := func(workCtx context.Context) {
			gen := singletonsTenure.begin(func() { leaderActive.Store(true) })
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
			go func() {
				<-workCtx.Done()
				singletonsTenure.end(gen, func() {
					serverstate.UnregisterLoop(
						serverstate.LoopRunsPoller,
						serverstate.LoopErrorScan,
						serverstate.LoopHealth,
						serverstate.LoopInstancePG,
						serverstate.LoopAuditCheckpoint,
					)
				})
			}()
			// Updater poll loop: leader-only. Every replica used to run
			// it, so an N-replica deploy made N GitHub calls per tick
			// against one shared rate limit and raced N operator-
			// Deployment patches. The updater's HTTP surface still works
			// on every replica — only this loop is gated.
			if updaterSvc != nil {
				goSafe(logger, "updater", func() { updaterSvc.Run(workCtx) })
			}
			// Just became leader: sweep every in-flight KusoBuild once so a
			// build created during the ~15s lease transfer (when both the
			// outgoing and incoming leader skip its Add event) gets its Job
			// rendered now, instead of stalling until the informer's 10-min
			// resync. Idempotent — reconcile no-ops when the Job exists.
			if buildCtrl != nil {
				buildCtrl.ResyncActive(workCtx)
			}
			// Resume interrupted preview-DB clone seeds. seedAsync runs in a
			// plain goroutine with in-memory state; a restart between clone
			// creation and seed completion used to strand a half-seeded (empty)
			// clone until the next PR resync. Clones still carrying the
			// seed-pending annotation get their seed re-kicked here; ones whose
			// seed Job already succeeded just get the stale marker cleared.
			// Leader-gated like the other singleton sweeps so multi-replica
			// installs don't double-seed, and idempotent across acquisitions.
			goSafe(logger, "resume-pending-seeds", func() { envAddonCloner.RunSeedResume(workCtx) })
			// One-shot backfills for addon state written before two fixes:
			// named-env clones missing their source annotation, and
			// instance-backed conn Secrets in custom project namespaces
			// that still carry a bare (unresolvable) instance host.
			// Idempotent; leader-gated so replicas don't race the writes.
			if addonSvc != nil {
				goSafe(logger, "addon-boot-heal", func() {
					hl := logger.With("component", "addon-boot-heal")
					if n, err := addonSvc.HealCloneSourceAnnotations(workCtx, hl); err != nil {
						hl.Warn("clone source backfill", "stamped", n, "err", err)
					} else {
						hl.Info("clone source backfill done", "stamped", n)
					}
					if n, err := addonSvc.HealInstanceConnHosts(workCtx, hl); err != nil {
						hl.Warn("instance conn host heal", "healed", n, "err", err)
					} else {
						hl.Info("instance conn host heal done", "healed", n,
							"note", "consuming pods pick up rewritten hosts on their next restart")
					}
				})
			}
			// Control-plane DB outages, reported once it is back. Not in the
			// liveness registry: it beats on no fixed tick.
			goSafe(logger, "db-outage-report", func() {
				httpsrv.ReportDBOutages(workCtx, notifyDisp.EmitDurable, 5*time.Second)
			})
			// Variables Secrets deleted outside kuso: put back, and say so.
			// Not in the liveness registry: it beats on no fixed tick.
			goSafe(logger, "secretguard", func() {
				(&secretguard.Guard{
					Kube: kc, Namespace: *namespace, Emit: notifyDisp.Emit,
					Logger:          logger.With("component", "secretguard"),
					MissingFromCopy: projSvc.VarsMissingFromCopy,
				}).Run(workCtx)
			})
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
				singletonsTenure.end(gen, func() {
					leaderActive.Store(false)
					serverstate.SetLeading(false)
				})
			}()
			if pollerEnabled {
				buildPoller := &builds.Poller{
					Svc: buildSvc,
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
					Notifier:      notifyAdapter{notifyDisp},
					LogArchive:    buildArchiveAdapter{database},
					ReleaseRunner: productionReleaseRunner(kc, rehearsalSvc),
					// Pre-deploy snapshot: for opted-in services, snapshot
					// subscribed postgres addons before the release hook runs.
					Snapshotter: func() builds.Snapshotter {
						a := newSnapshotAdapter(kc, *namespace)
						a.addons.NSResolver = nsResolver
						return &builds.PredeploySnapshotter{Kinds: a, Jobs: a}
					}(),
					// Image-retention sweep: untag build images past the
					// rollback window so the registry doesn't grow
					// unbounded. NewInClusterImageDeleter returns nil for
					// external-registry clusters → sweep self-disables.
					ImageDeleter: builds.NewInClusterImageDeleter(builds.RegistryHost),
					ImageRecords: imageRecordsAdapter{database},
					// Build reuse copies a sibling's image between repos.
					ImageCopier: builds.NewInClusterImageCopier(builds.RegistryHost),
					// GitHub commit statuses; inert until ghBridge.set.
					CommitStatuses: ghBridge,
					OnBuildCheck:   bumpChecks.react,
				}
				// With deploy checks off no verdict ever replaces the
				// pending deploy check, so bump PRs would never go green.
				if !verdict.Disabled() {
					buildPoller.DeployVerdicts = database
				}
				// Only a non-nil gate goes into the interface: a nil
				// *Gate there would read as "gate present" and panic.
				if vulnGate != nil {
					buildPoller.VulnGate = vulnGate
					buildPoller.VulnGateBlockOnTimeout = os.Getenv("KUSO_VULN_GATE_ON_TIMEOUT") == "block" || vulnGate.FailClosed
				}
				activeBuildPoller.Store(buildPoller)
				goSafe(logger, "build-poller", func() { buildPoller.Run(workCtx) })
			}
			if os.Getenv("KUSO_HEALTH_DISABLED") != "true" {
				// Register in the liveness registry only inside the same guard
				// that starts it — the same "register only if it will run+beat"
				// discipline the cluster-singleton loops use. health.New always
				// sets Interval=HeartbeatInterval, so registration + beat agree.
				serverstate.RegisterLoop(serverstate.LoopHealth, health.HeartbeatInterval)
				goSafe(logger, "health", func() {
					hw := health.New(kc, *namespace, notifyDisp, logger)
					hw.Store = database
					hw.Forecasts = database
					hw.OpenAlerts = database
					if buildSvc != nil {
						hw.BuildBacklog = buildSvc.QueueBacklog
					}
					hw.Run(workCtx)
				})
			}
			// Not registered in the liveness registry: a failing ping is
			// the external monitor's signal, not a reason to restart us.
			if hb := health.HeartbeatFromEnv(logger, database.DB.PingContext); hb != nil {
				goSafe(logger, "heartbeat", func() { hb.Run(workCtx) })
			}
			// Build controller moved out of startSingletons. It
			// installs informer handlers at boot (one-shot, gated
			// on leaderActive) — the previous shape registered a
			// fresh handler on every leader acquire, leaking N
			// handlers across N re-elections. See the LIFETIME
			// comments in internal/buildcontroller for the bug
			// we're avoiding.
			if os.Getenv("KUSO_PREVIEW_CLEANUP_DISABLED") != "true" {
				goSafe(logger, "preview-cleanup", func() { runPreviewCleanup(workCtx, projSvc, logger) })
			}
			if os.Getenv("KUSO_FINALIZER_SWEEP_DISABLED") != "true" {
				sweepNamespaces := func(c context.Context) []string {
					if buildSvc == nil {
						return []string{*namespace}
					}
					return buildSvc.ScanNamespaces(c)
				}
				goSafe(logger, "finalizer-sweep", func() { runFinalizerSweep(workCtx, kc, sweepNamespaces, logger) })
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
							if buildSvc == nil {
								return []string{*namespace}
							}
							return buildSvc.ScanNamespaces(c)
						},
						Logger: logger.With("component", "helm-history"),
					}
					goSafe(logger, "helm-history", func() { pruner.Run(workCtx) })
				}
			}
			goSafe(logger, "controlplane-backup-key", func() {
				kctx, kcancel := context.WithTimeout(workCtx, 30*time.Second)
				defer kcancel()
				if created, err := kube.EnsureControlPlaneBackupKey(kctx, kc.Clientset, *namespace); err != nil {
					logger.Warn("control-plane backup key: ensure failed; CP dumps stay unencrypted", "err", err)
				} else if created {
					logger.Info("control-plane backup key created; export it with `kuso backup keys export`")
				}
			})
			if os.Getenv("KUSO_DAILY_CLEANUP_DISABLED") != "true" {
				// Maintenance(): the janitor's bulk deletes run without the
				// request-path statement timeout.
				goSafe(logger, "daily-cleanup", func() {
					runDailyCleanup(workCtx, database.Maintenance(), database.Maintenance().AsLogDB(), kc, buildSvc, *namespace, logger)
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
				goSafe(logger, "log-partition-migration", func() {
					mctx, mcancel := context.WithTimeout(workCtx, 30*time.Minute)
					defer mcancel()
					if err := database.Maintenance().MigrateLogLineToPartitioned(mctx, logger.With("component", "log-partition")); err != nil {
						logger.Error("log-partition migration failed", "err", err)
					}
				})
			}
			if os.Getenv("KUSO_PLATFORM_HARDEN_DISABLED") != "true" {
				goSafe(logger, "platformharden", func() {
					platformharden.Run(workCtx, kc, logger)
					platformharden.EnsureIngressLimits(workCtx, kc, logger)
					platformharden.RightSizeSingleNode(workCtx, kc, *namespace, logger)
				})
			}
			// Replays service saves whose env writes didn't all land. Not in
			// the heartbeat registry: a pass over a stuck cluster can outlast
			// its interval.
			if projSvc != nil {
				goSafe(logger, "propagation-repair", func() { projSvc.RunPropagationRepair(workCtx) })
				// Env-group creates and deletes a server died in.
				goSafe(logger, "env-group-ops", func() { projSvc.RunEnvGroupOps(workCtx) })
				// Service renames a server died in, or couldn't undo.
				goSafe(logger, "rename-repair", func() { projSvc.RunRenameRepair(workCtx) })
			}
			// Likewise for addon adds and deletes cut off before every env of
			// the project had followed.
			if addonSvc != nil {
				goSafe(logger, "addon-mounts-repair", func() { addonSvc.RunMountsRepair(workCtx) })
			}
			// Purges recycle bin items whose time is up. Not in the heartbeat
			// registry, for the reason propagation-repair isn't.
			if binSvc.Enabled() {
				goSafe(logger, "trash-purge", func() { binSvc.Run(workCtx) })
			}
			goSafe(logger, "platform-manifests", func() {
				platformdrift.Run(workCtx, kc, *namespace, logger.With("component", "platform-manifests"))
			})
			// Per-service shared-secret subscription migration
			// (v0.16.11). Seeds spec.sharedEnvKeys for any service
			// still on the legacy "nil = mount all" path; idempotent
			// + bounded — finishes in seconds even for large clusters
			// since it only touches services where the field is nil.
			// Best-effort: failure on any one service doesn't fail the
			// migration; we just log and move on.
			if os.Getenv("KUSO_SHARED_ENV_KEYS_MIGRATION_DISABLED") != "true" {
				goSafe(logger, "shared-env-keys-migration", func() {
					mctx, mcancel := context.WithTimeout(workCtx, 10*time.Minute)
					defer mcancel()
					projSvc.MigrateLegacySharedEnvKeys(mctx, logger.With("component", "shared-env-keys-migration"))
				})
			}
			// Addon-mount subscription migration (v0.16.23). Seeds
			// spec.SubscribedAddons for any service still on the
			// legacy auto-mount-all path. Same shape as the shared-
			// env-keys migration — idempotent + bounded — runs after
			// the shared-env-keys one so both fields settle before the
			// env-CR pod rolls.
			if os.Getenv("KUSO_SUBSCRIBED_ADDONS_MIGRATION_DISABLED") != "true" {
				goSafe(logger, "subscribed-addons-migration", func() {
					mctx, mcancel := context.WithTimeout(workCtx, 10*time.Minute)
					defer mcancel()
					projSvc.MigrateLegacySubscribedAddons(mctx, logger.With("component", "subscribed-addons-migration"))
				})
			}
			if os.Getenv("KUSO_ERRORSCAN_DISABLED") != "true" {
				serverstate.RegisterLoop(serverstate.LoopErrorScan, errorscan.HeartbeatInterval)
				goSafe(logger, "errorscan", func() {
					(&errorscan.Scanner{
						DB:        database,
						Logger:    logger,
						Interval:  errorscan.HeartbeatInterval,
						BatchSize: 500,
						// Batches grow with the backlog so one tick can
						// drain up to MaxLag (SCL-5).
						MaxBatchSize: 5000,
						TickBudget:   25 * time.Second,
						Pods:         podKinds,
						OnSkip:       errorScanSkipNotifier(notifyDisp),
					}).Run(workCtx)
				})
			}
			// Runs phase-write poller. Observes Job terminal
			// transitions and stamps run-phase / completedAt /
			// message annotations onto the parent KusoRun CR so
			// the UI + CLI can render "this run succeeded" vs
			// "this run failed with <msg>" without relying on raw
			// kube. Leader-gated by living inside startSingletons.
			if runSvc != nil && os.Getenv("KUSO_RUNS_POLLER_DISABLED") != "true" {
				serverstate.RegisterLoop(serverstate.LoopRunsPoller, runs.HeartbeatInterval)
				goSafe(logger, "runs-poller", func() {
					(&runs.Poller{
						Svc:          runSvc,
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
			if os.Getenv("KUSO_INSTANCEPG_DISABLED") != "true" && instancePGSvc != nil {
				serverstate.RegisterLoop(serverstate.LoopInstancePG, instancepg.HeartbeatInterval)
				goSafe(logger, "instancepg", func() { instancePGSvc.Run(workCtx, 0) })
			}
			goSafe(logger, "production-rule-notice", func() { announceProductionRule(workCtx, database, notifyDisp.Emit, logger) })
			// Audit hash-chain checkpoints go out through notify so the
			// chain heads exist somewhere the DB credentials can't reach.
			// Run beats every tick, including no-op ones.
			if auditSvc.Enabled && !audit.CheckpointsDisabled() {
				serverstate.RegisterLoop(serverstate.LoopAuditCheckpoint, audit.CheckpointTick)
				goSafe(logger, "audit-checkpoint", func() {
					(&audit.Checkpointer{
						Svc:      auditSvc,
						Notify:   notifyDisp,
						Interval: audit.CheckpointInterval(),
						Logger:   logger.With("component", "audit-checkpoint"),
					}).Run(workCtx)
				})
			}
		}
		if os.Getenv("KUSO_DISABLE_LEADER_ELECTION") == "true" {
			// Replicas=1 escape hatch: skip the lease lock and start
			// every singleton against the parent ctx. Use only for
			// single-replica deploys that don't want a Lease object
			// in their kube namespace.
			startSingletons(ctx)
		} else {
			go leader.RunWhenLeader(ctx, leader.Config{
				Namespace: *namespace,
				LockName:  "kuso-server-singletons",
				Identity:  os.Getenv("HOSTNAME"),
				Client:    kc.LeaseClient(),
				Logger:    logger,
				Run:       startSingletons,
			})
		}

		// The preview dispatcher serves GitHub App webhooks and the merge
		// request events deploy hooks receive, so it exists without the App.
		disp := ghpkg.NewDispatcher(kc, buildSvc, *namespace, logger)
		disp.NSResolver = nsResolver
		// Wire the spec reconciler so a push to the default
		// branch fetches kuso.yaml via the GitHub Contents API
		// and applies it before builds run (config-as-code).
		// nil when kube is unavailable — the step is skipped.
		disp.Reconciler = specRecon
		disp.Audit = auditSvc
		// Wire secrets so PR-close cleanup wipes per-env
		// secrets along with the env CR. Without this, every
		// closed PR leaks <project>-<service>-pr-N-secrets.
		disp.Secrets = secSvc
		// Branch envs go through the full env delete on branch delete,
		// so their clones and volumes are reclaimed like a TTL expiry.
		disp.DeleteEnvironment = projSvc.DeleteEnvironment
		// v0.17.0 Phase 2: reviewer-page integration. The
		// reviewer URL is posted as a PR comment and SHARED WITH
		// THE CLIENT, so it must NOT expose the internal platform
		// domain (KUSO_DOMAIN, e.g. kuso.sislelabs.com). Use an
		// explicit neutral review host via KUSO_REVIEW_BASE_URL
		// (e.g. https://review.example.com/r), pointed at the kuso
		// server via DNS + ingress. If it's unset we deliberately
		// leave ReviewBaseURL empty — ensureReviewerSurface then
		// skips posting a reviewer URL rather than leaking the ops
		// domain. (Previously this fell back to KUSO_DOMAIN/r,
		// which handed the client the internal platform hostname.)
		if database != nil {
			disp.DB = database
			disp.ReviewBaseURL = strings.TrimSpace(os.Getenv("KUSO_REVIEW_BASE_URL"))
			if disp.ReviewBaseURL == "" {
				logger.Warn("reviewer URL disabled: set KUSO_REVIEW_BASE_URL to a neutral review host (e.g. https://review.example.com/r) — refusing to leak KUSO_DOMAIN to clients")
			}
		}
		// Pre-populate preview envs with the project's addon
		// connection secrets so the pod boots with DATABASE_URL
		// + REDIS_URL + every other addon-conn env. The shared
		// project secret is appended in dispatcher.ensurePreviewEnv.
		if addonSvc != nil {
			disp.AddonConnSecrets = addonSvc.ConnSecretsForProject
			disp.AutoMountConnSecrets = addonSvc.AutoMountConnSecrets
			// Per-PR postgres clones so reviewers don't share
			// production data. Default ON as of v0.17.4 — the
			// shared-prod fallback (every preview reads/writes
			// the production DB) was too easy to footgun for
			// users who didn't know it existed. Opt out with
			// KUSO_PREVIEW_DB_DISABLED=true for clusters where
			// pg_dump|psql per spawn saturates capacity.
			if os.Getenv("KUSO_PREVIEW_DB_DISABLED") != "true" {
				disp.PreviewDB = previewdb.New(ctx, kc, addonSvc, *namespace, logger.With("component", "previewdb"))
			}
			disp.Notifier = notifyAdapter{notifyDisp}
		}
		previewDisp = disp

		// GitHub App is opt-in; if env vars are missing the webhook +
		// install routes simply aren't registered.
		ghCfg, err := ghpkg.LoadConfig()
		if err != nil {
			logger.Error("github: config", "err", err)
		} else if ghCfg.IsConfigured() {
			ghCli, err := ghpkg.NewClient(ghCfg)
			if err != nil {
				logger.Error("github: client", "err", err)
			} else {
				ghCache := ghpkg.NewDBCache(database)
				disp.WithGithubCache(ghCli, ghCache)
				ghDeps = &httpsrv.GithubDeps{Cfg: ghCfg, Client: ghCli, Cache: ghCache, Dispatcher: disp}
				// Hand the github client to the build service so it can
				// mint a fresh installation token when seeding the
				// clone secret on every build.
				buildSvc.Tokens = ghCli
				// Auto-resolve installations by repo owner. Same cache
				// the UI's `/api/github/installations` endpoint reads,
				// so when a user types a github URL into AddService
				// for a repo their installed App can read, the build
				// finds the installation without manual config.
				buildSvc.InstallResolver = ghInstallResolverFunc(func(ctx context.Context, owner, repo string) (int64, error) {
					return ghpkg.ResolveInstallationForRepo(ctx, ghCache, owner, repo)
				})
				// Preflight before kaniko: catches "App not installed on
				// this owner" / "repo deleted" / "renamed without
				// updating kuso" with one HTTP round-trip instead of a
				// 30-60s failed-clone cycle.
				buildSvc.RepoAccess = ghCli
				ghBridge.set(ghCli)
				// Preview TTL sweep gate: before deleting an expired
				// preview env, ask GitHub whether its PR is still open
				// on any of the project's repos (project defaultRepo +
				// each service's spec.repo — multi-repo projects preview
				// per-service repos). Open → the sweep extends the TTL
				// instead of tearing down an active PR's preview.
				projSvc.PreviewPROpen = func(ctx context.Context, project string, prNumber int) (bool, error) {
					ns := *namespace
					if nsResolver != nil {
						ns = nsResolver.NamespaceFor(ctx, project)
					}
					var urls []string
					// A failed project read must surface, not degrade to
					// "no repos": for a single-repo project (services carry
					// no spec.repo) a transient apiserver error here would
					// yield zero URLs → PROpenInAny answers (false, nil) →
					// the sweep tears down a possibly-open PR's preview.
					proj, err := kc.GetKusoProject(ctx, *namespace, project)
					if err != nil {
						return false, fmt.Errorf("get project %s: %w", project, err)
					}
					if proj != nil && proj.Spec.DefaultRepo != nil {
						urls = append(urls, proj.Spec.DefaultRepo.URL)
					}
					svcs, err := kc.ListKusoServices(ctx, ns)
					if err != nil {
						return false, fmt.Errorf("list services: %w", err)
					}
					for i := range svcs {
						s := &svcs[i]
						if s.Spec.Project != project && s.Labels[kube.LabelProject] != project {
							continue
						}
						if s.Spec.Repo != nil && s.Spec.Repo.URL != "" {
							urls = append(urls, s.Spec.Repo.URL)
						}
					}
					return ghCli.PROpenInAny(ctx, ghCache, urls, prNumber)
				}
			}
		}
	}

	// Autonomous incident-response agent. The Manager is ALWAYS constructed
	// now — enable/disable + the trigger/cap/cooldown knobs live in the DB
	// (db.IncidentAgentConfig) and are read via a cached ConfigProvider, so
	// the settings UI hot-reloads without a redeploy. The KUSO_INCIDENT_*
	// env vars only SEED the DB config on first boot (back-compat for
	// env-configured installs).
	var incidentMgr *incidents.Manager
	var incidentCfgProvider *incidents.DBConfigProvider
	{
		// Seed-once from env if no incident.* config exists yet.
		seedCtx, seedCancel := context.WithTimeout(ctx, 5*time.Second)
		if exists, err := database.IncidentAgentConfigExists(seedCtx); err == nil && !exists {
			seed := db.DefaultIncidentAgentConfig()
			seed.Enabled = os.Getenv("KUSO_INCIDENT_AGENT") == "true"
			seed.AgentImage = os.Getenv("KUSO_INCIDENT_AGENT_IMAGE")
			if err := database.SetIncidentAgentConfig(seedCtx, seed, "env-seed"); err != nil {
				logger.Warn("incident: seed config from env", "err", err)
			}
		}
		seedCancel()

		incidentCfgProvider = &incidents.DBConfigProvider{DB: database}

		var repoResolver incidents.RepoResolver
		if ghDeps != nil && ghDeps.Client != nil {
			repoResolver = &incidents.GithubRepoResolver{
				Kube:      kubeClient,
				Tokens:    ghDeps.Client,
				Namespace: *namespace,
			}
		}
		incidentMgr = &incidents.Manager{
			DB:        database,
			Kube:      kubeClient,
			Notify:    notifyDisp,
			Config:    incidentCfgProvider,
			Namespace: *namespace,
			Spawner: &incidents.KubeSpawner{
				Kube:      kubeClient,
				Namespace: *namespace,
				// The kuso-server Service listens on :80 (→ container :3000).
				APIBaseURL: envOr("KUSO_INCIDENT_API_URL", "http://kuso-server.kuso:80"),
				// Fallback default image; the config's AgentImage override wins.
				AgentImage: envOr("KUSO_INCIDENT_AGENT_IMAGE", "ghcr.io/sislelabs/kuso-incident-agent:latest"),
				Repos:      repoResolver,
				Config:     incidentCfgProvider,
				// Agent log access is granted in the incident project's
				// namespace only.
				ProjectNamespace: kube.NewProjectNamespaceResolver(kubeClient, *namespace).NamespaceFor,
				CloneOnly:        os.Getenv("KUSO_INCIDENT_CLONE_ONLY") == "true",
				Logger:           logger.With("component", "incident-spawner"),
			},
			Logger: logger.With("component", "incidents"),
		}
		// The Hook self-gates on the live config (disabled → no-op), so it's
		// always registered.
		notifyDisp.SetEventHook(incidentMgr.Hook)
		logger.Info("incident-response agent wired (enable/configure via /settings/incident-agent)")
	}

	vulnGateInvalidate := func() {
		if vulnGate != nil {
			vulnGate.InvalidateSettings()
		}
	}
	// Per-service CPU/memory history for the Metrics panel. Sampled on
	// every replica rather than under the leader lease: whichever replica
	// serves the request reads its own store. Five-minute buckets go to
	// Postgres and are loaded back here, so a restart keeps the history.
	var usageStore *podusage.Store
	if kubeClient != nil {
		usageStore = podusage.NewStore()
		if database != nil {
			persister := &podusage.Persister{DB: database, Store: usageStore, Logger: logger.With("component", "podusage")}
			loadCtx, cancelLoad := context.WithTimeout(ctx, 15*time.Second)
			if err := persister.Load(loadCtx, time.Now()); err != nil {
				logger.Warn("podusage: loading saved history failed; starting empty", "err", err)
			}
			cancelLoad()
			goSafe(logger, "podusage-persist", func() { persister.Run(ctx) })
		}
		usageSampler := &podusage.Sampler{Kube: kubeClient, Store: usageStore, Logger: logger.With("component", "podusage")}
		goSafe(logger, "podusage", func() { usageSampler.Run(ctx) })
	}
	if kubeClient != nil {
		httphandlers.WarmInsights()
	}
	goSafe(logger, "db-watch", func() { httpsrv.WatchDB(ctx, httpsrv.Deps{DB: database, Logger: logger}, 5*time.Second) })
	r := httpsrv.NewRouter(httpsrv.Deps{
		DB:                    database,
		RegistryAuth:          registryAuth,
		Incidents:             incidentMgr,
		IncidentCfgInvalidate: incidentCfgProvider.Invalidate,
		VulnGateInvalidate:    vulnGateInvalidate,
		LogDB:                 logDB,
		Issuer:                issuer,
		Projects:              projSvc,
		Secrets:               secSvc,
		Builds:                buildSvc,
		Logs:                  logsSvc,
		Config:                cfgSvc,
		Status:                statSvc,
		Addons:                addonSvc,
		Upgrade:               upgradeSvc,
		Rehearsals:            rehearsalSvc,
		Crons:                 cronSvc,
		Runs:                  runSvc,
		ProjectSecrets:        projectSecretSvc,
		InstanceSecrets:       instanceSecretSvc,
		InstancePG:            instancePGSvc,
		Audit:                 auditSvc,
		Github:                ghDeps,
		Previews:              previewDisp,
		Notify:                notifyDisp,
		Spec:                  specRecon,
		Trash:                 binSvc,
		Kube:                  kubeClient,
		Namespace:             *namespace,
		UsageHistory:          usageStore,
		Updater:               updaterSvc,
		Logger:                logger,
		BaseCtx:               ctx,
	})

	handler.set(r)
	logger.Info("kuso-server listening", "addr", *addr, "version", version.Version())

	// LogLine indexes are built CONCURRENTLY here, after the listener,
	// rather than in db.Open: on a large table the build outlasts the
	// startupProbe. sigCtx cancellation leaves an INVALID index that the
	// next boot drops and rebuilds.
	goSafe(logger, "deferred-indexes", func() {
		if err := database.BuildDeferredIndexes(sigCtx, logger.With("component", "deferred-indexes")); err != nil {
			logger.Warn("deferred index build failed; log search/alerts may be slow until next boot", "err", err)
		}
	})

	// nodemetrics, nodewatch, logship, and the alerts engine are all
	// singletons — they sample/scan cluster-wide state and write rows
	// keyed by (nodeName, ts). Two replicas would emit duplicate rows
	// (and double-fire alerts). They live under the leader lease too.
	// Wired here rather than in the earlier startSingletons closure
	// because they need kubeClient, which is initialised in a sibling
	// branch above.
	if kubeClient != nil {
		var clusterTenure leaseTenure
		startKubeSingletons := func(workCtx context.Context) {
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
			gen := clusterTenure.begin(nil)
			go func() {
				<-workCtx.Done()
				clusterTenure.end(gen, func() {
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
			}()

			serverstate.RegisterLoop(serverstate.LoopNodeMetrics, nodemetrics.SampleInterval)
			sampler := &nodemetrics.Sampler{DB: database, Kube: kubeClient, Logger: logger.With("component", "nodemetrics")}
			goSafe(logger, "nodemetrics", func() { sampler.Run(workCtx) })
			serverstate.RegisterLoop(serverstate.LoopProjectMetrics, projectmetrics.SampleInterval)
			projectSampler := &projectmetrics.Sampler{DB: database, Kube: kubeClient, Logger: logger.With("component", "projectmetrics")}
			goSafe(logger, "projectmetrics", func() { projectSampler.Run(workCtx) })
			serverstate.RegisterLoop(serverstate.LoopNodeWatch, nodewatch.DefaultTickInterval)
			watcher := &nodewatch.Watcher{
				Kube:   kubeClient,
				Notify: notifyDisp,
				Logger: logger.With("component", "nodewatch"),
			}
			goSafe(logger, "nodewatch", func() { watcher.Run(workCtx) })
			if addonSvc != nil && kubeClient.Config != nil && !driftrepair.Disabled() {
				if md, err := metadata.NewForConfig(kubeClient.Config); err != nil {
					logger.Warn("drift repair: metadata client", "err", err)
				} else {
					serverstate.RegisterLoop(serverstate.LoopDriftRepair, driftrepair.Interval)
					drift := &driftrepair.Watcher{
						Kube: kubeClient, List: driftrepair.MetadataLister(md), Cached: kubeClient.Cache.ObjectNames, Notify: notifyDisp,
						Logger:     logger.With("component", "drift-repair"),
						OpenAlerts: database.OpenAlerts,
						RepairAddon: func(ctx context.Context, a *kube.KusoAddon) error {
							_, err := addonSvc.Repair(ctx, a.Spec.Project, addons.ShortName(a.Spec.Project, a.Name))
							return err
						},
					}
					goSafe(logger, "drift-repair", func() { drift.Run(workCtx) })
				}
			}
			// Event-driven with a slow safety tick, so no heartbeat.
			isoSyncer := &envisolation.Syncer{
				Kube:     kubeClient,
				HomeNS:   *namespace,
				Logger:   logger.With("component", "envisolation-sync"),
				Settings: database,
			}
			goSafe(logger, "envisolation-sync", func() { isoSyncer.Run(workCtx) })
			// Uptime checks: ping every production web service and notify
			// on down/recovered. Registered only when it will run and
			// beat, like scaledown.
			if !uptime.Disabled() {
				serverstate.RegisterLoop(serverstate.LoopUptime, uptime.Interval)
				uptimeWatcher := &uptime.Watcher{
					Cluster:   uptime.KubeCluster{Kube: kubeClient},
					DB:        database,
					Notify:    notifyDisp,
					Namespace: *namespace,
					Logger:    logger.With("component", "uptime"),
				}
				goSafe(logger, "uptime", func() { uptimeWatcher.Run(workCtx) })
			}
			// Dependency bumps: Renovate Jobs per GitHub App installation.
			// Needs the App to mint tokens, so it runs (and is registered)
			// only when the App is configured; it beats even when the
			// instance switch is off.
			var depsRun depsTrigger
			if ghDeps != nil && ghDeps.Client != nil && cfgSvc != nil {
				serverstate.RegisterLoop(serverstate.LoopDeps, deps.TickInterval)
				depsWorker := &deps.Worker{
					Kube:      kubeClient,
					Namespace: *namespace,
					Image:     deps.ImageFromEnv(),
					Author:    deps.DefaultAuthor,
					Settings:  func() deps.Settings { return deps.SettingsFrom(cfgSvc.Settings()) },
					Mint:      ghDeps.Client.MintDepsToken,
					Identity:  ghDeps.Client.AppBotIdentity,
					Logger:    logger.With("component", "deps"),

					StatusesWritable: ghDeps.Client.StatusesWritable,
				}
				if ghDeps.Cache != nil {
					depsCache := ghDeps.Cache
					depsWorker.Installation = func(ctx context.Context, owner, repo string) (int64, error) {
						return ghpkg.ResolveInstallationForRepo(ctx, depsCache, owner, repo)
					}
				}
				depsRun = depsWorker
				bumpChecks.setDeps(depsWorker)
				goSafe(logger, "deps", func() {
					depsWorker.Run(workCtx)
					bumpChecks.clearDeps(depsWorker)
				})
			}
			// Deploy checks: a verdict for every new version once its
			// window ends, the guard, and the PR report.
			if !verdict.Disabled() && projSvc != nil && buildSvc != nil {
				serverstate.RegisterLoop(serverstate.LoopDeployCheck, verdict.Interval)
				deployCheck := &verdict.Watcher{
					Cluster:     verdict.KubeCluster{Kube: kubeClient},
					DB:          database,
					Requests:    logDB,
					Actions:     deployCheckActions{proj: projSvc, builds: buildSvc},
					Reporter:    &prReporter{gh: ghBridge, builds: buildSvc, kube: kubeClient, db: database, logger: logger.With("component", "pr-report"), deps: depsRun, notify: notifyDisp},
					Bumps:       &bumpGuard{forge: bridgeForge{gh: ghBridge}, builds: buildSvc, notify: notifyDisp, logger: logger.With("component", "bump-guard")},
					Notify:      notifyDisp,
					Audit:       auditSvc,
					Logger:      logger.With("component", "deploy-check"),
					SampleEvery: reqlog.LoadConfig().SampleEvery,
					RequestLog:  requestLogOn(kubeClient),
				}
				goSafe(logger, "deploy-check", func() { deployCheck.Run(workCtx) })
			}
			// Vulnerability scanning: the queue worker (scan Jobs, one at
			// a time) and the nightly sweep. Only the sweep beats every
			// tick, so only it is registered for liveness; the worker's
			// state is all in Postgres and a new leader resumes it.
			if !vulnscan.Disabled() {
				serverstate.RegisterLoop(serverstate.LoopVulnScan, vulnscan.SweepInterval)
				vulnSweeper := &vulnscan.Sweeper{
					DB:      database,
					Cluster: vulnscan.KubeCluster{Kube: kubeClient},
					Notify:  notifyDisp,
					Logger:  logger.With("component", "vulnscan"),
					Updater: &vulnscan.AddonUpdater{
						DB:        database,
						Cluster:   vulnscan.KubeCluster{Kube: kubeClient},
						Addons:    vulnscan.KubeAddons{Kube: kubeClient},
						Resolver:  vulnscan.PublicDigests{},
						Notify:    notifyDisp,
						Logger:    logger.With("component", "addon-image-updater"),
						Kube:      kubeClient.Clientset,
						Namespace: *namespace,
					},
				}
				vulnWorker := &vulnscan.Worker{
					Kube:      kubeClient.Clientset,
					Namespace: *namespace,
					Store:     database,
					OnFailed:  vulnSweeper.OnScanFailed,
					Logger:    logger.With("component", "vulnscan-worker"),
				}
				goSafe(logger, "vulnscan-sweep", func() { vulnSweeper.Run(workCtx) })
				goSafe(logger, "vulnscan-worker", func() { vulnWorker.Run(workCtx) })
			}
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
			goSafe(logger, "scaledown", func() {
				(&scaledown.Watcher{
					Kube:      kubeClient,
					Namespace: *namespace,
					Logger:    logger.With("component", "scaledown"),
				}).Run(workCtx)
			})
			serverstate.RegisterLoop(serverstate.LoopActivatorFailover, scaledown.FailoverInterval)
			goSafe(logger, "activator-failover", func() {
				(&scaledown.Failover{
					Kube:      kubeClient,
					Namespace: *namespace,
					Logger:    logger.With("component", "activator-failover"),
				}).Run(workCtx)
			})
			// Image-path release trigger: runtime=image services skip the build
			// pipeline, so the build poller never runs their release hook. This
			// watcher reconciles envs with a withheld spec.pendingImage — runs the
			// migration Job and promotes pendingImage→image on success. Leader-gated
			// so only one replica drives it.
			irWatcher := &imagerelease.Watcher{
				Kube:      kubeClient,
				Namespace: *namespace,
				Logger:    logger.With("component", "imagerelease"),
				Release:   productionReleaseRunner(kubeClient, rehearsalSvc),
				Notify: func(project, service, msg string) {
					short := strings.TrimPrefix(service, project+"-")
					notifyDisp.Emit(notify.Event{
						Type:        notify.EventBuildFailed,
						Project:     project,
						Service:     short,
						Title:       fmt.Sprintf("✗ Release failed · %s/%s", project, short),
						Description: "The new image was not deployed; existing pods keep running the previous version.\n" + msg,
						Body:        msg,
						URL:         notify.ServiceLink(project, short, "deployments", ""),
						Severity:    "error",
					})
				},
			}
			if buildSvc != nil {
				irWatcher.Namespaces = buildSvc.ScanNamespaces
				irWatcher.OnPromoted = func(ctx context.Context, env *kube.KusoEnvironment, img kube.KusoImage, build string) error {
					closeReleaseFailure(ctx, notifyDisp, env, logger)
					return buildSvc.FollowImage(ctx, env, img, build)
				}
				a := newSnapshotAdapter(kubeClient, *namespace)
				a.addons.NSResolver = buildSvc.NSResolver
				irWatcher.Snapshot = (&builds.PredeploySnapshotter{Kinds: a, Jobs: a}).Snapshot
			}
			serverstate.RegisterLoop(serverstate.LoopImageRelease, imagerelease.DefaultTickInterval)
			goSafe(logger, "imagerelease", func() { irWatcher.Run(workCtx) })
			// Host package-update advisory — reads the pkg-probe
			// DaemonSet's node annotations and notifies (warn, edge-
			// triggered, restart-safe via the Setting kv) when a node
			// gains fresh available updates. Leader-gated so only one
			// replica notifies.
			pkgWatcher := &pkgupdates.Watcher{
				DB:     database,
				Kube:   kubeClient,
				Notify: notifyDisp,
				Logger: logger.With("component", "pkgupdates"),
			}
			serverstate.RegisterLoop(serverstate.LoopPkgUpdates, pkgupdates.HeartbeatInterval)
			goSafe(logger, "pkgupdates", func() { pkgWatcher.Run(workCtx) })
			// Cron failure detector — watches Job objects labeled
			// kuso.sislelabs.com/cron and dispatches the per-cron
			// onFailure webhook + a notify event on failure. Cluster-
			// singleton via the same leader gate so duplicate alerts
			// don't fire from multiple replicas.
			cwatcher := &cronwatch.Watcher{
				Kube:    kubeClient,
				Notify:  notifyDisp,
				Logger:  logger.With("component", "cronwatch"),
				BaseURL: os.Getenv("KUSO_PUBLIC_URL"),
			}
			if logDB != nil {
				cwatcher.Logs = logDB
			}
			serverstate.RegisterLoop(serverstate.LoopCronWatch, cronwatch.DefaultTickInterval)
			goSafe(logger, "cronwatch", func() { cwatcher.Run(workCtx) })
			if os.Getenv("KUSO_LOGSHIP_DISABLED") != "true" && logDB != nil {
				serverstate.RegisterLoop(serverstate.LoopLogship, logship.HeartbeatInterval)
				ls := logship.New(logDB, kubeClient, *namespace, logger.With("component", "logship"))
				ls.PodKinds = podKinds
				ls.MaintDB = database.Maintenance().AsLogDB()
				ls.Notify = notifyDisp
				// Log drains ride the same lease so each line ships once
				// cluster-wide. Not heartbeat-registered: its loop only
				// reloads config and has no per-tick beat.
				drainFwd := drains.NewForwarder(&drains.SettingStore{DB: database}, logger.With("component", "drains"))
				ls.Tap = drainFwd
				goSafe(logger, "drains", func() { drainFwd.Run(workCtx) })
				goSafe(logger, "logship", func() { ls.Run(workCtx) })
			}
			serverstate.RegisterLoop(serverstate.LoopAlerts, alerts.HeartbeatInterval)
			ae := alerts.New(database, logDB, kubeClient, notifyDisp, logger.With("component", "alerts"))
			goSafe(logger, "alerts", func() { ae.Run(workCtx) })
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
			goSafe(logger, "backupsecret-heal", func() {
				n, err := kubeClient.HealBackupSecrets(workCtx)
				if err != nil {
					logger.Warn("backup secret heal", "healed", n, "err", err)
					return
				}
				if n > 0 {
					logger.Info("backup secret propagated", "namespaces", n)
				}
			})
			goSafe(logger, "backup-scoped-keys", func() {
				(&backupscope.Refresher{
					Kube: kubeClient, Mint: backupscope.Minter{}.Mint, Off: backupscope.Disabled(),
					Logger: logger.With("component", "backupkeys"),
				}).Run(workCtx)
			})
			serverstate.RegisterLoop(serverstate.LoopBackupHealth, backuphealth.DefaultInterval)
			goSafe(logger, "backuphealth", func() {
				(&backuphealth.Watcher{
					Kube:      kubeClient,
					Notify:    notifyDisp,
					Namespace: *namespace,
					Logger:    logger.With("component", "backupwatch"),
				}).Run(workCtx)
			})
			serverstate.RegisterLoop(serverstate.LoopVolumeBackup, volbackup.MaxTick)
			goSafe(logger, "volbackup", func() {
				(&volbackup.Reconciler{
					Kube:      kubeClient,
					Namespace: *namespace,
					Notify:    notifyDisp,
					Logger:    logger.With("component", "volbackup"),
					Beat:      func() { serverstate.LoopHeartbeat(serverstate.LoopVolumeBackup) },
				}).Run(workCtx)
			})
			goSafe(logger, "backupgate", func() {
				limit := envInt("KUSO_BACKUP_MAX_CONCURRENT", backupgate.DefaultLimit)
				if os.Getenv("KUSO_BACKUP_MAX_CONCURRENT") == "0" {
					limit = 0
				}
				(&backupgate.Gate{Kube: kubeClient, Limit: limit, Logger: logger.With("component", "backupgate")}).Run(workCtx)
			})
			goSafe(logger, "backup-jobs", func() {
				(&backupjobs.Watcher{Kube: kubeClient, Notify: notifyDisp, Logger: logger.With("component", "backup-jobs")}).Run(workCtx)
			})
			goSafe(logger, "restore-finisher", func() {
				httphandlers.NewBackupHandler(database, kubeClient, *namespace, logger.With("component", "restore-finisher")).RunRestoreFinisher(workCtx)
			})
			goSafe(logger, "clusterstate", func() {
				(&clusterstate.Archiver{Kube: kubeClient, Namespace: *namespace, Logger: logger.With("component", "clusterstate")}).Run(workCtx)
			})
			if addonSvc != nil {
				goSafe(logger, "credential-recovery", func() {
					addonSvc.RunCredentialRecovery(workCtx, logger.With("component", "credential-recovery"))
				})
				goSafe(logger, "collation-watch", func() {
					addonSvc.RunCollationWatch(workCtx, logger.With("component", "collation-watch"), func(project, addon, databases string) {
						notifyDisp.Emit(notify.AddonCollationChanged(project, addon, databases))
					})
				})
			}
			if upgradeSvc != nil {
				goSafe(logger, "addon-upgrade", func() { upgradeSvc.Run(workCtx) })
			}
			if rehearsalSvc != nil {
				goSafe(logger, "rehearsals", func() { rehearsalSvc.Run(workCtx) })
			}
			goSafe(logger, "pitr", func() {
				w := &pitr.Watcher{
					Kube:      kubeClient,
					Namespace: *namespace,
					Notify:    notifyDisp,
					Audit:     auditSvc,
					Logger:    logger.With("component", "pitr"),
				}
				if addonSvc != nil {
					w.Cleanup = addonSvc.CleanupPITR
				}
				w.Run(workCtx)
			})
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
			goSafe(logger, "incidents", func() { incidentMgr.Run(workCtx) })
			serverstate.RegisterLoop(serverstate.LoopAutoRemediate, 5*time.Minute)
			rhScanner := &reconcilehealth.Scanner{Kube: kubeClient, Images: builds.NewInClusterImageDeleter(builds.RegistryHost), RegistryHost: builds.RegistryHost}
			rhRemediator := &remediate.Remediator{Kube: kubeClient, Audit: auditSvc}
			remediateLoop := remediate.NewScannerLoop(
				rhScanner, rhRemediator, *namespace, 5*time.Minute,
				autoRemediateEnabled, logger.With("component", "auto-remediate"))
			goSafe(logger, "remediate", func() { remediateLoop.Run(workCtx) })
			goSafe(logger, "host-claim-audit", func() {
				envs, err := kubeClient.ListKusoEnvironments(workCtx, "")
				if err != nil {
					logger.Warn("host claim audit: list envs", "err", err)
					return
				}
				for _, p := range projects.HostClaimProblems(envs) {
					logger.Warn("SECURITY: existing domain would be refused today; it keeps serving, review it", "problem", p)
				}
			})
		}
		if os.Getenv("KUSO_DISABLE_LEADER_ELECTION") == "true" {
			startKubeSingletons(ctx)
		} else {
			go leader.RunWhenLeader(ctx, leader.Config{
				Namespace: *namespace,
				LockName:  "kuso-server-cluster-singletons",
				Identity:  os.Getenv("HOSTNAME"),
				Client:    kubeClient.LeaseClient(),
				Logger:    logger,
				Run:       startKubeSingletons,
				// Spread the two singleton groups across replicas so
				// adding a replica adds loop capacity (SCL-6).
				PreferNotHolding: "kuso-server-singletons",
				HasPeers:         func() bool { return kusoServerPeers(kubeClient, *namespace) > 1 },
			})
		}
	}

	<-sigCtx.Done()
	logger.Info("shutdown signal received")

	// Step 1: stop accepting new HTTP requests. The deadline gives
	// in-flight WS log-tails room to close their conn frame after
	// their BaseContext (sigCtx) cancels — 10s wasn't enough and
	// rolling updates left orphan WS readers on the outgoing pod.
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), httpShutdownTimeout)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "err", err)
	}
	// Hijacked connections are not srv.Shutdown's. Commands get what is left
	// of its deadline.
	httphandlers.DrainExec(shutdownCtx)
	// Step 2: give workers `workerDrain` to finish their current
	// tick. They share workerCtx; we cancel it after the timer.
	logger.Info("draining background workers", "timeout", workerDrain)
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), workerDrain)
	defer cancelDrain()
	if p := activeBuildPoller.Load(); p != nil && !p.WaitForPromotions(drainCtx) {
		logger.Warn("build promotions still in flight at shutdown; the next leader's poller retries them")
	}
	<-drainCtx.Done()
	cancelWorkers()
	settled := time.After(shutdownSettle)
	notifyDisp.WaitSends(shutdownSettle)
	// Brief settle to let any goroutine that read ctx.Done() finish
	// its return path. Doesn't need to be exact — Postgres
	// connections close fast.
	<-settled
	logger.Info("shutdown complete")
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

// Shutdown budget. preStop (deploy/server-go.yaml) + these must stay
// inside terminationGracePeriodSeconds, or SIGKILL lands before
// cancelWorkers releases the leader leases (ReleaseOnCancel) and the
// next pod waits a whole LeaseDuration with no singletons running.
// TestShutdownFitsTerminationGrace enforces it.
const (
	httpShutdownTimeout = 20 * time.Second
	workerDrain         = 15 * time.Second
	shutdownSettle      = 2500 * time.Millisecond // DrainExec's last 2 s included
)

// parseTTL accepts the same "<seconds>s" form the TS server's
// JWT_EXPIRESIN env honours, plus standard Go duration strings. Empty
// string → zero, which auth.NewIssuer interprets as the default 10h.
func parseTTL(s string) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d
	}
	// Fall back to the TS-style "<n>s" — already handled by ParseDuration
	// since it accepts "36000s". If we got here, the input was garbage —
	// let auth use its default and log it once.
	slog.Warn("auth: JWT_EXPIRESIN unparsable, using default", "value", s)
	return 0
}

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
func runRegistryOrphanSweep(ctx context.Context, kc *kube.Client, logger *slog.Logger) {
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
	res, err := builds.SweepOrphanRepositories(c, kc, builds.NewInClusterRegistryInventory(builds.RegistryHost),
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
		c, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		now := time.Now()
		if n, err := database.PruneNotificationEvents(c, now.AddDate(0, 0, -notifyDays)); err != nil {
			logger.Warn("daily-cleanup notify", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup notify pruned", "rows", n, "days", notifyDays)
		}
		// Outbox prune: drop successfully-delivered rows older than the
		// same window. Dead-letter rows (attempts >= cap, no deliveredAt)
		// are kept deadLetterDays so operators can audit what was lost —
		// non-zero dead-letter count is itself the alert.
		if n, err := database.PruneOutboxDelivered(c, now.AddDate(0, 0, -notifyDays)); err != nil {
			logger.Warn("daily-cleanup outbox", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup outbox pruned", "rows", n, "days", notifyDays)
		}
		// Dead letters get a longer audit window, but not forever: each
		// row is a full event payload.
		if n, err := database.PruneOutboxDeadLetters(c, now.AddDate(0, 0, -deadLetterDays)); err != nil {
			logger.Warn("daily-cleanup outbox dead letters", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup outbox dead letters pruned", "rows", n, "days", deadLetterDays)
		}
		// Env-var hints carry a raw log line; keep them no longer than logs.
		if n, err := database.PruneEnvHints(c, now.AddDate(0, 0, -logDays)); err != nil {
			logger.Warn("daily-cleanup env-hints", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup env-hints pruned", "rows", n, "days", logDays)
		}
		// OAuth states past their TTL are dead weight; drop them
		// daily. The window is fixed at 24h (way past any realistic
		// callback latency) so we don't add yet another tunable.
		if n, err := database.PruneOAuthStates(c, now.Add(-24*time.Hour)); err != nil {
			logger.Warn("daily-cleanup oauth-state", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup oauth-state pruned", "rows", n)
		}
		// Bootstrap tokens: drop rows whose expiresAt is more than
		// 7 days behind us. Consumed/revoked rows stay in the audit
		// trail until then. This ALSO clears the hashed-jti rows so
		// even a long-term DB leak doesn't ship live join handles.
		if n, err := database.PruneNodeBootstrapTokens(c, now.AddDate(0, 0, -7)); err != nil {
			logger.Warn("daily-cleanup bootstrap-tokens", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup bootstrap-tokens pruned", "rows", n)
		}
		// Error events: same retention as raw logs (default 7 days).
		// Older error groups are no longer actionable; the dashboard's
		// default lookback is 24h anyway.
		if n, err := database.PruneErrorEvents(c, now.AddDate(0, 0, -logDays)); err != nil {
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
		if n, err := database.PruneBuildRecords(c,
			now.AddDate(0, 0, -buildRecordDays), buildRecordKeep); err != nil {
			logger.Warn("daily-cleanup build-records", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup build-records pruned",
				"rows", n, "days", buildRecordDays, "keepPerService", buildRecordKeep)
		}
		// Revoked-token rows beyond their natural expiry. The
		// signature layer rejects expired tokens on its own — once
		// past expiresAt, the revocation row is dead weight.
		if n, err := database.PruneRevokedTokens(c); err != nil {
			logger.Warn("daily-cleanup revoked-tokens", "err", err)
		} else if n > 0 {
			logger.Info("daily-cleanup revoked-tokens pruned", "rows", n)
		}
		// GitHub webhook delivery seen-set. GitHub's last retry
		// happens at ~24h; beyond that, replay protection is moot.
		// Keep 48h of headroom for clock skew.
		if n, err := database.PruneGithubDeliveries(c, now.Add(-48*time.Hour)); err != nil {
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
			if dropped, err := database.PruneLogPartitionsBefore(c, now.AddDate(0, 0, -logDays)); err != nil {
				logger.Warn("daily-cleanup log-partitions", "err", err)
			} else if dropped > 0 {
				logger.Info("daily-cleanup log-partitions dropped", "partitions", dropped, "days", logDays)
			}
			if n, err := logDB.PruneLogsOlderThan(c, now.AddDate(0, 0, -logDays)); err != nil {
				logger.Warn("daily-cleanup logs", "err", err)
			} else if n > 0 {
				logger.Info("daily-cleanup logs pruned", "rows", n, "days", logDays)
			}
			// Provision the next few daily partitions so writes don't
			// hit "no partition for row" when the clock crosses
			// midnight. Idempotent + cheap (one CREATE IF NOT EXISTS
			// per day in the window). No-op when not partitioned.
			if err := database.EnsureLogPartitionWindow(c, now, 3); err != nil {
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
				nss = buildSvc.ScanNamespaces(c)
			}
			totalBuilds, totalOrphans := 0, 0
			for _, ns := range nss {
				if n, err := builds.SweepFinishedBuilds(c, kc, ns, time.Duration(buildHours)*time.Hour, builds.LogAdapter(logger)); err != nil {
					logger.Warn("daily-cleanup builds", "ns", ns, "err", err)
				} else {
					totalBuilds += n
				}
				if n, err := builds.SweepOrphanHelmReleases(c, kc, ns, builds.LogAdapter(logger)); err != nil {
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
			runRegistryOrphanSweep(ctx, kc, logger)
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
			lb, err := buildSvc.LiveBuildNames(c, buildSvc.ScanNamespaces(c))
			if err != nil {
				logger.Warn("daily-cleanup build-logs: skipped, live builds unknown", "err", err)
				liveOK = false
			}
			liveBuilds = lb
		}
		if liveOK {
			if n, err := database.PruneBuildLogs(c, now.AddDate(0, 0, -buildLogDays), liveBuilds); err != nil {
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

// buildCapRefresh is how often the adaptive build cap is sized again.
const buildCapRefresh = 5 * time.Minute

// refreshBuildCap sizes the adaptive build cap to the cluster every
// buildCapRefresh until ctx ends.
func refreshBuildCap(ctx context.Context, svc *builds.Service, kc *kube.Client, home string, logger *slog.Logger) {
	t := time.NewTicker(buildCapRefresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			svc.SetAdaptiveCap(adaptiveBuildCap(ctx, kc, home, logger))
		}
	}
}

// envInt reads an env var as int with a fallback. Used for tunables
// that are days/hours/seconds with a sane default.
// adaptiveBuildCap returns the automatic cluster-wide concurrent-build
// cap: buildkit.DefaultBuildCap over the Ready nodes' allocatable CPU
// and the Ready build daemons (one per eligible node). Every build runs
// inside a daemon, so daemon capacity (daemons × max-parallelism × 2)
// is the ceiling; cluster CPU only lowers it on small boxes. The old
// CPU-only formula admitted up to 8 (unclamped: 40 on 20 nodes) builds
// into one 4-CPU daemon with 3 vertex slots.
//
// Best-effort: a node list error falls back to the daemon-capacity cap.
// An admin's explicit build.maxConcurrent / KUSO_BUILD_MAX_CONCURRENT
// still wins.
func adaptiveBuildCap(ctx context.Context, kc *kube.Client, home string, logger *slog.Logger) int {
	daemons, par := 1, buildkit.MaxParallelism()
	totalMilli := int64(0)
	readyCount := 0
	if kc != nil && kc.Clientset != nil {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		pods, err := kc.Clientset.CoreV1().Pods(home).List(lctx, metav1.ListOptions{LabelSelector: buildkit.PodLabel})
		cancel()
		if err != nil {
			logger.Warn("adaptive build cap: list build daemons", "err", err)
		} else {
			ptrs := make([]*corev1.Pod, len(pods.Items))
			for i := range pods.Items {
				ptrs[i] = &pods.Items[i]
			}
			daemons = max(1, len(buildkit.ReadyDaemons(ptrs)))
		}
	}
	if kc != nil && kc.Clientset != nil {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		nodes, err := kc.Clientset.CoreV1().Nodes().List(lctx, metav1.ListOptions{})
		cancel()
		if err != nil {
			logger.Warn("adaptive build cap: list nodes", "err", err)
		} else {
			for i := range nodes.Items {
				n := &nodes.Items[i]
				// NotReady nodes would inflate the cap exactly when the
				// cluster is degraded.
				ready := false
				for _, c := range n.Status.Conditions {
					if c.Type == "Ready" && string(c.Status) == "True" {
						ready = true
						break
					}
				}
				if !ready {
					continue
				}
				readyCount++
				if cpu, ok := n.Status.Allocatable["cpu"]; ok {
					totalMilli += cpu.MilliValue()
				}
			}
		}
	}
	chosen := buildkit.DefaultBuildCap(totalMilli, daemons, par)
	logger.Info("adaptive build cap",
		"readyNodes", readyCount,
		"allocatableMilliCPU", totalMilli,
		"buildkitDaemons", daemons,
		"buildkitMaxParallelism", par,
		"cap", chosen)
	return chosen
}

func envInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return fallback
	}
	return n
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

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

// parseLogLevel maps KUSO_LOG_LEVEL onto a slog.Level. Unset or
// unrecognized values fall back to Info rather than erroring — a typo
// in an env var must not change what the server logs by surprise.
func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// redactDSN returns the DSN with the password (between `:` and `@` in
// the URI form) replaced by `***`. Used in error logging so a
// boot-time failure shows enough of the DSN to diagnose without
// leaking credentials.
func redactDSN(dsn string) string {
	at := strings.LastIndex(dsn, "@")
	if at <= 0 {
		return dsn
	}
	prefix := dsn[:at]
	colon := strings.LastIndex(prefix, ":")
	if colon <= len("postgres://") {
		return dsn
	}
	return prefix[:colon] + ":***" + dsn[at:]
}

// closeReleaseFailure ends the open "Release failed" of an env whose image
// was deployed after all. No build runs for it, so nothing else would.
func closeReleaseFailure(ctx context.Context, d *notify.Dispatcher, env *kube.KusoEnvironment, logger *slog.Logger) {
	project, short, group := env.Spec.Project, strings.TrimPrefix(env.Spec.Service, env.Spec.Project+"-"), env.Labels[kube.LabelEnv]
	msg := "The release hook succeeded and the new image is deployed."
	err := d.EmitIfOpen(ctx, notify.EventBuildFailed, func(o db.NotificationEvent) bool {
		return o.Project == project && o.Service == short && (o.Extra["env"] == "" || o.Extra["env"] == group)
	}, notify.Event{
		Type: notify.EventBuildSucceeded, Severity: "info", Project: project, Service: short, Env: group,
		Title: "✓ Deployed · " + notify.Scope(project, short, group), Description: msg, Body: msg,
		URL: notify.ServiceLink(project, short, "deployments", group),
	})
	if err != nil {
		logger.Warn("close release failure", "env", env.Name, "err", err)
	}
}

// notifyAdapter satisfies builds.EventEmitter by forwarding to the
// notify.Dispatcher. Lives here because builds/ shouldn't import
// notify/ (would create a layering surprise: domain code → infra).
type notifyAdapter struct{ d *notify.Dispatcher }

func (a notifyAdapter) Emit(e builds.EventEnvelope) {
	fields := make([]notify.EnvelopeField, 0, len(e.Fields))
	for _, f := range e.Fields {
		fields = append(fields, notify.EnvelopeField{Name: f.Name, Value: f.Value, Inline: f.Inline})
	}
	links := make([]notify.EventLink, 0, len(e.Links))
	for _, l := range e.Links {
		links = append(links, notify.EventLink{Label: l.Label, URL: l.URL})
	}
	a.d.EmitEnvelope(notify.EmitEnvelope{
		Type:           e.Type,
		Title:          e.Title,
		Body:           e.Body,
		Project:        e.Project,
		Service:        e.Service,
		URL:            e.URL,
		Severity:       e.Severity,
		Extra:          e.Extra,
		Description:    e.Description,
		LogTail:        e.LogTail,
		DurationMs:     e.DurationMs,
		Fields:         fields,
		Footer:         e.Footer,
		Env:            e.Env,
		Links:          links,
		Classification: e.Classification,
	})
}

// buildArchiveAdapter satisfies builds.LogArchiver by delegating to the
// DB. SaveBuildLog passes through; SaveBuildRecord converts the
// builds-package record shape to db.BuildRecord (the two packages can't
// share the type without a dependency cycle).
type buildArchiveAdapter struct{ d *db.DB }

func (a buildArchiveAdapter) SaveBuildLog(ctx context.Context, buildName, project, service, phase, logs string) error {
	return a.d.SaveBuildLog(ctx, buildName, project, service, phase, logs)
}

func (a buildArchiveAdapter) SaveBuildRecord(ctx context.Context, r builds.BuildArchiveRecord) error {
	return a.d.SaveBuildRecord(ctx, db.BuildRecord{
		BuildName:       r.BuildName,
		Project:         r.Project,
		Service:         r.Service,
		Branch:          r.Branch,
		CommitSha:       r.CommitSha,
		CommitMessage:   r.CommitMessage,
		ImageTag:        r.ImageTag,
		Status:          r.Status,
		StartedAt:       r.StartedAt,
		FinishedAt:      r.FinishedAt,
		TriggeredBy:     r.TriggeredBy,
		TriggeredByUser: r.TriggeredByUser,
		ErrorMessage:    r.ErrorMessage,
		PreviewEnv:      r.PreviewEnv,
		PreviewPR:       r.PreviewPR,
		TargetEnv:       r.TargetEnv,
		BuildCheck:      &r.BuildCheck,
	})
}

// imageRecordsAdapter projects db.ArchivedImage rows to the builds
// package shape so the image-retention sweep spans CR-gone builds.
type imageRecordsAdapter struct{ d *db.DB }

func (a imageRecordsAdapter) ListArchivedImages(ctx context.Context, _ string) ([]builds.ArchivedImageRecord, error) {
	// BuildRecord has no namespace column, so the rows can't be filtered
	// here — SweepImagesPastWindow scopes them to the swept namespace's
	// projects instead (see nsProjects there). Returning everything and
	// filtering namespace-side is what keeps a project in namespace A from
	// having its live image untagged by a sweep of namespace B.
	//
	// This previously carried a "one kuso namespace today" comment, which
	// stopped being true when per-project namespaces shipped.
	rows, err := a.d.ListArchivedImages(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]builds.ArchivedImageRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, builds.ArchivedImageRecord{
			BuildName: r.BuildName, Project: r.Project, Service: r.Service,
			ImageTag: r.ImageTag, Status: r.Status, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

func (a imageRecordsAdapter) ClearImageTag(ctx context.Context, project, buildName string) error {
	return a.d.ClearImageTag(ctx, project, buildName)
}

// buildRecordLookupAdapter satisfies builds.BuildRecordLookup for the
// rollback fallback, reconstructing the image repo from the canonical
// "<RegistryHost>/<project>/<service>" convention.
type buildRecordLookupAdapter struct{ d *db.DB }

func (a buildRecordLookupAdapter) GetBuildImage(ctx context.Context, project, buildName string) (builds.ArchivedBuildImage, bool, error) {
	svc, tag, phase, ok, err := a.d.GetBuildImage(ctx, project, buildName)
	if err != nil || !ok {
		return builds.ArchivedBuildImage{}, ok, err
	}
	p, err := a.d.GetBuildProvenance(ctx, project, buildName)
	if err != nil {
		return builds.ArchivedBuildImage{}, false, err
	}
	return builds.ArchivedBuildImage{
		Repo: fmt.Sprintf("%s/%s/%s", builds.RegistryHost, project, svc), Tag: tag, Phase: phase,
		Branch: p.Branch, PreviewEnv: p.PreviewEnv, PreviewPR: p.PreviewPR, TargetEnv: p.TargetEnv,
	}, true, nil
}

// runsNotifyAdapter satisfies runs.EventEmitter by mapping the
// kind/project/service tuple to the right notify.RunStarted/
// RunSucceeded/RunFailed helper and dispatching via the same
// Dispatcher.Emit path the build adapter uses.
type runsNotifyAdapter struct{ d *notify.Dispatcher }

func (a runsNotifyAdapter) Emit(e runs.RunEvent) {
	var ev notify.Event
	switch e.Kind {
	case "started":
		ev = notify.RunStarted(e.Project, e.Service, e.RunName, e.Command, e.UserName)
	case "succeeded":
		ev = notify.RunSucceeded(e.Project, e.Service, e.RunName, e.Command, e.UserName, e.DurationMs)
	case "failed":
		ev = notify.RunFailed(e.Project, e.Service, e.Env, e.RunName, e.Command, e.UserName, e.Message, e.DurationMs)
	case "sandbox-expired":
		ev = notify.SandboxExpired(e.Project, e.Service, e.Env, e.RunName, e.UserName)
	default:
		return
	}
	ev.Env = e.Env
	a.d.Emit(ev)
}

// sandboxSources hands sandboxes the clone source a build would use.
type sandboxSources struct{ b *builds.Service }

func (s sandboxSources) CloneSource(ctx context.Context, project, service string) (runs.CloneSource, error) {
	src, err := s.b.CloneSource(ctx, project, service)
	return runs.CloneSource{URL: src.URL, DefaultBranch: src.DefaultBranch, Token: src.Token, User: src.User}, err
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

// buildsSettingsAdapter satisfies builds.SettingsProvider against the
// db.DB. Same layering rationale as notifyAdapter — the builds/
// package shouldn't import db/.
type buildsSettingsAdapter struct{ db *db.DB }

func (a buildsSettingsAdapter) GetBuildSettings(ctx context.Context) (builds.BuildSettingsView, error) {
	v, err := a.db.GetBuildSettings(ctx)
	if err != nil {
		return builds.BuildSettingsView{}, err
	}
	return builds.BuildSettingsView{
		MaxConcurrent:      v.MaxConcurrent,
		MaxConcurrentSet:   v.MaxConcurrentSet,
		MemoryLimit:        v.MemoryLimit,
		MemoryRequest:      v.MemoryRequest,
		CPULimit:           v.CPULimit,
		CPURequest:         v.CPURequest,
		RegistryAuthSecret: v.RegistryAuthSecret,
		RegistryHost:       v.RegistryHost,
	}, nil
}

// ghInstallResolverFunc adapts a plain func to the
// builds.InstallationResolver interface — saves declaring a struct
// type just to wire one closure. Kept package-private; the only
// caller is the wiring above.
type ghInstallResolverFunc func(ctx context.Context, owner, repo string) (int64, error)

func (f ghInstallResolverFunc) ResolveInstallationForRepo(ctx context.Context, owner, repo string) (int64, error) {
	return f(ctx, owner, repo)
}

// runActivator runs the scale-to-zero activator proxy (the --activator
// mode). It builds only a kube client + an HTTP server — no DB, no
// router, no leader election. Several activator replicas can run; they
// converge because all shared state (desired replicas) lives on the
// Deployment object.
func runActivator(addr string, logger *slog.Logger) {
	kc, err := kube.NewClient()
	if err != nil {
		logger.Error("activator: kube client", "err", err)
		os.Exit(2)
	}
	act := activator.New(kc, logger.With("component", "activator"))
	srv := &http.Server{
		Addr:              addr,
		Handler:           act.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: it would cut WebSocket/SSE streams. Idle
		// keep-alive connections from traefik are what this bounds.
		IdleTimeout: 120 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	act.WatchEnvs(ctx)
	go act.KeepActive(ctx)
	if peerAddr := envOr("KUSO_ACTIVATOR_PEER_ADDR", ":3001"); peerAddr != "off" {
		go func() {
			if err := act.ServeStalePeers(ctx, peerAddr, envOr("KUSO_NAMESPACE", "kuso")); err != nil {
				logger.Warn("activator: stale peer listener stopped; serve-stale copies stay per replica", "err", err)
			}
		}()
	}
	logger.Info("kuso activator listening", "addr", addr)
	if err := act.Serve(ctx, srv, activator.ResolveDrainConfig(), logger); err != nil && err != http.ErrServerClosed {
		logger.Error("activator: serve", "err", err)
		os.Exit(1)
	}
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

// errorScanSkipNotifier turns an error-scanner skip-ahead into a
// notification, at most once an hour: skipped lines are never scanned,
// so the Errors tab and error alerts under-report until log volume
// drops.
func errorScanSkipNotifier(d *notify.Dispatcher) func(context.Context, int64) {
	var (
		mu   sync.Mutex
		last time.Time
		acc  int64
	)
	return func(_ context.Context, skipped int64) {
		mu.Lock()
		acc += skipped
		if !last.IsZero() && time.Since(last) < time.Hour {
			mu.Unlock()
			return
		}
		total := acc
		acc, last = 0, time.Now()
		mu.Unlock()
		msg := fmt.Sprintf("Log volume outran the error scanner, so %d log lines were skipped without being checked for errors. "+
			"The Errors tab and error alerts under-report while this lasts. Watch kuso_errorscan_lag_rows.", total)
		d.Emit(notify.Event{
			Type:        notify.EventAlertFired,
			Title:       "⚠ Error scanner fell behind",
			Description: msg,
			Body:        msg,
			Severity:    "warn",
			Fields:      []notify.EventField{{Name: "Skipped lines", Value: strconv.FormatInt(total, 10) + " lines skipped", Inline: true}},
		})
	}
}

// productionReleaseRunner is the release runner of the paths that deploy
// to production: it holds services that ask for a rehearsal until one
// passed.
func productionReleaseRunner(kc *kube.Client, rehearsals *rehearsal.Service) *releaserun.Runner {
	r := releaserun.New(kc)
	if rehearsals != nil {
		r.Rehearsals = rehearsals
	}
	return r
}
