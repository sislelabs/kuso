package handlers

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// UsersHandler hosts the full /api/users CRUD that the admin pages use.
// Read-only listing + profile already live on AdminHandler; mutations
// live here so the file's blast radius stays small.
type UsersHandler struct {
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
}

func (h *UsersHandler) auditUser(ctx context.Context, sev, action, target, msg string) {
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: sev,
		Action:   action,
		Resource: "user/" + target,
		Message:  msg,
	})
}

// Mount registers the user mutation routes onto the bearer-protected
// router. The READ routes (/api/users, /api/users/count,
// /api/users/profile) stay on AdminHandler.
func (h *UsersHandler) Mount(r chi.Router) {
	r.Post("/api/users", h.Create)
	r.Get("/api/users/username/{username}", h.GetByUsername)
	r.Get("/api/users/id/{id}", h.GetByID)
	r.Put("/api/users/id/{id}", h.Update)
	r.Delete("/api/users/id/{id}", h.Delete)
	r.Put("/api/users/id/{id}/password", h.UpdatePassword)
	r.Put("/api/users/profile", h.UpdateProfile)
	r.Put("/api/users/profile/password", h.UpdateMyPassword)
	r.Post("/api/users/profile/avatar", h.UpdateMyAvatar)
	r.Get("/api/users/profile/totp", h.TOTPStatus)
	r.Post("/api/users/profile/totp/enroll", h.TOTPEnroll)
	r.Post("/api/users/profile/totp/confirm", h.TOTPConfirm)
	r.Post("/api/users/profile/totp/recovery-codes", h.TOTPRecoveryCodes)
	r.Post("/api/users/profile/totp/disable", h.TOTPDisable)
	r.Delete("/api/users/id/{id}/totp", h.ResetTOTP)
}

func usersCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// createUserRequest mirrors the TS payload shape.
type createUserRequest struct {
	Username  string `json:"username"`
	Email     string `json:"email"`
	Password  string `json:"password"`
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
	RoleID    string `json:"roleId"`
	IsActive  *bool  `json:"isActive"`
}

func (h *UsersHandler) Create(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	var req createUserRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if req.Username == "" || req.Email == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "username, email, password required")
		return
	}
	if req.RoleID != "" && !requireRoleGrant(w, r, h.DB, "", req.RoleID) {
		return
	}
	hash, err := auth.HashPassword(req.Password, 0)
	if err != nil {
		h.fail(w, "hash password", err)
		return
	}
	id, err := randomID()
	if err != nil {
		h.fail(w, "id", err)
		return
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	if err := h.DB.CreateUser(ctx, db.CreateUserInput{
		ID: id, Username: req.Username, Email: req.Email, FirstName: req.FirstName, LastName: req.LastName,
		PasswordHash: hash, RoleID: req.RoleID, IsActive: active,
	}); err != nil {
		if db.IsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, "a user with that name or email already exists")
			return
		}
		h.fail(w, "create user", err)
		return
	}
	h.auditUser(ctx, "warn", "user.create", id,
		fmt.Sprintf("created user %q email=%q roleId=%q active=%v", req.Username, req.Email, req.RoleID, active))
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": id, "username": req.Username, "email": req.Email,
		"firstName": req.FirstName, "lastName": req.LastName, "isActive": active, "roleId": req.RoleID,
	})
}

func (h *UsersHandler) GetByUsername(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	u, err := h.DB.FindUserByUsername(ctx, chi.URLParam(r, "username"))
	if err != nil {
		h.fail(w, "find user", err)
		return
	}
	writeJSON(w, http.StatusOK, userResponse(u))
}

func (h *UsersHandler) GetByID(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	u, err := h.DB.FindUserByID(ctx, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, "find user", err)
		return
	}
	writeJSON(w, http.StatusOK, userResponse(u))
}

// updateUserRequest is partial — only the supplied fields land in the
// UPDATE statement.
type updateUserRequest struct {
	FirstName *string `json:"firstName,omitempty"`
	LastName  *string `json:"lastName,omitempty"`
	Email     *string `json:"email,omitempty"`
	RoleID    *string `json:"roleId,omitempty"`
	IsActive  *bool   `json:"isActive,omitempty"`
}

