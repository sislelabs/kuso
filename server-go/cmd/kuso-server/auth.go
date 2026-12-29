package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/serverstate"
)

// newIssuer builds the JWT issuer from the environment and returns the
// secrets for checkJWTSecret, which needs the database.
func (cp *controlPlane) newIssuer() (jwtSecret string, previousJWTSecrets []string) {
	logger := cp.logger
	jwtSecret = os.Getenv("JWT_SECRET")

	issuer, err := auth.NewIssuer(jwtSecret, parseTTL(os.Getenv("JWT_EXPIRESIN")))
	if err != nil {
		logger.Error("auth: bad config", "err", err)
		os.Exit(2)
	}
	previousJWTSecrets = auth.ParseSecretList(os.Getenv("KUSO_JWT_PREVIOUS_SECRETS"))
	issuer.SetPreviousSecrets(previousJWTSecrets)
	if len(previousJWTSecrets) > 0 {
		logger.Info("auth: accepting tokens from previous JWT secrets", "count", len(previousJWTSecrets))
	}
	cp.issuer = issuer
	return jwtSecret, previousJWTSecrets
}

// wireIssuer points token checks at the database.
func (cp *controlPlane) wireIssuer() {
	logger := cp.logger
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
	cp.issuer.SetRevocationChecker(makeRevocationChecker(failFastRevocationStore{cp.database, serverstate.DBUnavailable}))
	// WebSocket tickets are single-use across replicas, not per process.
	cp.issuer.SetTicketConsumer(cp.database.ConsumeWSTicket)

	// Per-request permission resolution: the JWT is identity only —
	// the effective permission set is recomputed on every request as
	// UserPermissions (custom-role perms) ∪ Compute(tenancy), both
	// behind the 60s tenancy cache. This is what makes a role grant
	// (or revoke) take effect on tokens the user ALREADY holds; the
	// pre-resolver behaviour froze authority at mint time, so a
	// granted role sat inert until the user minted a fresh token —
	// and a revoked one kept working until expiry.
	cp.issuer.SetPermissionResolver(func(ctx context.Context, c *auth.Claims) ([]string, bool) {
		perms, err := auth.EffectivePermissions(ctx, cp.database, c.UserID)
		if err != nil {
			return nil, false
		}
		return perms, true
	})

	cp.issuer.SetTenancyResolver(cp.database.ListUserTenancyCached)
	cp.issuer.SetProductionPolicy(func(ctx context.Context) (bool, error) {
		if serverstate.DBUnavailable() {
			return false, db.ErrUnavailable
		}
		return cp.database.EditorsMayEditProduction(ctx)
	})

	// "Last seen": sessions and CLI tokens outlive the login handlers,
	// so bump User.lastLogin from authenticated traffic too — at most
	// once per user per 5 min, async, never on the request's critical path.
	cp.issuer.SetSeenRecorder(auth.NewThrottledSeenRecorder(5*time.Minute, 10000,
		cp.database.TouchUserLastSeen,
		func(userID string, err error) {
			logger.Debug("auth: touch last seen", "user", userID, "err", err)
		},
	))
}

// checkJWTSecret returns what is wrong with the JWT secret, "" if nothing.
func (cp *controlPlane) checkJWTSecret(ctx context.Context, jwtSecret string, previousJWTSecrets []string) string {
	logger := cp.logger
	// A forgeable JWT secret refuses a fresh install but only warns on an
	// existing one: crash-looping an upgraded instance would take its
	// dashboard down, and rotating the secret logs everyone out, so that
	// stays the operator's call.
	userCount, err := cp.database.CountUsers(ctx)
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
	return jwtProblem
}

