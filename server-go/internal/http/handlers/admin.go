package handlers

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	jwtlib "github.com/golang-jwt/jwt/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/logship"
)

// AdminHandler hosts the read-mostly /api routes that drive the admin
// pages of the Vue UI: users, roles, groups, audit, and the user's own
// tokens. Full CRUD on users/roles/groups is intentionally deferred —
// see kuso/Phase 8 — and lives behind the same JWT
// middleware so the listing surface is enough for the cutover.
type AdminHandler struct {
	DB     *db.DB
	Issuer *auth.Issuer
	Audit  *audit.Service
	Logger *slog.Logger
}

// Mount registers admin routes onto the bearer-protected router group.
func (h *AdminHandler) Mount(r chi.Router) {
	r.Get("/api/users", h.ListUsers)
	r.Get("/api/users/count", h.CountUsers)
	r.Get("/api/users/profile", h.Profile)

	r.Get("/api/roles", h.ListRoles)
	r.Get("/api/groups", h.ListGroups)

	r.Get("/api/tokens/my", h.ListMyTokens)
	r.Post("/api/tokens/my", h.CreateMyToken)
	r.Delete("/api/tokens/my/{id}", h.DeleteMyToken)
	r.Post("/api/tokens/self/renew", h.RenewSelfToken)

	// SQLite write-lock observability. Admin-only because it's a
	// process-level diagnostic, not a per-user signal.
	r.Get("/api/admin/db/stats", h.DBStats)
}

// DBStats returns the SQLite busy/wait counters. Each tick of busyCount
// is a request that hit the busy_timeout ceiling — a real saturation
// event, not a contention blip. Compare two snapshots over a window to
// get the rate.
func (h *AdminHandler) DBStats(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := adminCtx(r)
	defer cancel()
	// Marshal the flat StatsSnapshot (writeErrors/poolOpen/...) and
	// splice in a `migrations` field, keeping the existing top-level
	// shape backward-compatible with the web tile + the CLI.
	snap := h.DB.GetStats()
	b, _ := json.Marshal(snap)
	var resp map[string]any
	_ = json.Unmarshal(b, &resp)
	if resp == nil {
		resp = map[string]any{}
	}
	// Schema-migration state — applied/pending versions. A nonzero
	// Pending means the running binary expects migrations that haven't
	// applied (shouldn't happen: runMigrations runs at boot and fails
	// loud, but surfacing it makes a stuck/partial state visible).
	if st, err := h.DB.MigrationState(ctx); err == nil {
		resp["migrations"] = st
	}
	resp["logs"] = logStorageSummary(ctx, h.DB.AsLogDB())
	writeJSON(w, http.StatusOK, resp)
}

// logStorageSummary is the effective log retention next to the configured
// one: once the byte budget prunes, the archive can hold hours, not days.
// Best-effort; a failed read leaves its fields out.
func logStorageSummary(ctx context.Context, ldb *db.LogDB) map[string]any {
	out := map[string]any{
		"configuredRetentionDays": int(logship.ConfiguredRetention().Hours() / 24),
	}
	if oldest, err := ldb.OldestLogTs(ctx); err == nil && !oldest.IsZero() {
		out["oldestTs"] = oldest.UTC().Format(time.RFC3339)
		out["effectiveRetentionHours"] = int(time.Since(oldest).Hours())
	}
	if st, err := ldb.LogStorageStats(ctx); err == nil {
		out["liveRows"] = st.LiveRows
		out["liveBytes"] = st.LiveBytes()
		out["tableBytes"] = st.TotalBytes
		out["bytesPerRow"] = int(st.BytesPerRow())
	}
	if ok, err := ldb.HasLogTrigramIndex(ctx); err == nil {
		out["trigramIndex"] = ok
	}
	return out
}

func adminCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// ListUsers returns the slim user-list shape.
// ListUsers and ListGroups also admit user:write: the users page is where
// a delegated user manager does their job.
func (h *AdminHandler) ListUsers(w http.ResponseWriter, r *http.Request) {
	if !requireUserListRead(w, r) {
		return
	}
	ctx, cancel := adminCtx(r)
	defer cancel()
	out, err := h.DB.ListUsers(ctx)
	if err != nil {
		h.fail(w, "list users", err)
		return
	}
	writeJSON(w, http.StatusOK, summariseUsers(out))
}