func (h *UsersHandler) Update(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	var req updateUserRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	userID := chi.URLParam(r, "id")
	// A user:write holder may administer OTHER users' roles, but must not
	// change their OWN role or active flag — otherwise a delegated "user
	// manager" could grant themselves a higher role (self-escalation). The
	// reserved-perm allowlist blocks minting settings:admin into a role,
	// and this blocks the self-assignment leg of the same attack. Admins
	// change their own role through a different, intentional path; a
	// user:write-only principal editing themselves here is the risk.
	if (req.RoleID != nil || req.IsActive != nil) && userID == actingUserID(r) {
		writeErr(w, http.StatusForbidden, "forbidden: cannot change your own role or active status")
		return
	}
	if !requireGrantOverUser(w, r, h.DB, userID) {
		return
	}
	if req.RoleID != nil && *req.RoleID != "" && !requireRoleGrant(w, r, h.DB, userID, *req.RoleID) {
		return
	}
	if err := h.DB.UpdateUser(ctx, userID, db.UpdateUserInput{
		FirstName: req.FirstName, LastName: req.LastName, Email: req.Email, RoleID: req.RoleID, IsActive: req.IsActive,
	}); err != nil {
		if db.IsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, "another user has that email")
			return
		}
		h.fail(w, "update user", err)
		return
	}
	// Token invalidation only on permission-shrinking changes:
	// role swap (could shrink), deactivation (always shrinks). A
	// pure first-name edit doesn't warrant logging the user out.
	shrinks := req.RoleID != nil || (req.IsActive != nil && !*req.IsActive)
	if shrinks {
		reason := "user.update"
		if req.IsActive != nil && !*req.IsActive {
			reason = "user.deactivate"
		} else if req.RoleID != nil {
			reason = "user.role.change"
		}
		if err := h.DB.InvalidateUserTokens(r.Context(), userID, reason, time.Now()); err != nil {
			h.Logger.Warn("update user: invalidate tokens", "user", userID, "err", err)
		}
	}
	h.auditUser(ctx, "warn", "user.update", userID, "updated user "+userID+describeUserUpdate(req))
	w.WriteHeader(http.StatusNoContent)
}

func (h *UsersHandler) Delete(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	userID := chi.URLParam(r, "id")
	if !requireGrantOverUser(w, r, h.DB, userID) {
		return
	}
	// Bump the watermark before deletion — once the User row is
	// gone the FK on UserTokenInvalidation has nothing to point at,
	// but the row itself is keyed by userID (text PK, no FK), so
	// it survives and keeps any leftover JWT for that userID dead.
	if err := h.DB.InvalidateUserTokens(r.Context(), userID, "user.delete", time.Now()); err != nil {
		h.Logger.Warn("delete user: invalidate tokens", "user", userID, "err", err)
	}
	if err := h.DB.DeleteUser(ctx, userID); err != nil {
		h.fail(w, "delete user", err)
		return
	}
	h.auditUser(ctx, "warn", "user.delete", userID, "deleted user "+userID)
	w.WriteHeader(http.StatusNoContent)
}

