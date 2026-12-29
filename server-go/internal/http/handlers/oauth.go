package handlers

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// OAuthHandler hosts /api/auth/github and /api/auth/oauth2 plus their
// callbacks. Both flows converge on the same upsert + JWT-issue logic.
type OAuthHandler struct {
	DB     *db.DB
	Issuer *auth.Issuer
	Github *auth.GithubOAuth
	OAuth2 *auth.GenericOAuth
	Logger *slog.Logger
}

// stateCookie is the short-lived cookie name for OAuth state values.
// The state cookie is __Host- prefixed over HTTPS so a tenant app on a
// subdomain can't plant one and finish the login as its own account. Plain
// HTTP dev hosts can't set a __Host- cookie and keep the bare name.
const (
	stateCookie       = "kuso_oauth_state"
	stateCookieSecure = "__Host-" + stateCookie
)

func stateCookieName(r *http.Request) string {
	if isHTTPS(r) {
		return stateCookieSecure
	}
	return stateCookie
}

// inviteOAuthCookie pins an invite token to the GH OAuth round-trip
// so the callback knows which invite to redeem after upsert. Mirror
// of the const in invites.go — duplicated here so the OAuth handler
// doesn't import handlers/invites.
const inviteOAuthCookie = "kuso_invite_token"

// MountPublic registers the OAuth start + callback routes onto the
// unauthenticated router group. The flow ends with a redirect to "/"
// carrying the JWT in a cookie.
func (h *OAuthHandler) MountPublic(r mountable) {
	if h.Github != nil {
		// Init endpoints share the per-IP login bucket (S10 audit fix).
		// Callbacks are not rate-limited because the upstream provider
		// is the trigger; they're already gated by state validation.
		r.Get("/api/auth/github", RateLimitedOAuthStart(h.GithubStart))
		r.Get("/api/auth/github/callback", h.GithubCallback)
	}
	if h.OAuth2 != nil {
		r.Get("/api/auth/oauth2", RateLimitedOAuthStart(h.OAuth2Start))
		r.Get("/api/auth/oauth2/callback", h.OAuth2Callback)
	}
}

// mountable is the small surface a router needs to register OAuth routes.
type mountable interface {
	Get(string, http.HandlerFunc)
}

// begin sends the browser to the provider. The state is kept in a cookie and
// in the OAuthState table, together with the page to return to (?next=).
func (h *OAuthHandler) begin(w http.ResponseWriter, r *http.Request, authCodeURL func(state string) string) {
	next := safeNextPath(r.URL.Query().Get("next"))
	state, err := auth.NewState()
	if err != nil {
		h.fail(w, r, "state", next, err)
		return
	}
	if err := h.DB.MintOAuthState(r.Context(), state, next); err != nil {
		h.fail(w, r, "mint state", next, err)
		return
	}
	setStateCookie(w, r, state)
	http.Redirect(w, r, authCodeURL(state), http.StatusFound)
}

// finishAuthorize checks the state of a provider callback and returns its
// code and the page to return to. On failure it has already answered.
func (h *OAuthHandler) finishAuthorize(w http.ResponseWriter, r *http.Request) (code, next string, ok bool) {
	q := r.URL.Query()
	if !verifyStateCookie(r) {
		redirectToLogin(w, r, loginErrExpired, "")
		return "", "", false
	}
	clearStateCookie(w, r)
	// Single-use: a replayed callback finds its state already consumed.
	next, err := h.DB.ConsumeOAuthState(r.Context(), q.Get("state"), 10*time.Minute)
	if errors.Is(err, db.ErrStateAlreadyConsumed) {
		redirectToLogin(w, r, loginErrExpired, "")
		return "", "", false
	}
	if err != nil {
		h.fail(w, r, "consume state", "", err)
		return "", "", false
	}
	next = safeNextPath(next)
	if q.Get("error") == "access_denied" {
		redirectToLogin(w, r, loginErrDenied, next)
		return "", "", false
	}
	code = q.Get("code")
	if code == "" {
		h.Logger.Warn("oauth: provider returned no code", "error", q.Get("error"), "description", q.Get("error_description"))
		redirectToLogin(w, r, loginErrFailed, next)
		return "", "", false
	}
	return code, next, true
}

