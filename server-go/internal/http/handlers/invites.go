package handlers

// Invitation links — admin mints a token, shares the URL, the
// invitee redeems it through GH OAuth or local signup.
//
// Routes:
//   POST   /api/invites             — admin: mint a fresh invite
//   GET    /api/invites             — admin: list (newest-first), without
//                                     the links: those are shown once, on
//                                     create
//   DELETE /api/invites/{id}        — admin: revoke (soft) or delete
//   GET    /api/invites/lookup/{token} — public: read-only summary
//                                        for the signup page
//   POST   /api/invites/redeem      — public: create a local account
//                                        from {token, username, password}
//   POST   /api/invites/redeem/oauth/start — public: bind a token to
//                                             the GH OAuth state and
//                                             redirect (server-rendered
//                                             <form> on the signup page)
//
// The OAuth flow piggybacks on the existing /api/auth/github callback
// — we stash the invite ID in a short-lived cookie that the callback
// inspects and consumes.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/config"
	"kuso/server/internal/db"
)

// InvitesHandler hosts the invite endpoints. The Issuer is reused
// from the auth handler so redemption can mint a JWT inline.
type InvitesHandler struct {
	DB     *db.DB
	Issuer *auth.Issuer
	Config *config.Service
	Audit  *audit.Service
	Logger *slog.Logger
}

func (h *InvitesHandler) Mount(r chi.Router) {
	// Bearer-protected admin routes. Mount() is called inside the
	// authed group in router.go, so anything mounted here gets the
	// JWT middleware automatically.
	r.Post("/api/invites", h.Create)
	r.Get("/api/invites", h.List)
	r.Delete("/api/invites/{id}", h.Revoke)
}

// MountPublic wires the routes that DON'T require an auth token —
// the invitee hasn't created an account yet, so we can't bearer-gate
// these. Token entropy is the security boundary instead.
func (h *InvitesHandler) MountPublic(r chi.Router) {
	// Rate-limit redemption + lookup-by-token to keep an unauthenticated
	// attacker from brute-forcing invite tokens. 128-bit entropy already
	// makes this hard, but the limiter caps the attempt rate to drown
	// out timing-based oracle attacks.
	r.Get("/api/invites/lookup/{token}", RateLimitedInvite(h.Lookup))
	r.Post("/api/invites/redeem", RateLimitedInvite(h.RedeemLocal))
	r.Get("/api/invites/redeem/oauth/start", RateLimitedInvite(h.RedeemOAuthStart))
}

func invCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// ---------- Create ----------

type createInviteRequest struct {
	GroupID      string `json:"groupId"`      // optional; empty → no group
	InstanceRole string `json:"instanceRole"` // optional; empty → use group default
	ExpiresIn    string `json:"expiresIn"`    // duration, e.g. "168h" (7d). Empty = never.
	MaxUses      int    `json:"maxUses"`      // default 1
	Note         string `json:"note"`
	// Projects the invitee can open once signed up.
	Projects []db.InviteProject `json:"projects"`
}

type createInviteResponse struct {
	Invite db.Invite `json:"invite"`
	URL    string    `json:"url"`
}