// UpdatePassword (admin path) skips the current-password check.
func (h *UsersHandler) UpdatePassword(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeStrict(r.Body, &body); err != nil || body.Password == "" {
		writeErr(w, http.StatusBadRequest, badBody(err, "password required"))
		return
	}
	userID := chi.URLParam(r, "id")
	if !requireGrantOverUser(w, r, h.DB, userID) {
		return
	}
	hash, err := auth.HashPassword(body.Password, 0)
	if err != nil {
		h.fail(w, "hash", err)
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	if err := h.DB.UpdateUserPassword(ctx, userID, hash); err != nil {
		h.fail(w, "update password", err)
		return
	}
	// Password change kills all existing sessions — anyone who
	// stole/borrowed the user's token before the rotation must lose
	// access immediately. The user themselves will be bounced to
	// /login on next request, which is exactly the expected UX.
	if err := h.DB.InvalidateUserTokens(r.Context(), userID, "user.password.change", time.Now()); err != nil {
		h.Logger.Warn("update password: invalidate tokens", "user", userID, "err", err)
	}
	h.auditUser(ctx, "warn", "user.password_reset", userID, "admin reset password for user "+userID)
	w.WriteHeader(http.StatusNoContent)
}

// UpdateProfile lets the current user edit their own first/last/email.
func (h *UsersHandler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req updateUserRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	// Profile edits MUST NOT touch role or active flag — those are
	// admin-only fields. Strip them defensively so a forged body can't
	// privilege-escalate via this route.
	req.RoleID = nil
	req.IsActive = nil
	ctx, cancel := usersCtx(r)
	defer cancel()
	if err := h.DB.UpdateUser(ctx, claims.UserID, db.UpdateUserInput{
		FirstName: req.FirstName, LastName: req.LastName, Email: req.Email,
	}); err != nil {
		if db.IsUniqueViolation(err) {
			writeErr(w, http.StatusConflict, "another user has that email")
			return
		}
		h.fail(w, "update profile", err)
		return
	}
	h.auditUser(ctx, "info", "user.profile", claims.UserID, "updated own profile"+describeUserUpdate(req))
	w.WriteHeader(http.StatusNoContent)
}

// UpdateMyPassword requires the current password to verify before
// overwriting.
func (h *UsersHandler) UpdateMyPassword(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var body struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := decodeStrict(r.Body, &body); err != nil ||
		body.CurrentPassword == "" || len(body.NewPassword) < 8 {
		writeErr(w, http.StatusBadRequest, badBody(err, "currentPassword and newPassword (>=8 chars) required"))
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	u, err := h.DB.FindUserByID(ctx, claims.UserID)
	if err != nil {
		h.fail(w, "load user", err)
		return
	}
	if err := auth.VerifyPassword(u.Password, body.CurrentPassword); err != nil {
		writeErr(w, http.StatusForbidden, "current password incorrect")
		return
	}
	hash, err := auth.HashPassword(body.NewPassword, 0)
	if err != nil {
		h.fail(w, "hash", err)
		return
	}
	if err := h.DB.UpdateUserPassword(ctx, claims.UserID, hash); err != nil {
		h.fail(w, "update", err)
		return
	}
	// Belt-and-braces: a self-service password change kills every
	// existing token for this user. The browser session that just
	// changed the password will get bounced to /login on its next
	// request — that's the expected UX for "I just rotated my
	// credential, log me out everywhere." Without this call, the
	// stolen-token attack vector survives a self-service rotation:
	// the original session keeps the old JWT, which is still
	// signature-valid until natural expiry.
	if err := h.DB.InvalidateUserTokens(r.Context(), claims.UserID, "user.password.change.self", time.Now()); err != nil {
		h.Logger.Warn("update my password: invalidate tokens", "user", claims.UserID, "err", err)
	}
	h.auditUser(ctx, "info", "user.password_change", claims.UserID, "changed own password")
	w.WriteHeader(http.StatusNoContent)
}

// UpdateMyAvatar accepts a multipart "avatar" file, base64-encodes it,
// and stores it in User.image as a data URL. Cap at 1 MiB so a stray
// 4K JPEG can't fill the SQLite file.
func (h *UsersHandler) UpdateMyAvatar(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "bad form")
		return
	}
	file, _, err := r.FormFile("avatar")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "missing avatar field")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 1<<20))
	if err != nil {
		h.fail(w, "read avatar", err)
		return
	}
	// Sniff the actual content type, don't trust the multipart header.
	// A client claiming Content-Type: image/png while uploading
	// `<script>alert(1)</script>` would otherwise round-trip as a
	// data:image/png URL but render as HTML in any view that ever
	// dropped it into innerHTML or src="" on a permissive browser
	// quirk. http.DetectContentType reads the first 512 bytes.
	mime := http.DetectContentType(data)
	if !isAllowedAvatarMIME(mime) {
		writeErr(w, http.StatusUnsupportedMediaType, "avatar must be PNG, JPEG, GIF, or WEBP")
		return
	}
	dataURL := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
	ctx, cancel := usersCtx(r)
	defer cancel()
	if err := h.DB.UpdateUser(ctx, claims.UserID, db.UpdateUserInput{Image: &dataURL}); err != nil {
		h.fail(w, "update avatar", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// isAllowedAvatarMIME gates the data:URL we mint from the upload.
// Limited to image/* formats every browser handles natively.
// http.DetectContentType returns the MIME with optional charset
// trailer (e.g. "image/png; charset=utf-8" — won't happen for an
// image, but be defensive against future stdlib changes).
func isAllowedAvatarMIME(m string) bool {
	if i := strings.IndexByte(m, ';'); i >= 0 {
		m = m[:i]
	}
	switch strings.TrimSpace(m) {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

// userResponse formats a *db.User into the JSON shape the UI expects.
func userResponse(u *db.User) map[string]any {
	return map[string]any{
		"id":        u.ID,
		"username":  u.Username,
		"email":     u.Email,
		"firstName": nullStr(u.FirstName),
		"lastName":  nullStr(u.LastName),
		"isActive":  u.IsActive,
		"roleId":    nullStr(u.RoleID),
		"image":     nullStr(u.Image),
		"provider":  nullStr(u.Provider),
	}
}

func (h *UsersHandler) fail(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, db.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, db.ErrNotFound, "user"))
	default:
		h.Logger.Error("users handler", "op", op, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}

// describeUserUpdate names the changed fields; email/role/active carry
// their new value because those are the account-takeover levers.
func describeUserUpdate(req updateUserRequest) string {
	var parts []string
	if req.FirstName != nil || req.LastName != nil {
		parts = append(parts, "name")
	}
	if req.Email != nil {
		parts = append(parts, fmt.Sprintf("email=%q", *req.Email))
	}
	if req.RoleID != nil {
		parts = append(parts, fmt.Sprintf("roleId=%q", *req.RoleID))
	}
	if req.IsActive != nil {
		parts = append(parts, fmt.Sprintf("active=%v", *req.IsActive))
	}
	if len(parts) == 0 {
		return ""
	}
	return ": " + strings.Join(parts, " ")
}