// CountUsers returns {count: N}. Admin-only — the count itself isn't
// sensitive but the endpoint sits next to ListUsers + we don't want
// drive-by enumeration probes confusing the audit story.
func (h *AdminHandler) CountUsers(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := adminCtx(r)
	defer cancel()
	n, err := h.DB.CountUsers(ctx)
	if err != nil {
		h.fail(w, "count users", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"count": n})
}

// Profile returns the current user's profile, derived from the JWT
// claims plus a DB lookup for fields not in the JWT. During a database
// outage it answers "degraded": the username from the token and the access
// the cached tenancy gives, with the name, email and picture empty. The web
// needs this answer to open any page. Without a cached tenancy it fails: an
// empty role map would read as an account nobody has let in yet.
func (h *AdminHandler) Profile(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ctx, cancel := adminCtx(r)
	defer cancel()
	tenancy, terr := h.DB.ListUserTenancyCached(ctx, claims.UserID)
	u, err := h.DB.FindUserByID(ctx, claims.UserID)
	degraded := db.IsOutage(err) && terr == nil
	if degraded {
		u = &db.User{ID: claims.UserID, Username: claims.Username}
	} else if err != nil {
		h.fail(w, "profile", err)
		return
	}
	// Role-system v2: the JWT only carries instance-level perms, so the
	// client can't derive project access from claims.Permissions alone.
	// Resolve the caller's effective tenancy and expose:
	//   - instanceRole: admin|editor|viewer|"" (the user's level)
	//   - projectRoles: { <project>: admin|editor|viewer } for every
	//     project the user can see (admins → all-access flag instead).
	// The web useCan()/usePending() consume these to gate per-project
	// affordances correctly. Best-effort: on a resolution error we fall
	// back to empty (the server gates still enforce; UI just hides).
	instanceRole := ""
	projectRoles := map[string]string{}
	// Roles held only on some environments; projectRoles holds what the
	// caller may do on the project as a whole.
	projectEnvironments := map[string][]db.ProjectMembership{}
	adminAll := auth.CallerIsInstanceAdmin(claims)
	if terr == nil {
		if claims.Scope == nil {
			instanceRole = string(tenancy.InstanceRole)
		}
		for _, m := range tenancy.ProjectMemberships {
			if role := auth.CallerProjectRole(claims, tenancy, m.Project); role != "" {
				projectRoles[m.Project] = string(role)
			}
			if len(m.Environments) > 0 && tenancy.InstanceRole != db.InstanceRoleAdmin && claims.Scope.AllowsProject(m.Project) {
				projectEnvironments[m.Project] = append(projectEnvironments[m.Project], m)
			}
		}
		// An instance admin holds no membership rows to list.
		if claims.Scope != nil {
			for _, p := range claims.Scope.Projects {
				if role := auth.CallerProjectRole(claims, tenancy, p); role != "" {
					projectRoles[p] = string(role)
				}
			}
		}
	}
	resp := map[string]any{
		"id":           u.ID,
		"username":     u.Username,
		"email":        u.Email,
		"firstName":    nullStr(u.FirstName),
		"lastName":     nullStr(u.LastName),
		"image":        nullStr(u.Image),
		"role":         claims.Role,
		"userGroups":   claims.UserGroups,
		"permissions":  claims.Permissions,
		"instanceRole": instanceRole,
		// adminAll=true means "sees every project as admin" (instance
		// admin); the per-project map is then irrelevant to the client.
		"adminAll":            adminAll,
		"projectRoles":        projectRoles,
		"projectEnvironments": projectEnvironments,
	}
	if claims.Scope != nil {
		resp["scope"] = claims.Scope
	}
	if degraded {
		resp["degraded"] = true
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *AdminHandler) ListRoles(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := adminCtx(r)
	defer cancel()
	out, err := h.DB.ListRoles(ctx)
	if err != nil {
		h.fail(w, "list roles", err)
		return
	}
	rs := make([]map[string]any, 0, len(out))
	for _, role := range out {
		rs = append(rs, map[string]any{"id": role.ID, "name": role.Name, "description": nullStr(role.Description)})
	}
	writeJSON(w, http.StatusOK, rs)
}

func (h *AdminHandler) ListGroups(w http.ResponseWriter, r *http.Request) {
	if !requireUserListRead(w, r) {
		return
	}
	ctx, cancel := adminCtx(r)
	defer cancel()
	out, err := h.DB.ListGroups(ctx)
	if err != nil {
		h.fail(w, "list groups", err)
		return
	}
	gs := make([]map[string]any, 0, len(out))
	for _, group := range out {
		gs = append(gs, map[string]any{"id": group.ID, "name": group.Name, "description": nullStr(group.Description)})
	}
	writeJSON(w, http.StatusOK, gs)
}

// ---- tokens (current user) -----------------------------------------------

type createTokenRequest struct {
	Name         string   `json:"name"`
	ExpiresAt    string   `json:"expiresAt"`
	Access       string   `json:"access"`
	Projects     []string `json:"projects"`
	Environments []string `json:"environments"`
	Data         bool     `json:"data"`
	// ReadProduction: an environment-limited token also reads production.
	ReadProduction bool `json:"readProduction"`
}

type createTokenResponse struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt"`
	tokenScopeView
}

