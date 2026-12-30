// Package handlers holds the HTTP request handlers for the kuso server.
// One file per resource group (auth, projects, secrets, ...). Handlers
// are constructed with explicit dependencies — no DI framework — which
// makes them trivially mockable.
package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/config"
	"kuso/server/internal/db"
)

// signSessionToken mints a login JWT honoring the admin-configurable
// session lifetime (Setting table, session.* keys). It returns the
// signed token and the cookie MaxAge (seconds) that should accompany
// it, so the HttpOnly cookie expires in lockstep with the JWT instead
// of a hardcoded constant. Shared by the password-login and OAuth-login
// paths so both respect the same knob.
//
// Best-effort on the DB read: a transient settings-read error falls back
// to the 30-day default rather than failing the login.
func signSessionToken(ctx context.Context, database *db.DB, issuer *auth.Issuer, claims auth.Claims) (token string, cookieMaxAge int, err error) {
	sess := db.DefaultSessionSettings()
	if database != nil {
		if s, serr := database.GetSessionSettings(ctx); serr == nil {
			sess = s
		}
	}
	if sess.NeverExpire {
		// Zero time → exp claim omitted; token never expires server-side.
		tok, e := issuer.SignWithExpiry(claims, time.Time{})
		// 10y cookie so the browser keeps it across restarts.
		return tok, 10 * 365 * 24 * 60 * 60, e
	}
	ttl := time.Duration(sess.TTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = time.Duration(db.DefaultSessionTTLSeconds) * time.Second
	}
	tok, e := issuer.SignWithExpiry(claims, time.Now().Add(ttl))
	return tok, int(ttl / time.Second), e
}

// AuthHandler implements POST /api/auth/login (and friends). It depends
// on the DB for password verify + permissions lookup and on the Issuer
// for JWT signing.
//
// Config is optional — when wired, /api/auth/session surfaces the
// feature-flag bundle the SPA's nav reads on first paint. Audit is
// optional too — when wired, login attempts emit audit rows.
type AuthHandler struct {
	DB     *db.DB
	Issuer *auth.Issuer
	Config *config.Service
	Audit  *audit.Service
	Logger *slog.Logger
}

// loginRequest matches the TS controller's body shape: {username, password}.
// We do not use validator tags here — the only constraint is "non-empty",
// and the auth path will return 401 for empties anyway.
type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	// Code is a two-factor or recovery code, for accounts that have one.
	Code string `json:"code"`
}

// loginResponse is snake_case because the CLI and web client parse
// "access_token".
type loginResponse struct {
	AccessToken string `json:"access_token"`
}

