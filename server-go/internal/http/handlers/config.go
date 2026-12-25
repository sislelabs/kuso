package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	"kuso/server/internal/kube"
	"kuso/server/internal/podsizes"
	"kuso/server/internal/projects"
)

// ConfigHandler exposes /api/config/* routes.
type ConfigHandler struct {
	Cfg    *config.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
}

// Mount registers the config routes. Reads (banner, listings, the
// cached Kuso CR view) are fine for any authenticated user — the UI
// reads these on every page. Mutations (UpdateSettings,
// CreatePodSize/UpdatePodSize/DeletePodSize, DeleteRunpack) gate on
// settings:admin via a chi.Group middleware so a future addition
// can't accidentally bypass the check (the bug class that produced
// the BackupsHandler / NotificationsHandler / ConfigHandler
// regressions).
func (h *ConfigHandler) Mount(r chi.Router) {
	r.Get("/api/config", h.GetSettings)
	r.Get("/api/config/banner", h.Banner)
	r.Get("/api/config/domain", h.Domain)
	r.Get("/api/config/registry", h.Registry)
	r.Get("/api/config/clusterissuer", h.ClusterIssuer)
	r.Get("/api/config/runpacks", h.ListRunpacks)
	r.Get("/api/config/podsizes", h.ListPodSizes)
	r.Get("/api/config/default-podsize", h.GetDefaultPodSize)
	r.Get("/api/config/templates", h.Templates)
	r.Get("/api/config/exec-env-names", h.ExecEnvNames)
	r.Group(func(r chi.Router) {
		r.Use(AdminOnly)
		r.Post("/api/config", h.UpdateSettings)
		r.Delete("/api/config/runpacks/{id}", h.DeleteRunpack)
		r.Post("/api/config/podsizes", h.CreatePodSize)
		r.Put("/api/config/podsizes/{id}", h.UpdatePodSize)
		r.Delete("/api/config/podsizes/{id}", h.DeletePodSize)
		r.Put("/api/config/default-podsize", h.SetDefaultPodSize)
	})
}

func cfgCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// callerIsSettingsAdmin reports whether the request carries settings:admin.
// The raw Kuso CR spec can hold registry credentials and the OAuth2
// client secret, so non-admins only ever see an allowlisted slice of it.
func callerIsSettingsAdmin(r *http.Request) bool {
	claims, ok := auth.ClaimsFromContext(r.Context())
	return ok && auth.Has(claims.Permissions, auth.PermSettingsAdmin)
}