// tokenScopeView is how every token answer shows a scope.
type tokenScopeView struct {
	Access         string   `json:"access"`
	Projects       []string `json:"projects"`
	Environments   []string `json:"environments"`
	Data           bool     `json:"data"`
	ReadProduction bool     `json:"readProduction"`
}

func viewTokenScope(s *auth.TokenScope) tokenScopeView {
	if s == nil {
		s = &auth.TokenScope{Access: auth.AccessFull}
	}
	return tokenScopeView{
		Access:         string(s.Access),
		Projects:       append([]string{}, s.Projects...),
		Environments:   append([]string{}, s.Environments...),
		Data:           s.Data,
		ReadProduction: s.ReadProduction,
	}
}

// viewStoredScope shows a Token row's scope column. The column is display
// only; the signed claim is what's enforced.
func viewStoredScope(stored string) tokenScopeView {
	if stored == "" {
		return viewTokenScope(nil)
	}
	var s auth.TokenScope
	if err := json.Unmarshal([]byte(stored), &s); err != nil {
		return tokenScopeView{Access: "unknown", Projects: []string{}, Environments: []string{}}
	}
	return viewTokenScope(&s)
}

func storedScope(s *auth.TokenScope) (string, error) {
	if s == nil {
		return "", nil
	}
	b, err := json.Marshal(s)
	return string(b), err
}

// requestedTokenScope validates the scope of a token for ownerID. Naming
// a project the owner can't reach is refused: the scope would never grant
// it, so it is a typo. On false the response is already written.
func requestedTokenScope(ctx context.Context, w http.ResponseWriter, d *db.DB, ownerID string, req createTokenRequest) (*auth.TokenScope, bool) {
	scope, err := auth.NewTokenScope(req.Access, req.Projects, req.Environments, req.Data, req.ReadProduction)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	if scope == nil || len(scope.Projects) == 0 {
		return scope, true
	}
	tenancy, err := d.ListUserTenancyCached(ctx, ownerID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal")
		return nil, false
	}
	for _, p := range scope.Projects {
		if !auth.HasProjectMembership(tenancy, p) {
			writeErr(w, http.StatusBadRequest, "invalid token scope: the token's owner has no access to project "+strconv.Quote(p))
			return nil, false
		}
	}
	return scope, true
}

// requireUnscoped refuses callers holding a scoped token. The route table
// already does; minting is the one place a miss would hand out authority.
func requireUnscoped(w http.ResponseWriter, r *http.Request) bool {
	if c, ok := auth.ClaimsFromContext(r.Context()); ok && c.Scope != nil {
		writeErr(w, http.StatusForbidden, "forbidden: a scoped API token can't create API tokens")
		return false
	}
	return true
}

