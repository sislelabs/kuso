package handlers

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/config"
	"kuso/server/internal/db"
)

const localLoginDisabledKey = "auth.localLoginDisabled"

const localLoginOffMsg = "password login is disabled on this instance; sign in through the configured provider"

// forceLocalLogin is the break-glass path: it reopens password login
// whatever the setting says.
func forceLocalLogin() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("KUSO_FORCE_LOCAL_LOGIN")))
	return v == "true" || v == "1"
}

func oauthConfigured(cfg *config.Service) bool {
	if cfg == nil {
		return false
	}
	f := cfg.Features()
	return f.GithubAuth || f.OAuth2Auth
}

// localLoginAllowed reports whether password logins are open. The setting
// counts only while a provider is configured, so removing the provider
// can't lock everyone out.
func localLoginAllowed(ctx context.Context, d *db.DB, cfg *config.Service) (bool, error) {
	if d == nil || forceLocalLogin() || !oauthConfigured(cfg) {
		return true, nil
	}
	v, err := d.GetSetting(ctx, localLoginDisabledKey)
	if err != nil {
		return false, err
	}
	return v != "true", nil
}

// requireLocalLogin writes the refusal and returns false when password
// logins are closed.
func requireLocalLogin(ctx context.Context, w http.ResponseWriter, d *db.DB, cfg *config.Service) bool {
	ok, err := localLoginAllowed(ctx, d, cfg)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "login is temporarily unavailable")
		return false
	}
	if !ok {
		writeErrCode(w, http.StatusForbidden, localLoginOffMsg, "local_login_disabled")
		return false
	}
	return true
}

type authSettings struct {
	LocalLoginDisabled bool `json:"localLoginDisabled"`
	// The rest is read-only.
	OAuthConfigured bool `json:"oauthConfigured"`
	ForcedOn        bool `json:"forcedOn"`
}

func (h *SettingsHandler) authSettings(ctx context.Context) (authSettings, error) {
	v, err := h.DB.GetSetting(ctx, localLoginDisabledKey)
	return authSettings{LocalLoginDisabled: v == "true", OAuthConfigured: oauthConfigured(h.Config), ForcedOn: forceLocalLogin()}, err
}

// GetAuth is GET /api/admin/settings/auth.
func (h *SettingsHandler) GetAuth(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := h.authSettings(ctx)
	if err != nil {
		h.Logger.Error("settings: get auth", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PutAuth is PUT /api/admin/settings/auth. Closing password login takes a
// session that came through the provider: that is the proof it works and
// that an admin can still get in.
func (h *SettingsHandler) PutAuth(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in struct {
		LocalLoginDisabled *bool `json:"localLoginDisabled"`
	}
	if err := decodeStrict(r.Body, &in); err != nil || in.LocalLoginDisabled == nil {
		writeErr(w, http.StatusBadRequest, badBody(err, `body must be {"localLoginDisabled": true|false}`))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if *in.LocalLoginDisabled {
		if !oauthConfigured(h.Config) {
			writeErr(w, http.StatusConflict, "no GitHub or OAuth2 login is configured; turning password login off would lock everyone out")
			return
		}
		if c, ok := auth.ClaimsFromContext(ctx); !ok || c.Strategy != "oauth2" {
			writeErr(w, http.StatusConflict, "sign in to the dashboard through GitHub or OAuth2 as an instance admin first, then turn password login off from that session")
			return
		}
	}
	value := "false"
	if *in.LocalLoginDisabled {
		value = "true"
	}
	if err := h.DB.SetSetting(ctx, localLoginDisabledKey, value, auth.ActorName(ctx)); err != nil {
		h.Logger.Error("settings: put auth", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   "settings.auth",
		Resource: "setting/auth",
		Message:  fmt.Sprintf("password login disabled: %t", *in.LocalLoginDisabled),
	})
	out, err := h.authSettings(ctx)
	if err != nil {
		h.Logger.Error("settings: get auth", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
