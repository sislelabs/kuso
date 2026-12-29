package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/api/resource"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/config"
	"kuso/server/internal/db"
	"kuso/server/internal/envisolation"
	"kuso/server/internal/kube"
	"kuso/server/internal/podsizes"
)

// SettingsHandler exposes /api/admin/settings/* — admin-only knobs
// persisted to the Setting table. Today: build resource limits +
// concurrency cap. Future toggles land here without a new package.
type SettingsHandler struct {
	DB     *db.DB
	Config *config.Service
	Audit  *audit.Service
	Logger *slog.Logger
	// Network reads node and ingress state for settings/network; nil
	// without a cluster.
	Network *envisolation.Service

	// OnBuildSettingsChange, when non-nil, is invoked after a
	// successful PutBuild. main.go wires it to
	// builds.Service.InvalidateSettingsCache so the next build picks
	// up the new memory/concurrency knobs immediately instead of
	// waiting for the 30s in-process cache to expire. Without this,
	// an admin who raises a too-low memory limit watches the next
	// 10 builds OOM with the old value.
	OnBuildSettingsChange func()
}

// Mount wires the routes. Read is gated on settings-read perms,
// write requires settings-admin (the kuso-admins group).
func (h *SettingsHandler) Mount(r chi.Router) {
	r.Get("/api/admin/settings/build", h.GetBuild)
	r.Put("/api/admin/settings/build", h.PutBuild)
	r.Get("/api/admin/settings/session", h.GetSession)
	r.Put("/api/admin/settings/session", h.PutSession)
	r.Get("/api/admin/settings/network", h.GetNetwork)
	r.Put("/api/admin/settings/network", h.PutNetwork)
	r.Get("/api/admin/settings/production-access", h.GetProductionAccess)
	r.Put("/api/admin/settings/production-access", h.PutProductionAccess)
	r.Get(restoreTestsPath, h.GetRestoreTests)
	r.Put(restoreTestsPath, h.PutRestoreTests)
	r.Get("/api/admin/settings/auth", h.GetAuth)
	r.Put("/api/admin/settings/auth", h.PutAuth)
}

// maxSessionTTLSeconds bounds the configurable session lifetime at
// 1 year. Anything longer is effectively "never expire", which has its
// own explicit toggle — capping the numeric field keeps a fat-fingered
// value from minting a de-facto permanent token by accident.
const maxSessionTTLSeconds = 365 * 24 * 60 * 60