// CreateMyToken issues a long-lived JWT for the current user and stores
// the metadata row.
func (h *AdminHandler) CreateMyToken(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !requireUnscoped(w, r) || !requireNotPending(r.Context(), w, h.DB) {
		return
	}
	var req createTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if req.Name == "" {
		writeErr(w, http.StatusBadRequest, "name required")
		return
	}
	// SECURITY: a personal token bakes the user's CURRENT instance
	// permissions into its JWT claims. Instance-level gates
	// (requireAdmin / the admin bypass in requireProjectAccess) trust
	// claims.Permissions verbatim, so a token minted today keeps its
	// perms until it expires or is explicitly revoked — a later role
	// demotion is NOT reflected in an already-issued token. We therefore
	// cap the lifetime: no personal token may outlive maxTokenTTL. The
	// "never expires" request is clamped to the cap rather than minting a
	// truly infinite bearer, bounding the window a stale baked perm set
	// can be replayed. (A full fix would re-resolve perms at verify time,
	// which lives in the auth middleware; capping is the safe minimal
	// improvement here.)
	const maxTokenTTL = 365 * 24 * time.Hour
	maxExpiry := time.Now().UTC().Add(maxTokenTTL)
	var expiresAt time.Time
	if req.ExpiresAt == "" || req.ExpiresAt == "never" || req.ExpiresAt == "null" {
		expiresAt = maxExpiry
	} else {
		var err error
		expiresAt, err = time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "expiresAt must be RFC3339 or empty for never-expires")
			return
		}
		// Clamp any requested expiry past the cap down to the cap.
		if expiresAt.After(maxExpiry) {
			expiresAt = maxExpiry
		}
	}

	ctx, cancel := adminCtx(r)
	defer cancel()
	scope, ok := requestedTokenScope(ctx, w, h.DB, claims.UserID, req)
	if !ok {
		return
	}
	scopeCol, err := storedScope(scope)
	if err != nil {
		h.fail(w, "token scope", err)
		return
	}

	id, err := newID()
	if err != nil {
		h.Logger.Error("token id", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}

	tokenClaims := auth.Claims{
		UserID:      claims.UserID,
		Username:    claims.Username,
		Role:        claims.Role,
		UserGroups:  claims.UserGroups,
		Permissions: claims.Permissions,
		Strategy:    "token",
		Scope:       scope,
	}
	// Pin the JWT jti to the Token row id so deleting the row can revoke
	// the exact bearer (see DeleteMyToken → RevokeToken). Without this
	// the jti is a fresh random value unrelated to the row and a
	// "deleted" token keeps authenticating until natural expiry.
	tokenClaims.ID = id
	// Every personal token now carries a real exp (capped at
	// maxTokenTTL) — we no longer mint exp-less bearers, so a demoted
	// user's stale token can't outlive the cap.
	jwt, serr := h.Issuer.SignWithExpiry(tokenClaims, expiresAt)
	if serr != nil {
		h.Logger.Error("sign token", "err", serr)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}

	row := &db.Token{
		ID:        id,
		UserID:    claims.UserID,
		ExpiresAt: expiresAt,
		IsActive:  true,
		CreatedAt: time.Now().UTC(),
		Scope:     scopeCol,
	}
	row.Name.Valid = true
	row.Name.String = req.Name

	if err := h.DB.CreateToken(ctx, row); err != nil {
		h.fail(w, "create token", err)
		return
	}
	auditAccess(r.Context(), h.Audit, "critical", "token.create", "token/"+id,
		"minted API token "+strconv.Quote(req.Name)+" with "+scope.String()+", expiring "+expiresAt.UTC().Format(time.RFC3339))
	writeJSON(w, http.StatusOK, createTokenResponse{
		ID:             id,
		Name:           req.Name,
		Token:          jwt,
		ExpiresAt:      expiresAt.UTC().Format(time.RFC3339),
		tokenScopeView: viewTokenScope(scope),
	})
}