// Reasons /login?error= understands (web/src/features/auth/sso.ts). A
// failed sign-in is a page load, so the answer has to be a page.
const (
	loginErrDenied   = "denied"
	loginErrExpired  = "expired"
	loginErrDisabled = "disabled"
	loginErrConflict = "conflict"
	loginErrNoEmail  = "no_email"
	loginErrNoID     = "no_id"
	loginErrFailed   = "failed"
)

func redirectToLogin(w http.ResponseWriter, r *http.Request, reason, next string) {
	q := url.Values{"error": {reason}}
	if next != "" {
		q.Set("next", next)
	}
	http.Redirect(w, r, "/login?"+q.Encode(), http.StatusFound)
}

// safeNextPath returns raw when it is a page of this UI, else "". The value
// comes from the query string, so anything a browser could read as another
// host is refused (it drops tabs and newlines and takes "\" for "/"), and so
// are API routes, which could act on the fresh session.
func safeNextPath(raw string) string {
	if len(raw) > 2048 || !strings.HasPrefix(raw, "/") {
		return ""
	}
	if strings.ContainsFunc(raw, func(c rune) bool { return c < 0x20 || c == 0x7f || c == '\\' }) {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return ""
	}
	clean := path.Clean(u.Path)
	// Dot segments and doubled slashes ("/.//evil.com") read as a host once
	// the browser has resolved them.
	if (clean != u.Path && clean+"/" != u.Path) || strings.Contains(u.Path, "\\") {
		return ""
	}
	// http.Redirect cleans everything before the "?", fragment included, so
	// "/x#/../api" would leave as "/api".
	sent, _, _ := strings.Cut(raw, "?")
	if c := path.Clean(sent); c != sent && c+"/" != sent {
		return ""
	}
	for _, prefix := range []string{"/api", "/ws", "/login"} {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return ""
		}
	}
	return raw
}

// GithubStart writes a state cookie + persists the state in the
// OAuthState DB table for single-use enforcement. Redirects to GH.
func (h *OAuthHandler) GithubStart(w http.ResponseWriter, r *http.Request) {
	if !h.requireOAuthDB(w) {
		return
	}
	h.begin(w, r, h.Github.AuthCodeURL)
}