// Create mints a fresh invite. user:write gates the route at the
// router; we still cross-check here so a buggy router config doesn't
// silently grant unauth'd minting.
func (h *InvitesHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok || !auth.Has(claims.Permissions, auth.PermUserWrite) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	var req createInviteRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if req.MaxUses < 0 {
		writeErr(w, http.StatusBadRequest, "maxUses must be >= 0")
		return
	}
	if req.MaxUses == 0 {
		req.MaxUses = 1
	}
	// Multi-use links MUST have an expiry. An "unlimited + never
	// expires" link is a public registration page in disguise — gate
	// it explicitly so an admin doesn't trip into open signup.
	if req.MaxUses > 1 && req.ExpiresIn == "" {
		writeErr(w, http.StatusBadRequest, "multi-use invites require expiresIn")
		return
	}
	var expiresAt *time.Time
	if req.ExpiresIn != "" {
		// parseRangeDuration also takes days/weeks ("7d"), which
		// time.ParseDuration rejects.
		d, err := parseRangeDuration(req.ExpiresIn)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "expiresIn: invalid duration (e.g. 72h, 7d, 2w)")
			return
		}
		t := time.Now().Add(d)
		expiresAt = &t
	}

	ctx, cancel := invCtx(r)
	defer cancel()

	// Validate the group exists if specified — surface a clear 400
	// instead of a foreign-key violation later.
	var groupID *string
	if req.GroupID != "" {
		if _, err := h.DB.GetGroup(ctx, req.GroupID); err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeErr(w, http.StatusBadRequest, "group not found")
				return
			}
			h.Logger.Error("create invite: validate group", "group", req.GroupID, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
			return
		}
		groupID = &req.GroupID
	}

	// Validate the instance role if specified — must be a known
	// constant. Anything else would silently grant unexpected
	// permissions on redemption.
	var instanceRole *string
	if req.InstanceRole != "" {
		switch req.InstanceRole {
		case "admin", "editor", "viewer":
			ir := req.InstanceRole
			instanceRole = &ir
		default:
			writeErr(w, http.StatusBadRequest, "instanceRole: must be admin, editor, or viewer")
			return
		}
	}

	if !requireGrant(w, r, "", instanceRolePerms(db.InstanceRole(req.InstanceRole))) {
		return
	}
	if req.GroupID != "" && !requireGroupGrant(w, r, h.DB, "", req.GroupID) {
		return
	}

	seen := map[string]bool{}
	for i, p := range req.Projects {
		if p.Project == "" || seen[p.Project] {
			writeErr(w, http.StatusBadRequest, "projects: each needs a name, listed once")
			return
		}
		seen[p.Project] = true
		if !validProjectRole(p.Role) {
			writeErr(w, http.StatusBadRequest, "projects: role must be admin, editor, viewer or empty")
			return
		}
		envs, err := auth.GrantEnvironmentNames(p.Environments)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "projects: "+err.Error())
			return
		}
		req.Projects[i].Environments = envs
		if !(&GrantsHandler{DB: h.DB}).requireProjectGrant(w, r, p.Project, "", p.Role) {
			return
		}
	}

	var note *string
	if req.Note != "" {
		n := req.Note
		note = &n
	}

	id, err := randomID()
	if err != nil {
		h.Logger.Error("invite: id", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	token, err := generateInviteToken()
	if err != nil {
		h.Logger.Error("invite: token", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if err := h.DB.CreateInvite(ctx, db.CreateInviteInput{
		ID:           id,
		Token:        token,
		GroupID:      groupID,
		InstanceRole: instanceRole,
		CreatedBy:    claims.UserID,
		ExpiresAt:    expiresAt,
		MaxUses:      req.MaxUses,
		Note:         note,
		Projects:     req.Projects,
	}); err != nil {
		h.Logger.Error("create invite", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	inv, err := h.DB.FindInviteByToken(ctx, token)
	if err != nil {
		h.Logger.Error("re-read invite", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	inv.Projects = req.Projects
	auditAccess(r.Context(), h.Audit, "critical", "invite.create", "invite/"+inv.ID,
		inviteAuditMessage(req.MaxUses, req.Projects))
	writeJSON(w, http.StatusCreated, createInviteResponse{
		Invite: *inv,
		URL:    inviteURL(r, token),
	})
}

func inviteAuditMessage(maxUses int, projects []db.InviteProject) string {
	msg := "created an invite for one sign-up"
	if maxUses != 1 {
		msg = fmt.Sprintf("created an invite for up to %d sign-ups", maxUses)
	}
	if len(projects) == 0 {
		return msg
	}
	names := make([]string, len(projects))
	for i, p := range projects {
		names[i] = p.Project
	}
	return msg + " to " + strings.Join(names, ", ")
}

// inviteURL returns the public link for an invite. Uses the request's
// host so it works behind the same ingress that served the API call.
//
// SECURITY: X-Forwarded-{Host,Proto} are user-controllable on any
// connection that isn't from a trusted upstream proxy. Trusting them
// unconditionally lets an Owner (who can hit POST /invites) forge an
// invite URL that points at a phishing domain — the recipient sees a
// link from a real kuso instance via the email/Slack channel and
// clicks it. Gate on peerIsTrustedProxy(remoteHost(r)) so the
// forwarded values are honoured only when the connection came from a
// KUSO_TRUSTED_PROXIES CIDR; otherwise we use r.Host (the address
// the connection terminated on) which is authoritative.
func inviteURL(r *http.Request, token string) string {
	scheme := "https"
	host := r.Host
	if peerIsTrustedProxy(remoteHost(r)) {
		if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
			scheme = proto
		}
		if forwarded := r.Header.Get("X-Forwarded-Host"); forwarded != "" {
			host = forwarded
		}
	} else if r.TLS == nil {
		scheme = "http"
	}
	return scheme + "://" + host + "/invite/" + token
}

// generateInviteToken produces a 22-char URL-safe token (16 random
// bytes, base64url, no padding). 128 bits of entropy = brute force
// is not the threat model.
func generateInviteToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// ---------- List ----------

func (h *InvitesHandler) List(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok || !auth.Has(claims.Permissions, auth.PermUserWrite) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	ctx, cancel := invCtx(r)
	defer cancel()
	invs, err := h.DB.ListInvites(ctx)
	if err != nil {
		h.Logger.Error("list invites", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, invs)
}

// ---------- Revoke ----------

func (h *InvitesHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok || !auth.Has(claims.Permissions, auth.PermUserWrite) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	ctx, cancel := invCtx(r)
	defer cancel()
	id := chi.URLParam(r, "id")
	if err := h.DB.RevokeInvite(ctx, id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "invite not found")
			return
		}
		h.Logger.Error("revoke invite", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	auditAccess(r.Context(), h.Audit, "warn", "invite.revoke", "invite/"+id, "revoked invite")
	w.WriteHeader(http.StatusNoContent)
}

// ---------- Lookup (public) ----------

// inviteSummary is what the signup page reads. NEVER includes the
// admin-only fields (createdBy, internal IDs) — only what's needed
// to render "you've been invited to <group>".
type inviteSummary struct {
	Token        string `json:"token"`
	GroupID      string `json:"groupId,omitempty"`
	GroupName    string `json:"groupName,omitempty"`
	InstanceRole string `json:"instanceRole,omitempty"`
	// Projects the invite grants, live once redeemed.
	Projects  []db.InviteProject `json:"projects,omitempty"`
	ExpiresAt *string            `json:"expiresAt,omitempty"`
	UsesLeft  int                `json:"usesLeft"`
	Note      string             `json:"note,omitempty"`
}

func (h *InvitesHandler) Lookup(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := invCtx(r)
	defer cancel()
	token := chi.URLParam(r, "token")
	inv, err := h.DB.FindInviteByToken(ctx, token)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "invite not found")
			return
		}
		h.Logger.Error("lookup invite", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if inv.RevokedAt.Valid {
		writeErr(w, http.StatusGone, "invite has been revoked")
		return
	}
	if inv.ExpiresAt.Valid && inv.ExpiresAt.Time.Before(time.Now()) {
		writeErr(w, http.StatusGone, "invite has expired")
		return
	}
	if inv.UsedCount >= inv.MaxUses {
		writeErr(w, http.StatusGone, "invite usage cap reached")
		return
	}
	out := inviteSummary{
		Token:    token,
		UsesLeft: inv.MaxUses - inv.UsedCount,
	}
	if inv.GroupID.Valid {
		out.GroupID = inv.GroupID.String
		// Resolve group name for display. Best-effort — if the group
		// was deleted between mint and lookup, we fall back to the ID.
		if g, err := h.DB.GetGroup(ctx, inv.GroupID.String); err == nil {
			out.GroupName = g.Name
		}
	}
	if inv.InstanceRole.Valid {
		out.InstanceRole = inv.InstanceRole.String
	}
	if out.Projects, err = h.DB.InviteProjects(ctx, inv.ID); err != nil {
		h.Logger.Warn("lookup invite: projects", "err", err)
	}
	if inv.ExpiresAt.Valid {
		s := inv.ExpiresAt.Time.UTC().Format(time.RFC3339)
		out.ExpiresAt = &s
	}
	if inv.Note.Valid {
		out.Note = inv.Note.String
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- Redeem (local username + password) ----------

type redeemLocalRequest struct {
	Token    string `json:"token"`
	Username string `json:"username"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

type redeemLocalResponse struct {
	AccessToken string `json:"access_token"`
}

// RedeemLocal creates a fresh username+password account, attaches it
// to the invite's group, and returns a JWT. The handler is the
// canonical "first-time signup" path for kuso — no separate
// /register endpoint exists, by design.
func (h *InvitesHandler) RedeemLocal(w http.ResponseWriter, r *http.Request) {
	var req redeemLocalRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if req.Token == "" || req.Username == "" || req.Password == "" || req.Email == "" {
		writeErr(w, http.StatusBadRequest, "token, username, email, password are required")
		return
	}
	if err := auth.CheckNewPassword(req.Password); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !validUsername(req.Username) {
		writeErr(w, http.StatusBadRequest, "username: lowercase letters/digits/underscore/hyphen, ≤32 chars")
		return
	}
	ctx, cancel := invCtx(r)
	defer cancel()

	if !requireLocalLogin(ctx, w, h.DB, h.Config) {
		return
	}

	// Pre-flight: make sure the username + email aren't already
	// taken, for a friendly 409. The real guarantee is the unique
	// index inside the redemption transaction below — a race past
	// this check rolls the whole redemption back, seat included.
	if _, err := h.DB.FindUserByUsername(ctx, req.Username); err == nil {
		writeErr(w, http.StatusConflict, "username already taken")
		return
	}
	if _, err := h.DB.FindUserByEmail(ctx, req.Email); err == nil {
		writeErr(w, http.StatusConflict, "email already in use")
		return
	}

	hash, err := auth.HashPassword(req.Password, 0)
	if err != nil {
		h.Logger.Error("invite: hash password", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}

	// One transaction: seat claim, user creation, the invite's direct
	// instance role, group membership (or pending fallback), and the
	// redemption audit row. No partial states — a failure after the
	// seat claim used to burn the seat and/or leave a user without
	// the invite's intended membership.
	id := randomHex(16)
	if _, err := h.DB.RedeemInviteNewUser(ctx, req.Token, db.InviteNewUser{
		ID:           id,
		Username:     req.Username,
		Email:        req.Email,
		PasswordHash: hash,
	}); err != nil {
		h.fail(w, err)
		return
	}

	jwt, cookieMaxAge, err := h.signFor(ctx, id, "local")
	if err != nil {
		h.Logger.Error("invite: sign jwt", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	// Redemption signs the invitee in, so record it like any other login.
	if err := h.DB.UpdateUserLogin(ctx, id, clientIP(r), time.Now()); err != nil {
		h.Logger.Warn("invite: record login", "err", err, "user", id)
	}
	// The dashboard's session is the cookie, as after a login.
	auth.SetSessionCookie(w, r, jwt, cookieMaxAge)
	writeJSON(w, http.StatusOK, redeemLocalResponse{AccessToken: jwt})
}

// ---------- Redeem via OAuth ----------

// inviteOAuthCookie is defined in oauth.go (the OAuth callback also
// needs to read it). Re-declared at use sites by name only.

func (h *InvitesHandler) RedeemOAuthStart(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if token == "" {
		writeErr(w, http.StatusBadRequest, "token query param required")
		return
	}
	// Validate the invite before kicking the OAuth round-trip so the
	// user gets an immediate 410 instead of a confusing GH error.
	ctx, cancel := invCtx(r)
	defer cancel()
	inv, err := h.DB.FindInviteByToken(ctx, token)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "invite not found")
			return
		}
		h.Logger.Error("invite oauth: find by token", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if inv.RevokedAt.Valid || (inv.ExpiresAt.Valid && inv.ExpiresAt.Time.Before(time.Now())) ||
		inv.UsedCount >= inv.MaxUses {
		writeErr(w, http.StatusGone, "invite is no longer redeemable")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     inviteOAuthCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
	// Bounce to the OAuth start endpoint — the existing sign-in flow
	// handles the rest. The callback inspects the cookie and runs
	// invite-redemption inline (see oauth.go).
	start := "/api/auth/github"
	if provider := r.URL.Query().Get("provider"); provider == "oauth2" || provider == "" && h.onlyGenericOAuth() {
		start = "/api/auth/oauth2"
	}
	http.Redirect(w, r, start, http.StatusFound)
}

// ---------- helpers ----------

func (h *InvitesHandler) onlyGenericOAuth() bool {
	if h.Config == nil {
		return false
	}
	f := h.Config.Features()
	return f.OAuth2Auth && !f.GithubAuth
}

func (h *InvitesHandler) signFor(ctx context.Context, userID, strategy string) (string, int, error) {
	roleName, _ := h.DB.UserRoleName(ctx, userID)
	if roleName == "" {
		roleName = "none"
	}
	groups, _ := h.DB.UserGroupNames(ctx, userID)
	if groups == nil {
		groups = []string{}
	}
	perms, _ := h.DB.UserPermissions(ctx, userID)
	if perms == nil {
		perms = []string{}
	}
	if tenancy, terr := h.DB.ListUserTenancy(ctx, userID); terr == nil {
		for _, p := range auth.Compute(tenancy) {
			already := false
			for _, q := range perms {
				if q == p {
					already = true
					break
				}
			}
			if !already {
				perms = append(perms, p)
			}
		}
	}
	user, err := h.DB.FindUserByID(ctx, userID)
	if err != nil {
		return "", 0, err
	}
	return signSessionToken(ctx, h.DB, h.Issuer, auth.Claims{
		UserID: user.ID, Username: user.Username, Role: roleName,
		UserGroups: groups, Permissions: perms, Strategy: strategy,
	})
}

func (h *InvitesHandler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrNotFound):
		writeErr(w, http.StatusNotFound, "invite not found")
	case errors.Is(err, db.ErrInviteRevoked):
		writeErr(w, http.StatusGone, "invite has been revoked")
	case errors.Is(err, db.ErrInviteExpired):
		writeErr(w, http.StatusGone, "invite has expired")
	case errors.Is(err, db.ErrInviteExhausted):
		writeErr(w, http.StatusGone, "invite usage cap reached")
	default:
		h.Logger.Error("invite redeem", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}

// validUsername mirrors the rule the rest of the kuso surface uses
// for k8s-friendly identifiers: lowercase, alphanumeric + dash + _, ≤32.
func validUsername(s string) bool {
	if len(s) == 0 || len(s) > 32 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '-' || r == '_':
		default:
			return false
		}
	}
	// Must start with a letter to keep tools that expect identifier-shape happy.
	return strings.IndexByte("abcdefghijklmnopqrstuvwxyz", s[0]) >= 0
}