// ListMyTokens returns the metadata rows for the current user's tokens.
// The token material itself is never persisted — only the JWT issued at
// creation time has the secret bits.
func (h *AdminHandler) ListMyTokens(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ctx, cancel := adminCtx(r)
	defer cancel()
	rows, err := h.DB.ListTokensForUser(ctx, claims.UserID)
	if err != nil {
		h.fail(w, "list tokens", err)
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, t := range rows {
		scope := viewStoredScope(t.Scope)
		out = append(out, map[string]any{
			"access":         scope.Access,
			"projects":       scope.Projects,
			"environments":   scope.Environments,
			"data":           scope.Data,
			"readProduction": scope.ReadProduction,
			"id":             t.ID,
			"name":           nullStr(t.Name),
			"createdAt":      t.CreatedAt.UTC().Format(time.RFC3339),
			"expiresAt":      t.ExpiresAt.UTC().Format(time.RFC3339),
			"isActive":       t.IsActive,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// DeleteMyToken removes one of the current user's tokens.
func (h *AdminHandler) DeleteMyToken(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ctx, cancel := adminCtx(r)
	defer cancel()
	if err := h.DB.DeleteUserToken(ctx, claims.UserID, chi.URLParam(r, "id")); err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeErr(w, http.StatusNotFound, "token not found")
		default:
			h.fail(w, "delete token", err)
		}
		return
	}
	auditAccess(r.Context(), h.Audit, "warn", "token.revoke", "token/"+chi.URLParam(r, "id"), "revoked own API token")
	w.WriteHeader(http.StatusNoContent)
}

// ---- helpers -------------------------------------------------------------

func summariseUsers(in []db.UserSummary) []map[string]any {
	out := make([]map[string]any, 0, len(in))
	for _, u := range in {
		if u.Groups == nil {
			u.Groups = []string{}
		}
		row := map[string]any{
			"id":        u.ID,
			"username":  u.Username,
			"email":     u.Email,
			"firstName": nullStr(u.FirstName),
			"lastName":  nullStr(u.LastName),
			"isActive":  u.IsActive,
			"role":      nullStr(u.RoleName),
			// v2 direct instance role (admin/editor/viewer or "" =
			// inherit from groups). The Users admin UI edits this via
			// PUT /api/users/:id/instance-role.
			"instanceRole": nullStr(u.InstanceRole),
			"provider":     nullStr(u.Provider),
			"groups":       u.Groups,
			// What they can open: every project for an admin, else the
			// granted ones. Neither the role nor a group alone opens any.
			"projects":    append([]string{}, u.Projects...),
			"allProjects": u.AllProjects,
		}
		if !u.CreatedAt.IsZero() {
			row["createdAt"] = u.CreatedAt.UTC().Format(time.RFC3339)
		}
		if u.LastLogin.Valid {
			row["lastLogin"] = u.LastLogin.Time.UTC().Format(time.RFC3339)
		}
		out = append(out, row)
	}
	return out
}

func (h *AdminHandler) fail(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, db.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, db.ErrNotFound, kindFromOp(op)))
	default:
		h.Logger.Error("admin handler", "op", op, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// nullStr returns the string value of a sql.NullString, or "" when
// invalid. We emit empty strings on the wire because the Vue client
// treats null and "" the same and the existing TS server also returns
// empty for missing columns.
func nullStr(n sql.NullString) string {
	if !n.Valid {
		return ""
	}
	return n.String
}

// renewOverlap is how long a renewed token keeps working beside its
// successor: long enough for an MCP process that read it before another
// renewed it to finish a working day. Equal to renewMinAge, so at most two
// generations of a token are ever live.
var (
	renewOverlap = 24 * time.Hour
	renewMinAge  = 24 * time.Hour
)

// RenewSelfToken swaps the scoped API token the caller authenticates with
// for a fresh one: same owner, scope, name and lifetime, measured from now.
// A token nobody presents still expires, and revoking the new one kills the
// old one too. Renewing again with the old token while it still works
// answers the same new token, so a client that lost the first answer
// isn't locked out once the overlap ends: it is signed again from the
// stored id and times, and no token is ever stored.
func (h *AdminHandler) RenewSelfToken(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if claims.Strategy != "token" || claims.Scope == nil || claims.ID == "" {
		writeErr(w, http.StatusForbidden, "forbidden: only a scoped API token can renew itself")
		return
	}
	if claims.IssuedAt == nil || claims.ExpiresAt == nil {
		writeErr(w, http.StatusForbidden, "forbidden: this token has no expiry to renew")
		return
	}
	if !requireNotPending(r.Context(), w, h.DB) {
		return
	}
	issued, oldExp := claims.IssuedAt.Time, claims.ExpiresAt.Time
	if age := time.Since(issued); age < renewMinAge {
		w.Header().Set("Retry-After", strconv.Itoa(int((renewMinAge-age).Seconds())+1))
		writeErr(w, http.StatusTooManyRequests, "this token was issued less than a day ago; it can renew once a day")
		return
	}
	const maxTokenTTL = 365 * 24 * time.Hour
	lifetime := min(oldExp.Sub(issued), maxTokenTTL)
	// Whole seconds, as the JWT carries them, so the answer can be signed
	// again byte for byte.
	issuedAt := time.Now().UTC().Truncate(time.Second)
	expiresAt := issuedAt.Add(lifetime).Truncate(time.Second)

	ctx, cancel := adminCtx(r)
	defer cancel()
	scopeCol, err := storedScope(claims.Scope)
	if err != nil {
		h.fail(w, "token scope", err)
		return
	}
	id, err := newID()
	if err != nil {
		h.fail(w, "token id", err)
		return
	}
	successor := func(id string, issuedAt, expiresAt time.Time) (string, error) {
		return h.Issuer.SignIssuedAt(auth.Claims{
			UserID:           claims.UserID,
			Username:         claims.Username,
			Role:             claims.Role,
			UserGroups:       claims.UserGroups,
			Strategy:         "token",
			Scope:            claims.Scope,
			RegisteredClaims: jwtlib.RegisteredClaims{ID: id},
		}, issuedAt, expiresAt)
	}
	jwt, err := successor(id, issuedAt, expiresAt)
	if err != nil {
		h.fail(w, "sign token", err)
		return
	}
	next := &db.Token{ID: id, ExpiresAt: expiresAt, CreatedAt: issuedAt, Scope: scopeCol}
	if err := h.DB.RenewToken(ctx, claims.ID, claims.UserID, oldExp, renewOverlap, next); err != nil {
		switch {
		case errors.Is(err, db.ErrTokenRenewed):
			prev, perr := h.DB.RenewedSuccessor(ctx, claims.ID, claims.UserID)
			if perr != nil {
				writeErr(w, http.StatusConflict, "this token was already renewed; use the new one")
				return
			}
			again, serr := successor(prev.ID, prev.CreatedAt, prev.ExpiresAt)
			if serr != nil {
				h.fail(w, "sign token", serr)
				return
			}
			writeJSON(w, http.StatusOK, createTokenResponse{
				ID:             prev.ID,
				Name:           nullStr(prev.Name),
				Token:          again,
				ExpiresAt:      prev.ExpiresAt.Format(time.RFC3339),
				tokenScopeView: viewTokenScope(claims.Scope),
			})
		case errors.Is(err, db.ErrNotFound):
			writeErr(w, http.StatusUnauthorized, "unauthorized: token is no longer accepted")
		default:
			h.fail(w, "renew token", err)
		}
		return
	}
	name := nullStr(next.Name)
	auditAccess(r.Context(), h.Audit, "info", "token.renew", "token/"+id,
		"API token "+strconv.Quote(name)+" renewed itself (was token/"+claims.ID+"), expiring "+expiresAt.Format(time.RFC3339))
	writeJSON(w, http.StatusOK, createTokenResponse{
		ID:             id,
		Name:           name,
		Token:          jwt,
		ExpiresAt:      expiresAt.Format(time.RFC3339),
		tokenScopeView: viewTokenScope(claims.Scope),
	})
}
