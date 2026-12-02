package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/config"
	"kuso/server/internal/db"
)

// Guesses at a code, or at the password on the routes that change the
// second factor, per account.
const (
	totpAttempts = 10
	totpWindow   = 5 * time.Minute
)

// checkSecondFactor verifies code (an authenticator or a recovery code)
// against the account's confirmed second factor and spends it.
func checkSecondFactor(ctx context.Context, d *db.DB, userID string, t *db.UserTOTP, code string, now time.Time) (ok, recovery bool, err error) {
	if step, valid := auth.VerifyTOTP(t.Secret, code, now, t.LastStep); valid {
		ok, err = d.UseTOTPStep(ctx, userID, step)
		return ok, false, err
	}
	ok, err = d.UseRecoveryCode(ctx, userID, auth.HashRecoveryCode(code))
	return ok, ok, err
}

type totpStatus struct {
	Enabled       bool `json:"enabled"`
	RecoveryCodes int  `json:"recoveryCodes"`
	// HasPassword is false for accounts that only sign in through a
	// provider, which have nothing to protect here.
	HasPassword bool `json:"hasPassword"`
}

// totpAccount loads the caller's account for the self-service routes. The
// second factor is nil when there is none.
func (h *UsersHandler) totpAccount(ctx context.Context, w http.ResponseWriter) (*db.User, *db.UserTOTP, bool) {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return nil, nil, false
	}
	u, err := h.DB.FindUserByID(ctx, claims.UserID)
	if err != nil {
		h.fail(w, "load user", err)
		return nil, nil, false
	}
	t, err := h.DB.GetUserTOTP(ctx, u.ID)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		h.fail(w, "load two-factor", err)
		return nil, nil, false
	}
	return u, t, true
}

func (h *UsersHandler) totpLimit(ctx context.Context, w http.ResponseWriter, userID string) bool {
	if ok, retry := allowIn(ctx, "totp-manage:"+userID, totpAttempts, totpWindow); !ok {
		writeTooMany(w, retry)
		return false
	}
	return true
}

func (h *UsersHandler) totpPassword(w http.ResponseWriter, u *db.User, password string) bool {
	if err := auth.VerifyPassword(u.Password, password); err != nil {
		writeErr(w, http.StatusForbidden, "current password incorrect")
		return false
	}
	return true
}

// totpCode spends a code of the caller's confirmed second factor.
func (h *UsersHandler) totpCode(ctx context.Context, w http.ResponseWriter, userID string, t *db.UserTOTP, code string) bool {
	if t == nil || !t.Confirmed {
		writeErr(w, http.StatusConflict, "two-factor is not enabled")
		return false
	}
	ok, _, err := checkSecondFactor(ctx, h.DB, userID, t, code, time.Now())
	if err != nil {
		h.fail(w, "check code", err)
		return false
	}
	if !ok {
		writeErr(w, http.StatusForbidden, "code incorrect or already used")
		return false
	}
	return true
}

// TOTPStatus is GET /api/users/profile/totp.
func (h *UsersHandler) TOTPStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := usersCtx(r)
	defer cancel()
	u, t, ok := h.totpAccount(ctx, w)
	if !ok {
		return
	}
	out := totpStatus{HasPassword: !auth.IsStubPasswordHash(u.Password)}
	if t != nil && t.Confirmed {
		out.Enabled, out.RecoveryCodes = true, t.RecoveryCodes
	}
	writeJSON(w, http.StatusOK, out)
}

// TOTPEnroll is POST /api/users/profile/totp/enroll: a new secret that
// does nothing until TOTPConfirm.
func (h *UsersHandler) TOTPEnroll(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Password == "" {
		writeErr(w, http.StatusBadRequest, "password required")
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	u, _, ok := h.totpAccount(ctx, w)
	if !ok || !h.totpLimit(ctx, w, u.ID) || !h.totpPassword(w, u, body.Password) {
		return
	}
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		h.fail(w, "totp secret", err)
		return
	}
	if err := h.DB.SetPendingTOTP(ctx, u.ID, secret); errors.Is(err, db.ErrTOTPEnabled) {
		writeErr(w, http.StatusConflict, "two-factor is already enabled; disable it first")
		return
	} else if err != nil {
		h.fail(w, "enroll", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{
		"secret": secret,
		"uri":    auth.TOTPURI(config.DefaultBaseDomain(), u.Username, secret),
	})
}

// TOTPConfirm is POST /api/users/profile/totp/confirm: proves the
// authenticator works, turns the factor on and returns recovery codes.
func (h *UsersHandler) TOTPConfirm(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Code == "" {
		writeErr(w, http.StatusBadRequest, "code required")
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	u, t, ok := h.totpAccount(ctx, w)
	if !ok || !h.totpLimit(ctx, w, u.ID) {
		return
	}
	if t == nil || t.Confirmed {
		writeErr(w, http.StatusConflict, "no two-factor enrolment is waiting for a code")
		return
	}
	step, valid := auth.VerifyTOTP(t.Secret, body.Code, time.Now(), 0)
	if !valid {
		writeErr(w, http.StatusForbidden, "code incorrect; check the clock on your device")
		return
	}
	codes, hashes, err := newRecoveryCodes()
	if err != nil {
		h.fail(w, "recovery codes", err)
		return
	}
	if err := h.DB.ConfirmTOTP(ctx, u.ID, t.Secret, step, hashes); errors.Is(err, db.ErrNotFound) {
		writeErr(w, http.StatusConflict, "the enrolment changed; start again")
		return
	} else if err != nil {
		h.fail(w, "confirm", err)
		return
	}
	h.auditUser(ctx, "warn", "user.totp.enable", u.ID, "enabled two-factor login")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string][]string{"recoveryCodes": codes})
}

