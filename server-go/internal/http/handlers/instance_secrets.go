// Instance-shared secrets handler. Routes:
//   GET    /api/instance-secrets        → key list (no values)
//   PUT    /api/instance-secrets        → upsert {key, value}
//   DELETE /api/instance-secrets/{key}  → remove key
//
// Admin-gated at the router level; the auto-attach into every
// env's envFromSecrets is server-side (no caller perms required
// for the auto-mount to take effect).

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
	"kuso/server/internal/instancesecrets"
)

// Audited: these endpoints write instance-wide credentials (shared
// secret keys and superuser addon DSNs) that every project can end up
// consuming, so the mutations need a durable "who changed what, when".
//
// Only KEY NAMES and ADDON NAMES are recorded — never a secret value and
// never a DSN, which carries a superuser password in its userinfo. Audit
// rows are readable with audit:read, a strictly weaker permission than
// the settings:admin these endpoints require, so a value logged here
// would be a privilege downgrade on the secret itself.
type InstanceSecretsHandler struct {
	Svc    *instancesecrets.Service
	Audit  *audit.Service
	Logger *slog.Logger
}

// auditSecret writes one instance-secret audit row. Severity "warn" —
// instance-wide credential changes are never routine.
func (h *InstanceSecretsHandler) auditSecret(ctx context.Context, action, resource, message string) {
	if h.Audit == nil {
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   action,
		Resource: resource,
		Message:  message,
	})
}

func (h *InstanceSecretsHandler) Mount(r chi.Router) {
	r.Get("/api/instance-secrets", h.List)
	r.Put("/api/instance-secrets", h.Set)
	r.Delete("/api/instance-secrets/{key}", h.Unset)

	// Instance addons sit on top of the same backing Secret. The
	// dedicated routes return parsed connection info so the UI
	// doesn't have to know the INSTANCE_ADDON_<UPPER>_DSN_ADMIN
	// naming convention.
	r.Get("/api/instance-addons", h.ListAddons)
	r.Put("/api/instance-addons", h.RegisterAddon)
	r.Delete("/api/instance-addons/{name}", h.UnregisterAddon)
	// Names-only variant for the AddAddonDialog dropdown. Gated by
	// addons:write (any user who can attach an addon to a project)
	// rather than settings:admin so non-admins can pick from
	// registered shared servers without needing to remember the
	// exact name. No DSN, no host, no port — just the name + kind,
	// which is what the picker needs.
	r.Get("/api/instance-addons/names", h.ListAddonNames)
}

// ListAddons returns every registered instance addon with the host
// + port parsed out of the DSN. Never returns the password.
func (h *InstanceSecretsHandler) ListAddons(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := instanceSecretsCtx(r)
	defer cancel()
	addons, err := h.Svc.ListInstanceAddons(ctx)
	if err != nil {
		h.fail(w, "list instance addons", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"addons": addons})
}

// ListAddonNames is the picker variant of ListAddons. Returns just
// {name, kind} pairs and gates on addons:write so non-admins can
// see what registered shared servers exist while creating an addon.
// Sensitive fields (host, port, user) are dropped at the response
// layer rather than at the service layer so the privileged endpoint
// can keep the same struct.
func (h *InstanceSecretsHandler) ListAddonNames(w http.ResponseWriter, r *http.Request) {
	// Any authenticated user may read this picker. It returns only
	// non-sensitive {name, kind} pairs (no DSN/host/port/password — see
	// the response-layer drop below), and actually attaching one of these
	// to a project is separately gated by the project-scoped addon-create
	// endpoint. Pre-v2 this gated on addons:write, but that's a
	// project-scoped perm no longer present in the JWT, so it would now
	// 403 everyone — wrong for a names-only picker.
	if _, ok := auth.ClaimsFromContext(r.Context()); !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ctx, cancel := instanceSecretsCtx(r)
	defer cancel()
	addons, err := h.Svc.ListInstanceAddons(ctx)
	if err != nil {
		h.fail(w, "list instance addons", err)
		return
	}
	type nameEntry struct {
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	out := make([]nameEntry, 0, len(addons))
	for _, a := range addons {
		out = append(out, nameEntry{Name: a.Name, Kind: a.Kind})
	}
	writeJSON(w, http.StatusOK, map[string]any{"addons": out})
}

type registerInstanceAddonBody struct {
	Name string `json:"name"`
	DSN  string `json:"dsn"`
}

// RegisterAddon stores a superuser DSN for a named instance addon.
// Idempotent — re-registering the same name overwrites the DSN.
func (h *InstanceSecretsHandler) RegisterAddon(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body registerInstanceAddonBody
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := instanceSecretsCtx(r)
	defer cancel()
	if err := h.Svc.RegisterInstanceAddon(ctx, body.Name, body.DSN); err != nil {
		h.fail(w, "register instance addon", err)
		return
	}
	// Name only — body.DSN embeds a superuser password.
	h.auditSecret(ctx, "instance-addon.register", "instance-addon",
		fmt.Sprintf("registered instance addon %q (DSN not recorded)", body.Name))
	w.WriteHeader(http.StatusNoContent)
}

// UnregisterAddon removes an instance-addon registration. Doesn't
// touch any project's KusoAddon CR — the caller is responsible for
// preflighting.
func (h *InstanceSecretsHandler) UnregisterAddon(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := instanceSecretsCtx(r)
	defer cancel()
	name := chi.URLParam(r, "name")
	if err := h.Svc.UnregisterInstanceAddon(ctx, name); err != nil {
		h.fail(w, "unregister instance addon", err)
		return
	}
	h.auditSecret(ctx, "instance-addon.unregister", "instance-addon",
		fmt.Sprintf("unregistered instance addon %q", name))
	w.WriteHeader(http.StatusNoContent)
}

func instanceSecretsCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

func (h *InstanceSecretsHandler) List(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := instanceSecretsCtx(r)
	defer cancel()
	keys, err := h.Svc.ListKeys(ctx)
	if err != nil {
		h.fail(w, "list instance secrets", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

type setInstanceSecretBody struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// CLIs up to v0.42 send the flag of the project secret here too.
	Force ignored `json:"force"`
}

func (h *InstanceSecretsHandler) Set(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var body setInstanceSecretBody
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if body.Key == "" {
		writeErr(w, http.StatusBadRequest, "key required")
		return
	}
	ctx, cancel := instanceSecretsCtx(r)
	defer cancel()
	if err := h.Svc.SetKey(ctx, body.Key, body.Value); err != nil {
		h.fail(w, "set instance secret", err)
		return
	}
	// Key name only — body.Value is the secret itself.
	h.auditSecret(ctx, "instance-secret.set", "instance-secret",
		fmt.Sprintf("set instance secret key %q (value not recorded)", body.Key))
	w.WriteHeader(http.StatusNoContent)
}

func (h *InstanceSecretsHandler) Unset(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := instanceSecretsCtx(r)
	defer cancel()
	key := chi.URLParam(r, "key")
	if err := h.Svc.UnsetKey(ctx, key); err != nil {
		h.fail(w, "unset instance secret", err)
		return
	}
	h.auditSecret(ctx, "instance-secret.unset", "instance-secret",
		fmt.Sprintf("unset instance secret key %q", key))
	w.WriteHeader(http.StatusNoContent)
}

func (h *InstanceSecretsHandler) fail(w http.ResponseWriter, op string, err error) {
	if errors.Is(err, instancesecrets.ErrInvalid) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h.Logger.Error("instance secrets handler", "op", op, "err", err)
	if writeTimedOut(w, err) {
		return
	}
	writeErr(w, http.StatusInternalServerError, "internal")
}