// GithubCallback exchanges the code, upserts the local user, and
// redirects to "/" with the JWT in kuso.JWT_TOKEN.
func (h *OAuthHandler) GithubCallback(w http.ResponseWriter, r *http.Request) {
	// Tolerate a GitHub APP-INSTALL redirect landing here by mistake.
	// When an App is configured with its Setup URL pointed at this OAuth
	// callback (instead of /api/github/setup-callback), GitHub sends the
	// post-install hop here with setup_action/installation_id and NO
	// state — which would fail the state check below with a bare
	// "state mismatch". Those params never appear in a real OAuth
	// sign-in (which carries code+state), so detect them and forward to
	// the install handler, query intact. Self-heals a misconfigured
	// Setup URL; the genuine sign-in path is untouched.
	q := r.URL.Query()
	if q.Get("setup_action") != "" || (q.Get("installation_id") != "" && q.Get("state") == "") {
		target := "/api/github/setup-callback"
		if raw := r.URL.RawQuery; raw != "" {
			target += "?" + raw
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	if !h.requireOAuthDB(w) {
		return
	}
	code, next, ok := h.finishAuthorize(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	prof, tok, err := h.Github.Exchange(ctx, code)
	if err != nil {
		h.fail(w, r, "github exchange", next, err)
		return
	}
	// Invite redemption: if the user came from /api/invites/redeem/oauth/start,
	// the kuso_invite_token cookie pins the GH login to a specific
	// invite. The token is handed to loginAndIssue, which redeems it
	// atomically AFTER the user row is resolved — and which suppresses
	// the disaster-recovery admin promotion for invite flows (an
	// invitee gets exactly what the invite configured, never a
	// bootstrap promotion to admin).
	inviteToken := takeInviteCookie(w, r)
	jwt, user, err := h.loginAndIssue(ctx, prof, "oauth2", inviteToken)
	if err != nil {
		h.failLogin(w, r, "github login", next, err)
		return
	}
	h.stampLogin(ctx, r, user)
	if tok != nil {
		// Persist the GithubUserLink so the project flow knows which
		// installations this user can see.
		ghID, _ := strconv.ParseInt(prof.ProviderID, 10, 64)
		access := tok.AccessToken
		_ = h.DB.UpsertGithubUserLink(ctx, db.GithubUserLink{
			UserID: user.ID, GithubLogin: prof.Login, GithubID: ghID,
			AccessToken: nullStringFrom(access),
		})
	}
	redirectWithJWT(w, r, jwt, next)
}

// takeInviteCookie is the invite this sign-in redeems, "" when there is
// none. It clears the cookie: single use.
func takeInviteCookie(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(inviteOAuthCookie)
	if err != nil || c.Value == "" {
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name: inviteOAuthCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isHTTPS(r),
	})
	return c.Value
}

// OAuth2Start kicks off the generic OAuth2 flow.
func (h *OAuthHandler) OAuth2Start(w http.ResponseWriter, r *http.Request) {
	if !h.requireOAuthDB(w) {
		return
	}
	h.begin(w, r, h.OAuth2.AuthCodeURL)
}

// OAuth2Callback handles the generic OAuth2 callback.
func (h *OAuthHandler) OAuth2Callback(w http.ResponseWriter, r *http.Request) {
	if !h.requireOAuthDB(w) {
		return
	}
	code, next, ok := h.finishAuthorize(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	prof, _, err := h.OAuth2.Exchange(ctx, code)
	if err != nil {
		h.failLogin(w, r, "oauth2 exchange", next, err)
		return
	}
	jwt, user, err := h.loginAndIssue(ctx, prof, "oauth2", takeInviteCookie(w, r))
	if err != nil {
		h.failLogin(w, r, "oauth2 login", next, err)
		return
	}
	h.stampLogin(ctx, r, user)
	redirectWithJWT(w, r, jwt, next)
}

// stampLogin records lastLogin + lastIp like the password path does.
// Best-effort: the session is already minted, so a failure only logs.
func (h *OAuthHandler) stampLogin(ctx context.Context, r *http.Request, user *db.User) {
	if user == nil {
		return
	}
	if err := h.DB.UpdateUserLogin(ctx, user.ID, clientIP(r), time.Now()); err != nil {
		h.Logger.Warn("oauth: record login", "err", err, "user", user.ID)
	}
}

// Sentinel errors for the OAuth login flow. Wrapped with context via
// fmt.Errorf("%w: …") at the emit sites; failLogin maps them to the reason
// /login shows.
var (
	// errOAuthAccountConflict: the OAuth identity's username/email
	// collides with an existing account that is NOT linked to this
	// (provider, providerID). Logging in as that account would be an
	// account takeover; the flow rejects instead.
	errOAuthAccountConflict = errors.New("oauth: account conflict")
	// errOAuthAccountDisabled: the resolved account has isActive=false.
	errOAuthAccountDisabled = errors.New("oauth: account disabled")
	// errOAuthNoEmail: a new account needs an email and the provider gave
	// none that can be used.
	errOAuthNoEmail = errors.New("oauth: no email address")
)

// loginAndIssue resolves the OAuth profile to a kuso User by its
// immutable (provider, providerID) identity, applies invite/bootstrap
// membership, and returns a signed JWT carrying the user's permissions.
//
// inviteToken != "" marks an invite flow: the invite is redeemed
// atomically (seat + role + membership + audit row in one tx) and the
// disaster-recovery admin promotion is SUPPRESSED — an invitee gets the
// invite's configured access, never a bootstrap promotion to admin.
func (h *OAuthHandler) loginAndIssue(ctx context.Context, prof *auth.OAuthProfile, strategy, inviteToken string) (string, *db.User, error) {
	if h.DB == nil {
		return "", nil, errors.New("oauth: DB not wired")
	}
	user, err := h.resolveOAuthUser(ctx, prof)
	if err != nil {
		return "", nil, err
	}
	// Disabled accounts must not get a session — same rule the local
	// login path enforces before password verification.
	if !user.IsActive {
		return "", nil, fmt.Errorf("%w: user %s", errOAuthAccountDisabled, user.ID)
	}
	// Sync the OAuth provider's avatar onto the kuso user row so the
	// profile page + nav avatar render the GitHub/Google picture.
	// Runs on every login (not just first-create) so a refreshed
	// avatar URL or a newly-set picture lands in the DB. Empty prof
	// images are skipped — uploaded local avatars (data: URLs) survive
	// because we only overwrite when there's something fresh to write.
	if prof.Image != "" && (!user.Image.Valid || user.Image.String != prof.Image) {
		img := prof.Image
		if err := h.DB.UpdateUser(ctx, user.ID, db.UpdateUserInput{Image: &img}); err != nil {
			h.Logger.Warn("oauth: persist avatar", "err", err, "user", user.ID)
		} else {
			user.Image.String = img
			user.Image.Valid = true
		}
	}
	if inviteToken != "" {
		// Invite flow. Redemption failure is non-fatal (a stale cookie
		// must not lock the user out of a plain login) but the flow
		// STAYS an invite flow: no bootstrap promotion. A user left
		// group-less lands in pending so an admin can find them.
		if _, err := h.DB.RedeemInviteExistingUser(ctx, inviteToken, user.ID); err != nil {
			h.Logger.Warn("oauth: invite redeem failed; continuing without invite", "err", err, "user", user.ID)
			if groups, gerr := h.DB.UserGroupNames(ctx, user.ID); gerr == nil && len(groups) == 0 {
				if perr := h.DB.AddUserToPendingGroup(ctx, user.ID); perr != nil {
					h.Logger.Warn("oauth: pending fallback", "err", perr, "user", user.ID)
				}
			}
		}
	} else {
		// Bootstrap: pick a group for this user. Runs on EVERY
		// non-invite login, not just newly-created accounts — that
		// catches the regression where a first-OAuth-login on a
		// pre-tenancy build created the user without bootstrapping, and
		// every subsequent login skipped the bootstrap because the user
		// already existed.
		//
		// PromoteUserToAdminIfNoAdmin is the core: if the cluster has
		// zero admin-group members AND the promotion gate allows it
		// (no password-seeded admin, or explicit
		// KUSO_OAUTH_BOOTSTRAP_ADMIN opt-in), the current user
		// becomes admin — so an OAuth-only fresh install still works,
		// but the first stranger through an open-signup IdP can't
		// silently claim an instance that already has a seeded admin.
		if err := h.bootstrapOrPending(ctx, user.ID); err != nil {
			h.Logger.Warn("oauth: bootstrap user", "err", err, "user", user.ID)
		}
	}
	roleName, _ := h.DB.UserRoleName(ctx, user.ID)
	if roleName == "" {
		roleName = "none"
	}
	groups, _ := h.DB.UserGroupNames(ctx, user.ID)
	if groups == nil {
		groups = []string{}
	}
	perms, _ := h.DB.UserPermissions(ctx, user.ID)
	if perms == nil {
		perms = []string{}
	}
	// Union tenancy-derived perms (instanceRole + projectMemberships)
	// with the role-perms pivot, same as the password-login flow.
	// Keeps OAuth + password identical post-bootstrap.
	if tenancy, terr := h.DB.ListUserTenancy(ctx, user.ID); terr == nil {
		for _, p := range auth.Compute(tenancy) {
			if !containsStr(perms, p) {
				perms = append(perms, p)
			}
		}
	}
	// Honor the admin-configurable session lifetime (Setting table,
	// session.* keys), same as the password-login path in auth.go, so
	// OAuth sessions don't silently keep the old 10h expiry. Best-
	// effort read; falls back to the 30-day default.
	tok, _, err := signSessionToken(ctx, h.DB, h.Issuer, auth.Claims{
		UserID: user.ID, Username: user.Username, Role: roleName,
		UserGroups: groups, Permissions: perms, Strategy: strategy,
	})
	return tok, user, err
}

// resolveOAuthUser maps an OAuth profile to a kuso User row:
//
//  1. Exact (provider, providerID) match → that user. This is the only
//     path that resolves to an EXISTING linked account; the provider ID
//     is immutable where usernames are not.
//  2. Username/email collision with an unlinked account → auto-link in
//     two narrow migration cases (below), otherwise reject with
//     errOAuthAccountConflict. Silently logging in as the colliding
//     account (the pre-fix behaviour) let anyone who registered the
//     right username at the provider take that account over.
//  3. No collision → fresh signup carrying the provider identity.
func (h *OAuthHandler) resolveOAuthUser(ctx context.Context, prof *auth.OAuthProfile) (*db.User, error) {
	if prof.Provider == "" || prof.ProviderID == "" {
		return nil, fmt.Errorf("oauth: provider %q returned no stable user id for %q", prof.Provider, prof.Username)
	}
	user, err := h.DB.FindUserByProvider(ctx, prof.Provider, prof.ProviderID)
	if err == nil {
		return user, nil
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("find user by provider: %w", err)
	}
	// Identity not linked yet. Check for collisions before creating.
	existing, err := h.DB.FindUserByUsername(ctx, prof.Username)
	if err == nil {
		if h.mayAutoLink(ctx, existing, prof) {
			if err := h.DB.LinkUserProvider(ctx, existing.ID, prof.Provider, prof.ProviderID); err != nil {
				return nil, fmt.Errorf("link provider: %w", err)
			}
			h.Logger.Info("oauth: auto-linked pre-existing account to provider identity",
				"user", existing.ID, "provider", prof.Provider)
			return existing, nil
		}
		return nil, fmt.Errorf("%w: an account named %q already exists and is not linked to this %s identity; sign in with that account's password, or have an admin resolve the collision",
			errOAuthAccountConflict, prof.Username, prof.Provider)
	}
	if !errors.Is(err, db.ErrNotFound) {
		return nil, fmt.Errorf("find user by username: %w", err)
	}
	if prof.Email != "" {
		if _, err := h.DB.FindUserByEmail(ctx, prof.Email); err == nil {
			return nil, fmt.Errorf("%w: an account with email %q already exists and is not linked to this %s identity; sign in with that account's password, or have an admin resolve the collision",
				errOAuthAccountConflict, prof.Email, prof.Provider)
		} else if !errors.Is(err, db.ErrNotFound) {
			return nil, fmt.Errorf("find user by email: %w", err)
		}
	}
	if prof.Email == "" {
		problem := prof.EmailProblem
		if problem == "" {
			problem = prof.Provider + " returned no email address for you"
		}
		return nil, fmt.Errorf("%w: cannot create an account: %s", errOAuthNoEmail, problem)
	}
	if prof.EmailProblem != "" {
		h.Logger.Warn("oauth: new account gets a stand-in email", "provider", prof.Provider, "username", prof.Username, "email", prof.Email, "reason", prof.EmailProblem)
	}
	// Fresh signup. Password hash is a bcrypt of a random secret so
	// password login is impossible — the user is OAuth-only until they
	// set a password through the UI. StubPasswordCost doubles as the
	// "never had a real password" marker mayAutoLink relies on.
	dummy, err := auth.HashPassword(randomHex(32), auth.StubPasswordCost)
	if err != nil {
		return nil, fmt.Errorf("stub password: %w", err)
	}
	id := randomHex(16)
	if err := h.DB.CreateOAuthUser(ctx, db.CreateOAuthUserInput{
		ID: id, Username: prof.Username, Email: prof.Email, PasswordHash: dummy,
		Provider: prof.Provider, ProviderID: prof.ProviderID,
	}); err != nil {
		return nil, fmt.Errorf("create user: %w", err)
	}
	user, err = h.DB.FindUserByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("re-read user: %w", err)
	}
	return user, nil
}

// mayAutoLink decides whether an unlinked account whose username
// collides with the OAuth profile may be adopted by this provider
// identity without an explicit linking flow. Deliberately narrow —
// these are the migration paths for accounts created before the User
// row recorded (provider, providerId):
//
//   - Never when the account already carries a provider identity.
//   - GitHub: only when the account has no human-set password (the
//     OAuth stub marker) AND the GithubUserLink table maps this exact
//     githubId to this account — i.e. this identity has authenticated
//     as (or been linked by) this user before. GitHub usernames are
//     publicly registrable, so a username match alone proves nothing.
//
// There is deliberately NO auto-link path for the generic oauth2
// provider. Legacy builds created ALL oauth users (GitHub included) as
// provider='local'/providerId=NULL with a stub password, so "unlinked +
// stub password" does NOT prove the account originated from oauth2. If
// the instance runs a self-registering oauth2 IdP, an attacker could
// register a colliding username and — under a stub-password-alone rule —
// be handed the victim's account (the exact cross-provider takeover the
// (provider, providerId) resolution was introduced to close). Auto-link
// is only safe with POSITIVE proof the account previously authenticated
// via that same provider; for GitHub that proof is the GithubUserLink
// row. A legacy oauth2 user is recovered by the migration-0007 backfill
// or an explicit authenticated link flow, never by username alone.
//
// Everything else (local accounts with real passwords, accounts linked
// to another provider, any oauth2 collision) must go through explicit
// resolution.
func (h *OAuthHandler) mayAutoLink(ctx context.Context, existing *db.User, prof *auth.OAuthProfile) bool {
	if existing.ProviderID.Valid && existing.ProviderID.String != "" {
		return false
	}
	if !auth.IsStubPasswordHash(existing.Password) {
		return false
	}
	switch prof.Provider {
	case "github":
		ghID, err := strconv.ParseInt(prof.ProviderID, 10, 64)
		if err != nil {
			return false
		}
		uid, err := h.DB.FindUserIDByGithubLink(ctx, ghID)
		return err == nil && uid == existing.ID
	}
	return false
}

// bootstrapOrPending decides where a fresh OAuth user lands. We try
// in this order:
//
//  1. Disaster recovery: if no admin group member exists in the whole
//     cluster AND the promotion gate allows it (see
//     oauthBootstrapPromotionAllowed), promote this user to admin.
//     Covers two cases — (a) first OAuth login on an OAuth-only fresh
//     install (admin group exists empty after EnsureAdminGroup, no
//     seed admin user), and (b) a seed-admin install whose first OAuth
//     user should become admin (opt in via KUSO_OAUTH_BOOTSTRAP_ADMIN=true).
//     Promotion is one-shot: once used, or once any real admin has
//     existed, it never fires again (see PromoteUserToAdminIfNoAdmin).
//     Later recovery goes through KUSO_PROMOTE_USER.
//  2. Otherwise drop them in the pending group so an admin can grant
//     access without them stumbling around the UI.
//
// Idempotent: re-running just re-attaches to whichever group they
// already belong to (INSERT OR IGNORE on the pivot).
func (h *OAuthHandler) bootstrapOrPending(ctx context.Context, userID string) error {
	if allowed, reason := h.oauthBootstrapPromotionAllowed(ctx); !allowed {
		// Only log when the user actually has nowhere to land —
		// bootstrapOrPending runs on EVERY non-invite login, so an
		// unconditional warn would spam the log for established users.
		if groups, gerr := h.DB.UserGroupNames(ctx, userID); gerr == nil && len(groups) > 0 {
			return nil
		}
		h.Logger.Warn("oauth: admin auto-promotion gated — new user goes to pending",
			"user", userID, "reason", reason,
			"hint", "set KUSO_OAUTH_BOOTSTRAP_ADMIN=true to allow the first OAuth sign-in to claim instance admin")
		return h.attachPendingIfGroupless(ctx, userID)
	}
	promoted, err := h.DB.PromoteUserToAdminIfNoAdmin(ctx, userID)
	if err != nil {
		return err
	}
	if promoted {
		// Loud by design: this grants full instance admin to whoever
		// signed in — the operator must be able to spot it in logs.
		h.Logger.Warn("oauth: PROMOTED USER TO INSTANCE ADMIN — no other admin existed (first-install/disaster-recovery bootstrap)",
			"user", userID)
		return nil
	}
	return h.attachPendingIfGroupless(ctx, userID)
}

// attachPendingIfGroupless drops a group-less user into the pending
// group so an admin can grant access without them stumbling around
// the UI. Users already in any group — existing admins, project
// members, already-pending — are left alone.
func (h *OAuthHandler) attachPendingIfGroupless(ctx context.Context, userID string) error {
	groups, gerr := h.DB.UserGroupNames(ctx, userID)
	if gerr == nil && len(groups) > 0 {
		return nil
	}
	// A direct instance role is an approval too; re-pending such a user
	// on every login would bring back the stale "Pending" tag.
	if access, aerr := h.DB.ListUserAccess(ctx, userID); aerr == nil {
		switch access.DirectInstanceRole {
		case db.InstanceRoleAdmin, db.InstanceRoleEditor, db.InstanceRoleViewer:
			return nil
		}
	}
	gid := "grp-pending"
	_ = h.DB.CreateGroup(ctx, gid, "kuso-pending", "users awaiting admin approval")
	if err := h.DB.SetGroupTenancy(ctx, gid, db.GroupTenancy{
		InstanceRole: db.InstanceRolePending,
	}); err != nil {
		return err
	}
	return h.DB.AddUserToGroup(ctx, userID, gid)
}

// oauthBootstrapPromotionAllowed is the gate on the first-OAuth-user-
// becomes-admin path. The unrestricted form was a race: on an install
// with OAuth configured against an open-signup provider, whoever
// signed in first won instance admin even though the operator already
// held a password-seeded admin account. Policy:
//
//   - KUSO_OAUTH_BOOTSTRAP_ADMIN=true|1  → allowed (explicit opt-in),
//     still subject to the one-shot marker in PromoteUserToAdminIfNoAdmin.
//   - KUSO_OAUTH_BOOTSTRAP_ADMIN=false|0 → never allowed.
//   - unset → allowed ONLY when no password-seeded admin path exists
//     (no local 'admin' user with a human-usable password, active or not) —
//     the OAuth-only fresh install, where gating would brick first
//     login. A stub-hash 'admin' is an OAuth-created account, not a
//     password path, so it doesn't gate.
//
// Fails closed: if the seed-admin lookup errors for any reason other
// than not-found, promotion is denied rather than guessed.
func (h *OAuthHandler) oauthBootstrapPromotionAllowed(ctx context.Context) (bool, string) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KUSO_OAUTH_BOOTSTRAP_ADMIN"))) {
	case "true", "1":
		return true, ""
	case "false", "0":
		return false, "KUSO_OAUTH_BOOTSTRAP_ADMIN=false"
	}
	seed, err := h.DB.FindUserByUsername(ctx, "admin")
	if errors.Is(err, db.ErrNotFound) {
		return true, ""
	}
	if err != nil {
		return false, "seed-admin lookup failed: " + err.Error()
	}
	// Deliberately ignores IsActive: deactivating the seed admin must not
	// open promotion to the next OAuth sign-in.
	if seed.Provider.Valid && seed.Provider.String == "local" && !auth.IsStubPasswordHash(seed.Password) {
		return false, "password-seeded admin account exists — log in with it to grant roles"
	}
	return true, ""
}