// seedAdmin prepares the admin user and group.
func (cp *controlPlane) seedAdmin(ctx context.Context) {
	logger := cp.logger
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
		if err := cp.database.BootstrapAdmin(ctx, username, email, hash); err != nil {
			logger.Error("admin: bootstrap", "err", err)
			os.Exit(2)
		}
		if v := os.Getenv("KUSO_ADMIN_PASSWORD_FORCE_RESET"); v == "true" || v == "1" {
			if err := cp.database.ResetAdminPassword(ctx, username, hash); err != nil {
				logger.Warn("admin: force reset password", "username", username, "err", err)
			} else {
				logger.Warn("admin: KUSO_ADMIN_PASSWORD_FORCE_RESET applied — REMOVE THE FLAG: it signs the admin out at every restart")
			}
		}
		// v0.5 tenancy: ensure an admin group exists and the seed
		// password admin is in it. Without this an upgrade from a
		// pre-tenancy install leaves no path to administer through
		// the new permissions surface.
		if err := cp.database.EnsureAdminGroup(ctx, username); err != nil {
			logger.Warn("admin: ensure admin group", "err", err)
		}
		logger.Info("admin user ready", "username", username)
	} else {
		// No password admin configured — still ensure the admin
		// group exists so the first OAuth login can populate it.
		if err := cp.database.EnsureAdminGroup(ctx, ""); err != nil {
			logger.Warn("admin: ensure admin group (no seed)", "err", err)
		}
	}
}

// seedSessionSettings migrates JWT_EXPIRESIN into the database.
func (cp *controlPlane) seedSessionSettings(ctx context.Context) {
	logger := cp.logger
	// Session lifetime is now a live, admin-editable Setting (session.*
	// keys) instead of the boot-only JWT_EXPIRESIN env var. To preserve
	// intent for installs that pinned JWT_EXPIRESIN, seed the DB setting
	// from it ONCE — only when the operator set the env var AND no
	// session setting exists yet. After that the UI is the source of
	// truth; the env var is ignored. Fresh installs with no env var get
	// the 30-day default (db.DefaultSessionSettings) with no row written.
	if raw := strings.TrimSpace(os.Getenv("JWT_EXPIRESIN")); raw != "" {
		if existing, gerr := cp.database.GetSetting(ctx, "session.ttlSeconds"); gerr == nil && existing == "" {
			if d := parseTTL(raw); d > 0 {
				secs := int(d / time.Second)
				if err := cp.database.SetSessionSettings(ctx,
					db.SessionSettings{TTLSeconds: secs, NeverExpire: false},
					"migration:JWT_EXPIRESIN"); err != nil {
					logger.Warn("session: seed from JWT_EXPIRESIN failed", "err", err)
				} else {
					logger.Info("session: seeded lifetime from JWT_EXPIRESIN", "seconds", secs)
				}
			}
		}
	}
}

// applyUserOverrides runs the per-boot account fixes.
func (cp *controlPlane) applyUserOverrides(ctx context.Context) {
	logger := cp.logger
	// One-shot escape hatch: KUSO_PROMOTE_USER=<username> attaches
	// the named user to the admin group on every boot until it's
	// unset. Useful when an OAuth user got stuck in pending after
	// upgrading from v0.4.x — operator sets the env var, restarts
	// the server once, removes the env. Idempotent — re-attaching
	// when already a member is a no-op.
	if u := os.Getenv("KUSO_PROMOTE_USER"); u != "" {
		if err := cp.database.PromoteUsernameToAdmin(ctx, u); err != nil {
			logger.Warn("admin: promote env user", "user", u, "err", err)
		} else {
			logger.Info("admin: promoted env user", "user", u)
		}
	}

	// Break-glass for a lost authenticator: KUSO_RESET_TOTP_USER=<username>
	// removes that account's second factor on every boot until it's unset.
	if u := os.Getenv("KUSO_RESET_TOTP_USER"); u != "" {
		switch user, err := cp.database.FindUserByUsername(ctx, u); {
		case err != nil:
			logger.Warn("two-factor: reset env user", "user", u, "err", err)
		default:
			if err := cp.database.DeleteUserTOTP(ctx, user.ID); err != nil && !errors.Is(err, db.ErrNotFound) {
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
	if n, err := cp.database.HealStalePendingMemberships(ctx); err != nil {
		logger.Warn("users: heal stale pending memberships", "err", err)
	} else if n > 0 {
		logger.Info("users: healed stale pending memberships", "removed", n)
	}
}