// TOTPRecoveryCodes is POST /api/users/profile/totp/recovery-codes: new
// codes for a current one; the old ones stop working.
func (h *UsersHandler) TOTPRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Code == "" {
		writeErr(w, http.StatusBadRequest, "code required")
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	u, t, ok := h.totpAccount(ctx, w)
	if !ok || !h.totpLimit(ctx, w, u.ID) || !h.totpCode(ctx, w, u.ID, t, body.Code) {
		return
	}
	codes, hashes, err := newRecoveryCodes()
	if err != nil {
		h.fail(w, "recovery codes", err)
		return
	}
	if err := h.DB.ReplaceRecoveryCodes(ctx, u.ID, hashes); err != nil {
		h.fail(w, "recovery codes", err)
		return
	}
	h.auditUser(ctx, "warn", "user.totp.recovery_codes", u.ID, "replaced two-factor recovery codes")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string][]string{"recoveryCodes": codes})
}

// TOTPDisable is POST /api/users/profile/totp/disable.
func (h *UsersHandler) TOTPDisable(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Password == "" || body.Code == "" {
		writeErr(w, http.StatusBadRequest, "password and code required")
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	u, t, ok := h.totpAccount(ctx, w)
	if !ok || !h.totpLimit(ctx, w, u.ID) || !h.totpPassword(w, u, body.Password) || !h.totpCode(ctx, w, u.ID, t, body.Code) {
		return
	}
	if err := h.DB.DeleteUserTOTP(ctx, u.ID); err != nil {
		h.fail(w, "disable two-factor", err)
		return
	}
	h.auditUser(ctx, "warn", "user.totp.disable", u.ID, "disabled two-factor login")
	w.WriteHeader(http.StatusNoContent)
}

// ResetTOTP is DELETE /api/users/id/{id}/totp: an admin removes the second
// factor of someone who lost it. The password still applies.
func (h *UsersHandler) ResetTOTP(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	userID := chi.URLParam(r, "id")
	// Your own factor goes through disable, which asks for a code.
	if userID == actingUserID(r) {
		writeErr(w, http.StatusForbidden, "forbidden: disable your own two-factor from your profile, with a code or a recovery code")
		return
	}
	if !requireGrantOverUser(w, r, h.DB, userID) {
		return
	}
	ctx, cancel := usersCtx(r)
	defer cancel()
	if err := h.DB.DeleteUserTOTP(ctx, userID); errors.Is(err, db.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "this user has no two-factor login")
		return
	} else if err != nil {
		h.fail(w, "reset two-factor", err)
		return
	}
	h.auditUser(ctx, "warn", "user.totp.reset", userID, "admin reset two-factor for user "+userID)
	w.WriteHeader(http.StatusNoContent)
}

func newRecoveryCodes() (codes, hashes []string, err error) {
	codes, err = auth.NewRecoveryCodes()
	if err != nil {
		return nil, nil, err
	}
	for _, c := range codes {
		hashes = append(hashes, auth.HashRecoveryCode(c))
	}
	return codes, hashes, nil
}

// loginSecondFactor runs the second step of a password login. It answers
// for itself and returns false unless the login may go ahead; passed
// reports whether a second factor was checked.
func (h *AuthHandler) loginSecondFactor(ctx context.Context, w http.ResponseWriter, user *db.User, code string) (ok, passed bool) {
	t, err := h.DB.GetUserTOTP(ctx, user.ID)
	if errors.Is(err, db.ErrNotFound) || (err == nil && !t.Confirmed) {
		return true, false
	}
	if err != nil {
		h.Logger.Error("auth: load two-factor", "err", err, "user", user.ID)
		writeErr(w, http.StatusServiceUnavailable, "login is temporarily unavailable")
		return false, false
	}
	if strings.TrimSpace(code) == "" {
		writeErrCode(w, http.StatusUnauthorized, "two-factor code required", "totp_required")
		return false, false
	}
	if ok, retry := allowIn(ctx, "totp-login:"+user.ID, totpAttempts, totpWindow); !ok {
		writeTooMany(w, retry)
		return false, false
	}
	ok, recovery, err := checkSecondFactor(ctx, h.DB, user.ID, t, code, time.Now())
	if err != nil {
		h.Logger.Error("auth: check two-factor", "err", err, "user", user.ID)
		writeErr(w, http.StatusServiceUnavailable, "login is temporarily unavailable")
		return false, false
	}
	if !ok {
		h.auditLogin(ctx, user.ID, "login.totp_failed", "correct password, wrong two-factor code")
		writeErrCode(w, http.StatusUnauthorized, "two-factor code incorrect or already used", "totp_invalid")
		return false, false
	}
	if recovery {
		h.auditLogin(ctx, user.ID, "login.recovery_code", "signed in with a two-factor recovery code")
	}
	return true, true
}