// containsStr is a local copy of the helper in auth.go to avoid the
// circular tug-of-war if we hoist it into a shared util.
func containsStr(haystack []string, s string) bool {
	for _, h := range haystack {
		if h == s {
			return true
		}
	}
	return false
}

func (h *OAuthHandler) fail(w http.ResponseWriter, r *http.Request, op, next string, err error) {
	h.Logger.Error("oauth handler", "op", op, "err", err)
	redirectToLogin(w, r, loginErrFailed, next)
}

// failLogin sends the browser back to /login with the reason the account
// can't be used. The provider has already proven who this is, so saying that
// the account is disabled tells nobody else anything.
func (h *OAuthHandler) failLogin(w http.ResponseWriter, r *http.Request, op, next string, err error) {
	switch {
	case errors.Is(err, errOAuthAccountDisabled):
		h.Logger.Warn("oauth: login rejected — account disabled", "op", op, "err", err)
		redirectToLogin(w, r, loginErrDisabled, next)
	case errors.Is(err, errOAuthAccountConflict):
		h.Logger.Warn("oauth: login rejected — account collision", "op", op, "err", err)
		redirectToLogin(w, r, loginErrConflict, next)
	case errors.Is(err, errOAuthNoEmail):
		h.Logger.Warn("oauth: sign-up rejected — no email", "op", op, "err", err)
		redirectToLogin(w, r, loginErrNoEmail, next)
	case errors.Is(err, auth.ErrNoStableID):
		h.Logger.Error("oauth: login rejected — the provider sends no stable user id", "op", op, "err", err)
		redirectToLogin(w, r, loginErrNoID, next)
	default:
		h.fail(w, r, op, next, err)
	}
}

