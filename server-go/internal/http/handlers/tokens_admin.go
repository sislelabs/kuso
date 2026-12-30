package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// TokensAdminHandler hosts the admin-scope token routes:
//
//	GET    /api/tokens
//	POST   /api/tokens/user/{userId}
//	DELETE /api/tokens/{id}
//
// The current-user routes (/api/tokens/my*) live on AdminHandler.
type TokensAdminHandler struct {
	DB     *db.DB
	Issuer *auth.Issuer
	Audit  *audit.Service
	Logger *slog.Logger
}

func (h *TokensAdminHandler) Mount(r chi.Router) {
	r.Get("/api/tokens", h.ListAll)
	r.Post("/api/tokens/user/{userId}", h.IssueForUser)
	r.Delete("/api/tokens/{id}", h.Delete)
}

func tokAdminCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

func (h *TokensAdminHandler) ListAll(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	ctx, cancel := tokAdminCtx(r)
	defer cancel()
	rows, err := h.DB.ListAllTokens(ctx)
	if err != nil {
		h.Logger.Error("list all tokens", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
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
			"user": map[string]any{
				"id": t.UserID, "username": t.Username, "email": t.Email,
			},
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// IssueForUser mints a token JWT for an arbitrary user. Admin-only.
// Body shape mirrors the user-self path: {name, expiresAt, access, projects}.
func (h *TokensAdminHandler) IssueForUser(w http.ResponseWriter, r *http.Request) {
	if !requireUnscoped(w, r) || !requireUserWrite(w, r) {
		return
	}
	var req createTokenRequest
	if err := decodeStrict(r.Body, &req); err != nil || req.Name == "" {
		writeErr(w, http.StatusBadRequest, badBody(err, "name required"))
		return
	}
	// SECURITY (SEC-3): admin-issued tokens bake the target user's
	// CURRENT permissions into the JWT exactly like the self-service
	// path, so they carry the same demotion-replay risk and must be
	// bounded the same way. Cap the lifetime at maxTokenTTL; "never" is
	// clamped to the cap rather than minting a truly exp-less bearer
	// that a later demotion/offboard can never invalidate short of an
	// explicit revoke. Matches CreateMyToken's maxTokenTTL.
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
		if expiresAt.After(maxExpiry) {
			expiresAt = maxExpiry
		}
	}
	if !requireGrantOverUser(w, r, h.DB, chi.URLParam(r, "userId")) {
		return
	}
	ctx, cancel := tokAdminCtx(r)
	defer cancel()
	user, err := h.DB.FindUserByID(ctx, chi.URLParam(r, "userId"))
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeErr(w, http.StatusNotFound, "user not found")
		default:
			h.Logger.Error("find user", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
		}
		return
	}
	if !user.IsActive {
		writeErr(w, http.StatusConflict, "this account is deactivated; reactivate it before issuing a token")
		return
	}
	scope, ok := requestedTokenScope(ctx, w, h.DB, user.ID, req)
	if !ok {
		return
	}
	scopeCol, err := storedScope(scope)
	if err != nil {
		h.Logger.Error("token scope", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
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
	id, err := randomID()
	if err != nil {
		h.Logger.Error("token id", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	// Pin the JWT jti to the Token row id so Delete can revoke the exact
	// bearer (see TokensAdminHandler.Delete → RevokeToken).
	tokenClaims := auth.Claims{
		UserID: user.ID, Username: user.Username, Role: roleName,
		UserGroups: groups, Permissions: perms, Strategy: "token",
		Scope: scope,
	}
	tokenClaims.ID = id
	jwt, err := h.Issuer.SignWithExpiry(tokenClaims, expiresAt)
	if err != nil {
		h.Logger.Error("sign token", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	row := &db.Token{
		ID:        id,
		UserID:    user.ID,
		ExpiresAt: expiresAt,
		IsActive:  true,
		CreatedAt: time.Now().UTC(),
		Scope:     scopeCol,
	}
	row.Name.Valid = true
	row.Name.String = req.Name
	if err := h.DB.CreateToken(ctx, row); err != nil {
		h.Logger.Error("create token", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   "token.issue",
		Resource: "token/" + id,
		Message: fmt.Sprintf("issued API token %q for user %q (%s) with %s expires=%s",
			req.Name, user.Username, user.ID, scope, expiresAt.UTC().Format(time.RFC3339)),
	})
	writeJSON(w, http.StatusOK, createTokenResponse{
		ID: id, Name: req.Name, Token: jwt, ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
		tokenScopeView: viewTokenScope(scope),
	})
}

func (h *TokensAdminHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	ctx, cancel := tokAdminCtx(r)
	defer cancel()
	if err := h.DB.DeleteToken(ctx, chi.URLParam(r, "id")); err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeErr(w, http.StatusNotFound, "token not found")
		default:
			h.Logger.Error("delete token", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
		}
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   "token.revoke",
		Resource: "token/" + chi.URLParam(r, "id"),
		Message:  "revoked API token " + chi.URLParam(r, "id"),
	})
	w.WriteHeader(http.StatusNoContent)
}