// Login verifies the password, looks up role + groups + permissions, and
// issues a JWT. Always returns 401 on any failure to avoid leaking which
// step failed (user not found vs. wrong password vs. inactive).
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if req.Username == "" || req.Password == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if !requireLocalLogin(ctx, w, h.DB, h.Config) {
		return
	}

	// The login field is a single identifier: accept the account's
	// username OR its email. Users reach for their email by default, and
	// the invite-redeem flow sets username and email independently, so a
	// username-only lookup locks out anyone who signs in with their
	// email. Try username first, then fall back to email when the
	// identifier looks like one (contains "@").
	user, err := h.DB.FindUserByUsername(ctx, req.Username)
	if err != nil && strings.Contains(req.Username, "@") {
		user, err = h.DB.FindUserByEmail(ctx, req.Username)
	}
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		// Not "wrong password": the lookup itself failed, which during a
		// database outage dbUnavailableMW reports as such.
		writeErr(w, http.StatusInternalServerError, "couldn't look up the account")
		return
	}
	if !allowAccountLogin(ctx, w, r, req.Username, user) {
		return
	}
	if err != nil {
		// Constant-time miss branch so user-enumeration timing is
		// uninformative. The dummy is bcrypt of "" at cost 10.
		_ = auth.VerifyPassword("$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy", req.Password)
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	switch wrong := auth.VerifyPassword(user.Password, req.Password) != nil; {
	case wrong || !user.IsActive:
		msg := "wrong password"
		if !wrong {
			msg = "correct password, disabled account"
		}
		// In the background: the extra time would tell that the account exists.
		go h.auditFailedLogin(context.WithoutCancel(ctx), user.ID, msg+", from "+clientIP(r))
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ok, mfa := h.loginSecondFactor(ctx, w, user, req.Code)
	if !ok {
		return
	}

	roleName, groups, perms := h.sessionAccess(ctx, user.ID)

	// Session lifetime is admin-configurable (Setting table, session.*
	// keys) so an install that finds the default 30-day expiry too
	// short/long can change it live — or disable expiry entirely. The
	// shared helper reads the setting (taking effect on next login, no
	// restart) and returns the matching cookie MaxAge.
	tok, cookieMaxAge, err := signSessionToken(ctx, h.DB, h.Issuer, auth.Claims{
		UserID:      user.ID,
		Username:    user.Username,
		Role:        roleName,
		UserGroups:  groups,
		Permissions: perms,
		Strategy:    "local",
		MFA:         mfa,
	})
	if err != nil {
		h.Logger.Error("auth: sign jwt", "err", err, "user", user.ID)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}

	// Best-effort login bookkeeping. Failure here MUST NOT block the
	// response — the user is authenticated regardless.
	_ = h.DB.UpdateUserLogin(ctx, user.ID, clientIP(r), time.Now())
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User: user.ID, Severity: "info", Action: "login",
			Resource: "user", Message: "user logged in",
		})
	}

	// HttpOnly, SameSite=Lax session cookie, __Host- prefixed over HTTPS
	// (auth.SetSessionCookie). MaxAge tracks the JWT lifetime (the
	// admin-configurable session setting): a fixed MaxAge expired the
	// cookie out from under a longer-lived JWT.
	auth.SetSessionCookie(w, r, tok, cookieMaxAge)
	w.Header().Set("Content-Type", "application/json")
	// Body still carries the access_token for the CLI / API token
	// flow (kuso login --api ...). The SPA reads the cookie via
	// document.cookie — no JS-reachable token.
	if err := json.NewEncoder(w).Encode(loginResponse{AccessToken: tok}); err != nil {
		h.Logger.Error("auth: write response", "err", err)
	}
}

// sessionAccess is what a login session carries about the user, read fresh.
func (h *AuthHandler) sessionAccess(ctx context.Context, userID string) (role string, groups, perms []string) {
	role, _ = h.DB.UserRoleName(ctx, userID)
	if role == "" {
		role = "none"
	}
	groups, _ = h.DB.UserGroupNames(ctx, userID)
	if groups == nil {
		groups = []string{}
	}
	perms, _ = h.DB.UserPermissions(ctx, userID)
	if perms == nil {
		perms = []string{}
	}
	// Union the role-derived perms with the instance + project role
	// table from the user's group memberships. Both pivots are
	// active: role-perms covers the admin/superuser shape; UserGroup
	// tenancy covers per-project membership.
	if tenancy, terr := h.DB.ListUserTenancy(ctx, userID); terr == nil {
		for _, p := range auth.Compute(tenancy) {
			if !contains(perms, p) {
				perms = append(perms, p)
			}
		}
	}
	return role, groups, perms
}

func (h *AuthHandler) auditLogin(ctx context.Context, userID, action, msg string) {
	if h.Audit == nil {
		return
	}
	h.Audit.Log(ctx, audit.Entry{User: userID, Severity: "warn", Action: action, Resource: "user", Message: msg})
}

// auditFailedLogin records one row per account and window, so that guessing
// can't fill the log.
func (h *AuthHandler) auditFailedLogin(ctx context.Context, userID, msg string) {
	if h.Audit == nil {
		return
	}
	if first, _ := allowIn(ctx, "login-failed-audit:"+userID, 1, loginPerAccountWindow); first {
		h.auditLogin(ctx, userID, "login.failed", msg)
	}
}