// requireOAuthDB HARD-FAILS the OAuth flow when no DB is wired. The
// OAuthState table is what makes the `state` parameter single-use and
// time-bounded — the real replay / login-CSRF defense. Without a DB the
// only remaining check is the self-referential state cookie (query ==
// cookie), which an attacker who can fix the victim's cookie satisfies.
// So rather than silently DEGRADE to cookie-only (the old `if h.DB !=
// nil` skip), we refuse to start/complete the flow. In production the
// router always wires DB (router.go), so this only trips on a genuine
// misconfiguration — exactly when failing closed is correct.
func (h *OAuthHandler) requireOAuthDB(w http.ResponseWriter) bool {
	if h.DB == nil {
		h.Logger.Error("oauth refused: no DB wired — OAuthState single-use enforcement unavailable")
		writeErr(w, http.StatusServiceUnavailable, "oauth unavailable")
		return false
	}
	return true
}

func setStateCookie(w http.ResponseWriter, r *http.Request, state string) {
	http.SetCookie(w, &http.Cookie{
		Name: stateCookieName(r), Value: state, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		MaxAge: 600,
		// Secure tracks the actual scheme so OAuth works on plain-HTTP
		// dev hosts (LAN-IP, un-TLS'd) the same way password login does
		// (auth.go uses isHTTPS); production stays TLS-terminated → Secure.
		Secure: isHTTPS(r),
	})
}

