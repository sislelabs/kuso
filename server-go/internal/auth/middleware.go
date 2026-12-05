package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"kuso/server/internal/actor"
	"kuso/server/internal/db"
	"kuso/server/internal/httperr"
	"kuso/server/internal/serverstate"
)

// ctxKey is unexported so callers must go through ClaimsFromContext.
type ctxKey int

const claimsCtxKey ctxKey = 0

// RevocationChecker, when set on an Issuer, is consulted on every
// successful Verify in the middleware. Used to wire the RevokedToken
// DB lookups without making the auth package depend on db.
//
// SECURITY: the canonical implementation fails CLOSED (returns true
// = treat as revoked) on cache miss + DB error. Fail-open would let
// a transient DB outage silently un-revoke every previously revoked
// token, which is the worst-case outcome for a token-revocation
// surface. The previous comment claimed fail-open; the cmd/kuso-
// server/revocation.go implementation has always been fail-closed.
// Don't write a new RevocationChecker that returns false on DB
// errors — you'll undo the security property the caller relies on.
//
// The checker receives both the jti AND the userID/iat so it can
// query both the per-jti RevokedToken table and the per-user
// UserTokenInvalidation watermark in a single hop.
type RevocationChecker func(ctx context.Context, jti, userID string, iat time.Time) bool

// SetRevocationChecker installs the per-request revocation hook. Pass
// nil to disable. Safe to call once at startup; not safe to mutate
// concurrently with in-flight requests.
func (i *Issuer) SetRevocationChecker(fn RevocationChecker) {
	i.revoked = fn
}

// ScopeRefusalHandler may answer a request the token's scope refused, in
// place of the 403; it returns false to leave the refusal as it was. It
// runs no handler of the request.
type ScopeRefusalHandler func(w http.ResponseWriter, r *http.Request, c *Claims, err error) bool

// SetScopeRefusalHandler installs it. Safe to call once at startup.
func (i *Issuer) SetScopeRefusalHandler(fn ScopeRefusalHandler) {
	i.scopeRefused = fn
}

// PermissionResolver recomputes a principal's effective permission set
// from live state (DB) on each request, replacing the set baked into
// the JWT at issue time. Returns (perms, true) on success; (nil,
// false) when resolution failed.
//
// Why: baked claims froze authorization at mint time — granting a user
// a role did nothing until they minted a fresh token, and (worse)
// REVOKING one kept working until token expiry. With the resolver
// wired, the JWT is identity only; authority is always current.
//
// On resolution failure the middleware fails CLOSED to an EMPTY
// permission set (the request stays authenticated — project-scoped
// routes do their own DB-backed resolution — but instance-level gates
// 403). Falling back to the baked claims would resurrect exactly the
// staleness this hook exists to remove, on exactly the DB-outage
// window where a just-revoked admin's old token would matter most.
type PermissionResolver func(ctx context.Context, c *Claims) ([]string, bool)

// SetPermissionResolver installs the per-request permission resolver.
// Pass nil to disable (claims keep their baked permissions — the
// pre-resolver behaviour, used by tests and stripped-down wiring).
// Safe to call once at startup; not safe to mutate concurrently with
// in-flight requests.
func (i *Issuer) SetPermissionResolver(fn PermissionResolver) {
	i.resolvePerms = fn
}

// TenancyResolver reads a user's live project access.
type TenancyResolver func(ctx context.Context, userID string) (db.GroupTenancy, error)

// SetTenancyResolver installs the lookup that tells which projects the
// caller reaches only on some environments. Without one (tests) such a
// caller has no role there. Call once at startup.
func (i *Issuer) SetTenancyResolver(fn TenancyResolver) {
	i.tenancy = fn
}