// GetSettings returns the cached Kuso CR spec, or {} when admin disabled
// or the caller isn't a settings admin.
func (h *ConfigHandler) GetSettings(w http.ResponseWriter, r *http.Request) {
	if h.Cfg.Features().AdminDisabled || !callerIsSettingsAdmin(r) {
		writeJSON(w, http.StatusOK, map[string]any{"settings": map[string]any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings": h.Cfg.Settings(),
		// Secrets surface intentionally omits values — only echoes the
		// keys the operator-side env defines so the UI knows which
		// integrations are configured.
		"secrets": map[string]any{},
	})
}

// UpdateSettings merges the body's "settings" keys into the Kuso CR spec.
func (h *ConfigHandler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	if h.Cfg.Features().AdminDisabled {
		writeErr(w, http.StatusForbidden, "admin disabled")
		return
	}
	var body struct {
		Settings map[string]any `json:"settings"`
	}
	if err := decodeStrict(r.Body, &body); err != nil || body.Settings == nil {
		// err may be nil here (valid JSON, missing settings key).
		msg := "bad request: settings object required"
		if err != nil {
			msg = "bad request: " + err.Error()
		}
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	ctx, cancel := cfgCtx(r)
	defer cancel()
	if err := h.Cfg.UpdateSettings(ctx, body.Settings); err != nil {
		switch {
		case errors.Is(err, config.ErrAdminDisabled):
			writeErr(w, http.StatusForbidden, "admin disabled")
		case errors.Is(err, config.ErrNotFound):
			writeErr(w, http.StatusNotFound, "kuso CR not found")
		default:
			h.Logger.Error("config: update", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
		}
		return
	}
	auditAccess(r.Context(), h.Audit, "warn", "settings.update", "kuso/settings", "updated instance settings: "+strings.Join(settingKeys(body.Settings), ", "))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// Banner returns the banner config from the CR spec.
// Domain returns the instance's default app domain (KUSO_DOMAIN), the
// base of every auto-assigned service host in a project without its own
// base domain. The UI uses it to show the URL a new service will get.
func (h *ConfigHandler) Domain(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"domain": config.DefaultBaseDomain()})
}

// ExecEnvNames lists the env var names (exact, and by prefix) whose
// change needs the project admin role (projects.IsExecEnvName). Matching
// ignores case.
func (h *ConfigHandler) ExecEnvNames(w http.ResponseWriter, r *http.Request) {
	names, prefixes := projects.ExecEnvNameList()
	writeJSON(w, http.StatusOK, map[string][]string{"names": names, "prefixes": prefixes})
}

func (h *ConfigHandler) Banner(w http.ResponseWriter, r *http.Request) {
	defaultBanner := map[string]any{
		"show": false, "text": "", "bgcolor": "white", "fontcolor": "white",
	}
	if kusoMap, ok := h.Cfg.Settings()["kuso"].(map[string]any); ok {
		if b, ok := kusoMap["banner"].(map[string]any); ok {
			writeJSON(w, http.StatusOK, b)
			return
		}
	}
	writeJSON(w, http.StatusOK, defaultBanner)
}

// Registry returns the registry config from the CR spec.
func (h *ConfigHandler) Registry(w http.ResponseWriter, r *http.Request) {
	if reg, ok := h.Cfg.Settings()["registry"].(map[string]any); ok {
		if callerIsSettingsAdmin(r) {
			writeJSON(w, http.StatusOK, reg)
			return
		}
		public := map[string]any{"enabled": false}
		for _, k := range []string{"enabled", "host"} {
			if v, ok := reg[k]; ok {
				public[k] = v
			}
		}
		writeJSON(w, http.StatusOK, public)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
}

// ClusterIssuer returns the configured cluster issuer name.
func (h *ConfigHandler) ClusterIssuer(w http.ResponseWriter, _ *http.Request) {
	issuer := "letsencrypt-prod"
	if v, ok := h.Cfg.Settings()["clusterissuer"].(string); ok && v != "" {
		issuer = v
	}
	writeJSON(w, http.StatusOK, map[string]string{"clusterissuer": issuer})
}

// Templates returns the templates catalog config from the CR spec.
func (h *ConfigHandler) Templates(w http.ResponseWriter, _ *http.Request) {
	out := map[string]any{"catalogs": []any{}}
	if t, ok := h.Cfg.Settings()["templates"].(map[string]any); ok {
		if c, ok := t["catalogs"]; ok {
			out["catalogs"] = c
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ListRunpacks returns every Runpack with phases joined.
func (h *ConfigHandler) ListRunpacks(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cfgCtx(r)
	defer cancel()
	out, err := h.DB.ListRunpacks(ctx)
	if err != nil {
		h.Logger.Error("list runpacks", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// DeleteRunpack removes a runpack + its phase rows.
func (h *ConfigHandler) DeleteRunpack(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cfgCtx(r)
	defer cancel()
	if err := h.DB.DeleteRunpack(ctx, chi.URLParam(r, "id")); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "runpack not found")
			return
		}
		h.Logger.Error("delete runpack", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	auditAccess(r.Context(), h.Audit, "warn", "runpack.delete", "runpack/"+chi.URLParam(r, "id"), "deleted runpack")
	w.WriteHeader(http.StatusNoContent)
}

// ListPodSizes returns every PodSize.
func (h *ConfigHandler) ListPodSizes(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cfgCtx(r)
	defer cancel()
	out, err := h.DB.ListPodSizes(ctx)
	if err != nil {
		h.Logger.Error("list pod sizes", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// CreatePodSize inserts a new PodSize.
func (h *ConfigHandler) CreatePodSize(w http.ResponseWriter, r *http.Request) {
	var p db.PodSize
	if err := decodeStrict(r.Body, &p); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if p.ID == "" {
		id, err := randomID()
		if err != nil {
			h.Logger.Error("create pod size: id", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
			return
		}
		p.ID = id
	}
	if err := kube.CheckResources(podsizes.Resources(p)); err != nil {
		writeErr(w, http.StatusBadRequest, "pod size "+p.Name+": "+err.Error())
		return
	}
	ctx, cancel := cfgCtx(r)
	defer cancel()
	if err := h.DB.CreatePodSize(ctx, &p); err != nil {
		h.Logger.Error("create pod size", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	auditAccess(r.Context(), h.Audit, "warn", "podsize.create", "podsize/"+p.ID, "created pod size "+p.Name)
	writeJSON(w, http.StatusCreated, p)
}

// UpdatePodSize replaces the named PodSize columns.
func (h *ConfigHandler) UpdatePodSize(w http.ResponseWriter, r *http.Request) {
	var p db.PodSize
	if err := decodeStrict(r.Body, &p); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	p.ID = chi.URLParam(r, "id")
	if err := kube.CheckResources(podsizes.Resources(p)); err != nil {
		writeErr(w, http.StatusBadRequest, "pod size "+p.Name+": "+err.Error())
		return
	}
	ctx, cancel := cfgCtx(r)
	defer cancel()
	if err := h.DB.UpdatePodSize(ctx, &p); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "pod size not found")
			return
		}
		h.Logger.Error("update pod size", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	auditAccess(r.Context(), h.Audit, "warn", "podsize.update", "podsize/"+p.ID, "updated pod size "+p.Name)
	writeJSON(w, http.StatusOK, p)
}

// DeletePodSize removes a PodSize.
func (h *ConfigHandler) DeletePodSize(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cfgCtx(r)
	defer cancel()
	if err := h.DB.DeletePodSize(ctx, chi.URLParam(r, "id")); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "pod size not found")
			return
		}
		h.Logger.Error("delete pod size", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	auditAccess(r.Context(), h.Audit, "warn", "podsize.delete", "podsize/"+chi.URLParam(r, "id"), "deleted pod size")
	w.WriteHeader(http.StatusNoContent)
}

// randomID returns a fresh hex-encoded 128-bit identifier or the
// CSPRNG error. Callers must propagate; an empty id silently
// inserted would collide on UNIQUE or overwrite the previous row.
func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("randomID: crypto/rand: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

type defaultPodSizeBody struct {
	Name string `json:"name"`
}

// GetDefaultPodSize returns the preset new services are sized with
// ("none" = no default).
func (h *ConfigHandler) GetDefaultPodSize(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cfgCtx(r)
	defer cancel()
	name, err := podsizes.DefaultName(ctx, h.DB)
	if err != nil {
		h.Logger.Error("get default pod size", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, defaultPodSizeBody{Name: name})
}

// SetDefaultPodSize sets the preset new services are sized with. Existing
// services are not changed.
func (h *ConfigHandler) SetDefaultPodSize(w http.ResponseWriter, r *http.Request) {
	var body defaultPodSizeBody
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if body.Name == "" {
		writeErr(w, http.StatusBadRequest, "name is required (a preset name, or \"none\")")
		return
	}
	ctx, cancel := cfgCtx(r)
	defer cancel()
	if err := podsizes.SetDefault(ctx, h.DB, body.Name, auth.ActorName(r.Context())); err != nil {
		if errors.Is(err, podsizes.ErrUnknownPreset) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		h.Logger.Error("set default pod size", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	auditAccess(r.Context(), h.Audit, "info", "podsize.default", "podsize/default", "set default pod size to "+body.Name)
	writeJSON(w, http.StatusOK, defaultPodSizeBody{Name: body.Name})
}