// clearStateCookie expires the state cookie once a callback has checked
// it; the server-side row is single-use, the cookie should be too.
func clearStateCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: stateCookieName(r), Value: "", Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		MaxAge: -1, Secure: isHTTPS(r),
	})
}

func verifyStateCookie(r *http.Request) bool {
	c, err := r.Cookie(stateCookieName(r))
	if err != nil || c.Value == "" {
		return false
	}
	// Constant-time compare so a timing oracle can't shave bits off
	// the state value over many forged callbacks. The string length
	// is also leaked by ConstantTimeCompare returning early on
	// mismatch, so first check lengths match in constant time too.
	q := r.URL.Query().Get("state")
	if len(q) != len(c.Value) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(q), []byte(c.Value)) == 1
}

// setJWTCookie writes the HttpOnly session cookie after OAuth, the same
// way password login does (auth.SetSessionCookie: __Host- over HTTPS,
// the plain name on HTTP dev hosts, where a Secure cookie would be
// dropped and login would bounce back to /login). MaxAge tracks the
// token's own exp claim; a token with no exp gets a 10y cookie.
func setJWTCookie(w http.ResponseWriter, r *http.Request, jwt string) {
	auth.SetSessionCookie(w, r, jwt, cookieMaxAgeFromJWT(jwt))
}