// GetSession returns the live session-lifetime view (defaults +
// overrides): how long a dashboard login stays valid, and whether
// expiry is disabled entirely.
func (h *SettingsHandler) GetSession(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := h.DB.GetSessionSettings(ctx)
	if err != nil {
		h.Logger.Error("settings: get session", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PutSession validates + persists the session-lifetime knobs. Takes
// effect on the next login (existing tokens keep their original expiry).
func (h *SettingsHandler) PutSession(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var in db.SessionSettings
	if err := decodeStrict(r.Body, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	// When expiry is on, the TTL must be a sane positive bounded value.
	// (When NeverExpire is true the TTL is ignored, so we don't reject
	// a stale/zero value in that case.)
	if !in.NeverExpire {
		if in.TTLSeconds < 60 {
			writeErr(w, http.StatusBadRequest, "ttlSeconds must be at least 60 (or enable neverExpire)")
			return
		}
		if in.TTLSeconds > maxSessionTTLSeconds {
			writeErr(w, http.StatusBadRequest, "ttlSeconds capped at 1 year — enable neverExpire for longer")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	updatedBy := ""
	if claims, ok := auth.ClaimsFromContext(ctx); ok && claims != nil {
		updatedBy = claims.Username
	}
	if err := h.DB.SetSessionSettings(ctx, in, updatedBy); err != nil {
		h.Logger.Error("settings: put session", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   "settings.session",
		Resource: "setting/session",
		Message:  fmt.Sprintf("session ttlSeconds=%d neverExpire=%v", in.TTLSeconds, in.NeverExpire),
	})
	writeJSON(w, http.StatusOK, in)
}

// GetBuild returns the live merged view (defaults + overrides).
func (h *SettingsHandler) GetBuild(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	out, err := h.DB.GetBuildSettings(ctx)
	if err != nil {
		h.Logger.Error("settings: get build", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// buildSettingsPatch is the PutBuild body. Every field is optional: an
// omitted one keeps its current value. A full-struct decode made any save
// pin maxConcurrent to the default 1 (overriding the adaptive cap) and
// blank the registry override when the form didn't send it.
type buildSettingsPatch struct {
	MaxConcurrent      *int    `json:"maxConcurrent"`
	MemoryLimit        *string `json:"memoryLimit"`
	MemoryRequest      *string `json:"memoryRequest"`
	CPULimit           *string `json:"cpuLimit"`
	CPURequest         *string `json:"cpuRequest"`
	RegistryAuthSecret *string `json:"registryAuthSecret"`
	RegistryHost       *string `json:"registryHost"`
	// MaxConcurrentSet is read-only (GET echoes it). Accepted so a client
	// that PUTs back what it read isn't refused; it is never applied.
	MaxConcurrentSet *bool `json:"maxConcurrentSet"`
}

func (p buildSettingsPatch) apply(in *db.BuildSettings) {
	if p.MaxConcurrent != nil {
		in.MaxConcurrent = *p.MaxConcurrent
		in.MaxConcurrentSet = true
	}
	for _, f := range []struct {
		src *string
		dst *string
	}{
		{p.MemoryLimit, &in.MemoryLimit},
		{p.MemoryRequest, &in.MemoryRequest},
		{p.CPULimit, &in.CPULimit},
		{p.CPURequest, &in.CPURequest},
		{p.RegistryAuthSecret, &in.RegistryAuthSecret},
		{p.RegistryHost, &in.RegistryHost},
	} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
}

func buildResources(b db.BuildSettings) map[string]any {
	return podsizes.Resources(db.PodSize{
		CPURequest: b.CPURequest, CPULimit: b.CPULimit, MemoryRequest: b.MemoryRequest, MemoryLimit: b.MemoryLimit,
	})
}

// PutBuild validates + writes the new values. Quantity strings must
// parse via resource.ParseQuantity so a typo here doesn't break
// every future build with a kube-apiserver validation error.
func (h *SettingsHandler) PutBuild(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var patch buildSettingsPatch
	if err := decodeStrict(r.Body, &patch); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	cur, err := h.DB.GetBuildSettings(r.Context())
	if err != nil {
		h.Logger.Error("settings: put build: read current", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	in := cur
	patch.apply(&in)
	// Validate concurrency cap. 0 disables the cap which is risky
	// on a small box but legitimate on a beefy one — accept and
	// document in the UI.
	if in.MaxConcurrent < 0 {
		writeErr(w, http.StatusBadRequest, "maxConcurrent must be >= 0")
		return
	}
	if in.MaxConcurrent > 32 {
		writeErr(w, http.StatusBadRequest, "maxConcurrent capped at 32 — open an issue if you need more")
		return
	}
	for name, q := range map[string]string{
		"memoryLimit":   in.MemoryLimit,
		"memoryRequest": in.MemoryRequest,
		"cpuLimit":      in.CPULimit,
		"cpuRequest":    in.CPURequest,
	} {
		if q == "" {
			continue
		}
		if _, err := resource.ParseQuantity(q); err != nil {
			writeErr(w, http.StatusBadRequest, name+": invalid quantity ("+err.Error()+")")
			return
		}
	}
	// Settings saved before this check stay editable.
	stored, next := buildResources(cur), buildResources(in)
	if err := kube.CheckResources(next); err != nil && (kube.CheckResources(stored) == nil || !reflect.DeepEqual(stored, next)) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	updatedBy := ""
	if claims, ok := auth.ClaimsFromContext(ctx); ok && claims != nil {
		updatedBy = claims.Username
	}
	if err := h.DB.SetBuildSettings(ctx, in, updatedBy); err != nil {
		h.Logger.Error("settings: put build", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if h.OnBuildSettingsChange != nil {
		h.OnBuildSettingsChange()
	}
	// Every field is non-secret (registryAuthSecret is a Secret NAME).
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "info",
		Action:   "settings.build",
		Resource: "setting/build",
		Message: fmt.Sprintf("build maxConcurrent=%d memory=%s/%s cpu=%s/%s registryHost=%q registryAuthSecret=%q",
			in.MaxConcurrent, in.MemoryRequest, in.MemoryLimit, in.CPURequest, in.CPULimit, in.RegistryHost, in.RegistryAuthSecret),
	})
	writeJSON(w, http.StatusOK, in)
}