// Session implements GET /api/auth/session — returns the verified user's
// claims if the bearer token is valid, or 401 otherwise. The TS endpoint
// returns more fields (kuso version, feature flags), but those land in
// later phases when the config service is ported.
func (h *AuthHandler) Session(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	resp := map[string]any{
		"isAuthenticated": true,
		"userId":          claims.UserID,
		"username":        claims.Username,
		"role":            claims.Role,
		"userGroups":      claims.UserGroups,
		"permissions":     claims.Permissions,
	}
	if claims.Scope != nil {
		resp["scope"] = claims.Scope
	}
	if h.DB != nil && h.DB.DB != nil {
		if open, err := h.DB.EditorsMayEditProduction(r.Context()); err == nil {
			resp["editorsMayEditProduction"] = open
		}
	}
	if h.Config != nil {
		feats := h.Config.Features()
		resp["adminDisabled"] = feats.AdminDisabled
		resp["consoleEnabled"] = feats.ConsoleEnabled
		resp["shellEnabled"] = !feats.ShellDisabled
		resp["metricsEnabled"] = feats.Metrics
		resp["sleepEnabled"] = feats.Sleep
		resp["auditEnabled"] = feats.AuditEnabled
		resp["buildPipeline"] = feats.BuildPipeline
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// Logout clears the session cookie AND, if the request carries
// a verified bearer, persists a RevokedToken row keyed on the JWT's
// jti. The auth middleware's per-request check rejects revoked tokens
// on the next call.
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	// Logout is mounted public (no middleware) so users with an
	// already-expired token can still clear their cookie. We do a
	// best-effort Verify here ourselves to extract the jti for
	// revocation; verification failure just means we skip the
	// revocation row — the cookie clear below still happens.
	revokeFailed := false
	if h.DB != nil && h.Issuer != nil {
		var bearer string
		if hdr := r.Header.Get("Authorization"); strings.HasPrefix(hdr, "Bearer ") {
			bearer = strings.TrimSpace(hdr[len("Bearer "):])
		}
		if bearer == "" {
			bearer, _ = auth.SessionCookieToken(r)
		}
		if bearer != "" {
			if claims, err := h.Issuer.Verify(bearer); err == nil && claims != nil && claims.ID != "" {
				// No exp claim = a never-expiring token; the zero time makes
				// RevokeToken keep the row so the daily prune can't resurrect it.
				var exp time.Time
				if claims.ExpiresAt != nil {
					exp = claims.ExpiresAt.Time
				}
				revokeCtx, revokeCancel := context.WithTimeout(r.Context(), 2*time.Second)
				if err := h.DB.RevokeToken(revokeCtx, claims.ID, claims.UserID, "logout", exp); err != nil {
					revokeFailed = true
					if h.Logger != nil {
						h.Logger.Warn("auth: revoke on logout", "err", err, "jti", claims.ID)
					}
				}
				revokeCancel()
			}
		}
	}
	auth.ClearSessionCookies(w, r)
	if revokeFailed {
		writeErr(w, http.StatusServiceUnavailable, "the token could not be revoked and still works; log out again")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Methods returns {local, github, oauth2} matching /api/auth/methods.
func (h *AuthHandler) Methods(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	// On a read error show the form; Login refuses for itself.
	local, err := localLoginAllowed(ctx, h.DB, h.Config)
	out := map[string]bool{"local": local || err != nil, "github": false, "oauth2": false}
	if h.Config != nil {
		feats := h.Config.Features()
		out["github"] = feats.GithubAuth
		out["oauth2"] = feats.OAuth2Auth
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// clientIP returns the rate-limit / audit IP for r. Honours
// X-Forwarded-For only when the connection peer is a configured
// trusted proxy (KUSO_TRUSTED_PROXIES, comma-separated CIDRs); falls
// back to the raw RemoteAddr otherwise so XFF can't be spoofed.
//
// The XFF list is walked right-to-left, skipping trusted proxies: the
// rightmost untrusted entry is the address a trusted proxy actually
// observed. The leftmost entries are client-supplied — proxies append
// rather than replace — so taking the leftmost would let any client
// pick its own limiter bucket with a forged header.
//
// Returns RemoteAddr verbatim when SplitHostPort fails (Unix socket
// dev — `@/tmp/kuso.sock` shape) so the limiter doesn't bucket every
// dev request together under an empty key.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		// Non-host:port form (e.g. unix socket). Don't try to be
		// clever — return the raw value; XFF stays disabled because
		// peerIsTrustedProxy needs a parseable IP anyway.
		return r.RemoteAddr
	}
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" || !peerIsTrustedProxy(host) {
		return host
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		p := strings.TrimSpace(parts[i])
		if p == "" || peerIsTrustedProxy(p) {
			continue
		}
		if net.ParseIP(p) == nil {
			// Garbage where a proxy-observed address should be means a
			// misconfigured chain; the connection peer is the only
			// value we can still vouch for.
			return host
		}
		return p
	}
	// Every hop was one of our own proxies — bucket by the peer.
	return host
}

// peerIsTrustedProxy reports whether host (the connection peer) sits
// inside one of the CIDRs listed in KUSO_TRUSTED_PROXIES. When the env
// is unset it falls back to the Traefik ingress pod IPs (see
// StartIngressTrustedProxies); with neither, no proxy is trusted and
// XFF is ignored. Read on every call; list is short.
func peerIsTrustedProxy(host string) bool {
	if host == "" {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	raw := strings.TrimSpace(os.Getenv("KUSO_TRUSTED_PROXIES"))
	if raw == "" {
		if def := defaultTrustedProxies.Load(); def != nil {
			for _, n := range *def {
				if n.Contains(ip) {
					return true
				}
			}
		}
		return false
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "/") {
			// Bare IP — exact match.
			if ip.Equal(net.ParseIP(entry)) {
				return true
			}
			continue
		}
		_, cidr, err := net.ParseCIDR(entry)
		if err != nil {
			continue
		}
		if cidr.Contains(ip) {
			return true
		}
	}
	return false
}

// contains is the tiny linear "does this slice carry s" helper.
// Local because the sort+binary-search overhead isn't worth it for
// the perm slices (always < 20 entries).
func contains(haystack []string, s string) bool {
	for _, h := range haystack {
		if h == s {
			return true
		}
	}
	return false
}

// isHTTPS returns true when the request was served over TLS, either
// directly (r.TLS != nil) or behind a TLS-terminating reverse proxy
// that set X-Forwarded-Proto. Match case-insensitively because
// Traefik / nginx / ALB don't agree on capitalisation, and a Set-
// Cookie missing the Secure flag because of "HTTPS" vs "https" is
// silent-credential-leak territory. Used for every Set-Cookie call
// site in this package.
func isHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// MaxSessionLifetime is how long after logging in a session may still be
// renewed. The last renewal lasts one session TTL beyond it.
const MaxSessionLifetime = 30 * 24 * time.Hour

// SessionMaxAgeCode is the error code of a renewal refused for age.
const SessionMaxAgeCode = "session_max_age"

// renewSessionResponse is POST /api/auth/session/renew. AccessToken is
// only sent to a bearer caller; a browser gets the new session as its
// HttpOnly cookie.
type renewSessionResponse struct {
	AccessToken string `json:"access_token,omitempty"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
}

// RenewSession swaps a login session past half its lifetime for a fresh
// one, so a person who keeps using kuso is not sent back to the login
// page. The new one lasts what the session setting allows from now, and
// carries the same user, role and second-factor state. Before half-life
// it answers 204 and changes nothing, so the web app can ask freely. A
// session nobody uses still expires on time.
func (h *AuthHandler) RenewSession(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if claims.Strategy == "token" || claims.Scope != nil || claims.ID == "" {
		writeErr(w, http.StatusForbidden, "forbidden: only a login session renews here; an API token uses /api/tokens/self/renew")
		return
	}
	if claims.ExpiresAt == nil || claims.IssuedAt == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	iat, exp := claims.IssuedAt.Time, claims.ExpiresAt.Time
	if time.Now().Before(iat.Add(exp.Sub(iat) / 2)) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	loggedIn := iat
	if claims.AuthTime != nil {
		loggedIn = claims.AuthTime.Time
	}
	if time.Since(loggedIn) > MaxSessionLifetime {
		writeErrCode(w, http.StatusForbidden, fmt.Sprintf("this session was opened more than %d days ago and is not renewed; it works until %s, then log in again",
			int(MaxSessionLifetime/(24*time.Hour)), exp.UTC().Format(time.RFC3339)), SessionMaxAgeCode)
		return
	}
	if h.DB == nil {
		writeErr(w, http.StatusServiceUnavailable, "session renewal is unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	// The middleware checked these through a short cache; a renewal is
	// worth the fresh read.
	user, err := h.DB.FindUserByID(ctx, claims.UserID)
	if err != nil || !user.IsActive {
		writeErr(w, http.StatusUnauthorized, "unauthorized: session is no longer accepted; log in again")
		return
	}
	wm, err := h.DB.UserTokenWatermark(ctx, claims.UserID)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "session renewal is unavailable")
		return
	} else if auth.IssuedBefore(iat, wm) {
		writeErr(w, http.StatusUnauthorized, "unauthorized: session is no longer accepted; log in again")
		return
	}
	if claims.Strategy == "local" && !claims.MFA {
		t, err := h.DB.GetUserTOTP(ctx, claims.UserID)
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusServiceUnavailable, "session renewal is unavailable")
			return
		}
		if err == nil && t.Confirmed {
			writeErrCode(w, http.StatusForbidden, "this session was opened without two-factor; log in again with your code", "totp_required")
			return
		}
	}

	role, groups, perms := h.sessionAccess(ctx, user.ID)
	next := auth.Claims{
		UserID:      user.ID,
		Username:    user.Username,
		Role:        role,
		UserGroups:  groups,
		Permissions: perms,
		Strategy:    claims.Strategy,
		MFA:         claims.MFA,
		AuthTime:    jwt.NewNumericDate(loggedIn),
	}
	if next.ID, err = newID(); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	tok, cookieMaxAge, err := signSessionToken(ctx, h.DB, h.Issuer, next)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if err := h.DB.RenewSession(ctx, claims.ID, next.ID, claims.UserID, exp); err != nil {
		switch {
		case errors.Is(err, db.ErrTokenRenewed):
			writeErr(w, http.StatusConflict, "this session was already renewed; use the new one")
		case errors.Is(err, db.ErrNotFound):
			writeErr(w, http.StatusUnauthorized, "unauthorized: session is no longer accepted; log in again")
		default:
			writeErr(w, http.StatusServiceUnavailable, "session renewal is unavailable")
		}
		return
	}
	// A "log out everywhere" that landed after the read above would miss
	// the new session: its iat is newer than the watermark it set.
	if wm2, err := h.DB.UserTokenWatermark(ctx, claims.UserID); err != nil || !wm2.Equal(wm) {
		_ = h.DB.RevokeToken(ctx, next.ID, claims.UserID, "logout-everywhere during renew", time.Time{})
		writeErr(w, http.StatusUnauthorized, "unauthorized: session is no longer accepted; log in again")
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User: claims.UserID, Severity: "info", Action: "session.renew",
			Resource: "user", Message: "login session renewed while in use",
		})
	}
	var out renewSessionResponse
	if verified, err := h.Issuer.Verify(tok); err == nil && verified.ExpiresAt != nil {
		out.ExpiresAt = verified.ExpiresAt.Time.UTC().Format(time.RFC3339)
	}
	if r.Header.Get("Authorization") == "" {
		auth.SetSessionCookie(w, r, tok, cookieMaxAge)
	} else {
		out.AccessToken = tok
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