// cookieMaxAgeFromJWT reads the unverified exp claim off a freshly-
// minted token to size the session cookie. We just signed this token so
// no signature check is needed here — we only want its expiry. Returns
// a 10-year MaxAge when the token has no exp (never-expire sessions),
// and the 30-day default if the claim can't be read.
func cookieMaxAgeFromJWT(tok string) int {
	const tenYears = 10 * 365 * 24 * 60 * 60
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return db.DefaultSessionTTLSeconds
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return db.DefaultSessionTTLSeconds
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return db.DefaultSessionTTLSeconds
	}
	if claims.Exp == 0 {
		return tenYears // never-expire token
	}
	secs := claims.Exp - time.Now().Unix()
	if secs < 60 {
		secs = 60
	}
	return int(secs)
}

// redirectWithJWT finalises an OAuth flow by setting the HttpOnly
// session cookie and bouncing the browser to next, or "/?login=ok". The SPA
// reads session identity via /api/auth/session (which rides the
// cookie); JS never sees the JWT bytes.
//
// Previous implementation emitted "/#token=<jwt>" so the SPA could
// stash the JWT in localStorage for the WebSocket subprotocol
// bearer. That path is closed: the WS upgrade also reads the
// kuso.JWT_TOKEN cookie now (see logs_ws.go), so fragment delivery
// is dead code. Closing it removes the window where the token sits
// in browser history / analytics referer / third-party scripts on
// the landing page.
func redirectWithJWT(w http.ResponseWriter, r *http.Request, jwt, next string) {
	setJWTCookie(w, r, jwt)
	if next == "" {
		next = "/?login=ok"
	}
	http.Redirect(w, r, next, http.StatusFound)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// nullStringFrom wraps an optional string in sql.NullString. Empty
// input → Valid=false.
func nullStringFrom(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}