// Middleware returns an http.Handler middleware that pulls the bearer
// token from Authorization, verifies it, and stuffs the *Claims into the
// request context. Requests without a token, or with an invalid token,
// receive 401 — except for the routes in skip, which pass through.
//
// We intentionally don't read tokens from cookies or query strings; the
// TS server only accepts Authorization: Bearer, and matching keeps the
// surface tight.
func (i *Issuer) Middleware(skip ...string) func(http.Handler) http.Handler {
	skipSet := make(map[string]struct{}, len(skip))
	for _, p := range skip {
		skipSet[p] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := skipSet[r.URL.Path]; ok {
				next.ServeHTTP(w, r)
				return
			}
			tok, legacyCookie, ok := bearerToken(r)
			if !ok {
				httperr.Write(w, http.StatusUnauthorized, "unauthorized: missing bearer token")
				return
			}
			claims, err := i.Verify(tok)
			if err != nil {
				msg := "unauthorized: invalid token; log in again"
				if errors.Is(err, jwt.ErrTokenExpired) {
					msg = "unauthorized: token expired; log in again (kuso login), or for an agent's token run 'kuso setup agent' again"
				}
				httperr.Write(w, http.StatusUnauthorized, msg)
				return
			}
			if legacyCookie {
				if !LegacySessionAllowed(r, claims) {
					httperr.Write(w, http.StatusUnauthorized, "unauthorized: session cookie from an old name; log in again")
					return
				}
				if RequestIsHTTPS(r) {
					SetSessionCookie(w, r, tok, sessionMaxAge(claims))
				}
			}
			// A WebSocket ticket opens one socket; it is not a session.
			if _, isTicket := claims.WSTicketPath(); isTicket {
				httperr.Write(w, http.StatusUnauthorized, "unauthorized: a WebSocket ticket is not an API token")
				return
			}
			// Revocation check after signature/expiry. Two probes
			// (per-jti RevokedToken + per-user invalidation
			// watermark) folded into one hook so the middleware
			// doesn't grow a DB pool reference. The checker fails
			// CLOSED on error / cache miss (returns "revoked" → 401)
			// — a transient DB outage must NOT silently un-revoke a
			// previously revoked token. See the RevocationChecker type
			// doc above and cmd/kuso-server/revocation.go.
			// Writes are detached from their client (finishWrites), so
			// without a deadline here a lookup queued on a dead database
			// waits for it to return and the write lands after the client
			// gave up.
			lctx, cancel := context.WithTimeout(r.Context(), accessLookupBudget)
			defer cancel()
			if i.CheckRevoked(lctx, claims) {
				// Fail-closed while the database is down: refused all the
				// same, but a 401 would log every user out of the UI.
				if lookupCutShort(lctx) {
					httperr.WriteDBUnavailableNoAccessCopy(w)
					return
				}
				// Also the fail-closed answer when the revocation store is
				// unreachable, so don't claim the token was revoked.
				httperr.Write(w, http.StatusUnauthorized, "unauthorized: token is no longer accepted; log in again (kuso login), or for an agent's token run 'kuso setup agent' again")
				return
			}
			// During an outage the empty permission set a failed lookup
			// leaves would tell an admin they lack access.
			if !i.ResolvePermissions(lctx, claims) && lookupCutShort(lctx) {
				httperr.WriteDBUnavailableNoAccessCopy(w)
				return
			}
			if err := CheckTokenScope(r, claims); err != nil {
				if i.scopeRefused != nil && i.scopeRefused(w, r, claims, err) {
					return
				}
				httperr.Write(w, http.StatusForbidden, "forbidden: "+err.Error())
				return
			}
			if i.seen != nil {
				i.seen(claims)
			}
			ctx := context.WithValue(r.Context(), claimsCtxKey, claims)
			ctx = actor.With(ctx, actor.Resolve(claims.Strategy == "token", claims.ID, r.Header.Get(actor.SessionHeader)))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// accessLookupBudget bounds the access lookups of one request: longer than
// connect_timeout, so a first dial to a dead database fails as the outage
// and the cached access copy answers, and well inside a client's timeout.
var accessLookupBudget = 10 * time.Second

// lookupCutShort reports whether an access lookup that failed may have
// failed for want of the database rather than on its answer: the database
// is down, or the request's time ran out (the client left, or its deadline
// passed while the lookup queued for a connection).
func lookupCutShort(ctx context.Context) bool {
	return serverstate.DBUnavailable() || ctx.Err() != nil
}

// CheckRevoked reports whether the given verified claims have been
// revoked, consulting the same per-jti + per-user hook the Middleware
// uses. Returns false (not revoked) when no checker is installed.
//
// Handlers mounted on the PUBLIC router that verify tokens themselves
// (the WebSocket upgraders) MUST call this after Verify — Verify only
// checks signature + expiry, so without this a logged-out / deactivated
// principal's still-unexpired token keeps working on those surfaces.
// Fails CLOSED on DB error/cache miss, exactly like the middleware path.
func (i *Issuer) CheckRevoked(ctx context.Context, c *Claims) bool {
	if i.revoked == nil || c == nil {
		return false
	}
	var iat time.Time
	if c.IssuedAt != nil {
		iat = c.IssuedAt.Time
	}
	// A ticket, and the socket it opened, dies with the token it came from.
	if c.ParentID != "" && i.revoked(ctx, c.ParentID, c.UserID, iat) {
		return true
	}
	return i.revoked(ctx, c.ID, c.UserID, iat)
}

// ResolvePermissions overwrites c.Permissions with the live set from
// the installed PermissionResolver. No-op when no resolver is wired
// (claims keep their baked perms). On resolver failure the set is
// emptied — see the PermissionResolver doc for why we fail closed.
//
// Handlers on the PUBLIC router that verify tokens themselves (the
// WebSocket upgraders) MUST call this after Verify + CheckRevoked,
// for the same reason they must call CheckRevoked: a stale-claims
// bypass on those surfaces would undo the per-request model.
//
// It reports false when a lookup failed.
func (i *Issuer) ResolvePermissions(ctx context.Context, c *Claims) bool {
	if c == nil {
		return true
	}
	c.tenancy, c.tenancyFailed, c.policy = nil, false, i.policy
	if i.tenancy != nil {
		if t, err := i.tenancy(ctx, c.UserID); err == nil {
			c.tenancy = &t
		} else {
			c.tenancyFailed = true
		}
	}
	// Instance permissions are never in a scope, whoever owns the token.
	if c.Scope != nil {
		c.Permissions = []string{}
		return !c.tenancyFailed
	}
	if i.resolvePerms == nil {
		return !c.tenancyFailed
	}
	perms, ok := i.resolvePerms(ctx, c)
	if !ok {
		perms = []string{}
	}
	c.Permissions = perms
	return ok && !c.tenancyFailed
}

// ClaimsFromContext returns the verified Claims previously stored by
// Middleware, or nil + false if the request was unauthenticated.
func ClaimsFromContext(ctx context.Context) (*Claims, bool) {
	c, ok := ctx.Value(claimsCtxKey).(*Claims)
	return c, ok
}

// ActorName is the human-readable identity for history/audit rows: the
// username, falling back to the user id, "" when unauthenticated.
func ActorName(ctx context.Context) string {
	c, ok := ClaimsFromContext(ctx)
	if !ok || c == nil {
		return ""
	}
	if c.Username != "" {
		return c.Username
	}
	return c.UserID
}

// ContextWithClaims stores already-verified claims under the same key
// Middleware uses, so downstream code reading ClaimsFromContext works.
// For handlers on the PUBLIC router that verify the token themselves
// (the WebSocket upgraders) — these MUST have called Verify and
// CheckRevoked first; this helper does no validation of its own.
func ContextWithClaims(ctx context.Context, c *Claims) context.Context {
	return context.WithValue(ctx, claimsCtxKey, c)
}

// WithClaimsForTest stuffs claims into ctx using the same key the
// Middleware would, so tests can short-circuit JWT verification when
// they only want to exercise a handler. Production code MUST go
// through Middleware.
func WithClaimsForTest(ctx context.Context, c *Claims) context.Context {
	return ContextWithClaims(ctx, c)
}

// bearerToken pulls a token out of "Authorization: Bearer <token>"
// or, failing that, the session cookie (SessionCookieToken). Both forms
// must hit the same verify path so the SPA (cookie) and the CLI
// (Bearer header) share state. legacy reports a token read from the old
// cookie name.
func bearerToken(r *http.Request) (tok string, legacy, ok bool) {
	if h := r.Header.Get("Authorization"); h != "" {
		const prefix = "Bearer "
		if strings.HasPrefix(h, prefix) {
			if t := strings.TrimSpace(h[len(prefix):]); t != "" {
				return t, false, true
			}
		}
	}
	if t, legacy := SessionCookieToken(r); t != "" {
		return t, legacy, true
	}
	return "", false, false
}
