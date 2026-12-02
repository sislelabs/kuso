package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/secrets"
)

// SecretsHandler exposes per-service secret routes.
//
// Mutations (Set / Unset) audit-log the *key* but never the value.
// Reads (List) are not logged — they're high-frequency and only
// return key names, which the writer already saw.
type SecretsHandler struct {
	Svc    *secrets.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
}

// Mount registers the secret routes onto the given chi router.
func (h *SecretsHandler) Mount(r chi.Router) {
	r.Get("/api/projects/{project}/services/{service}/secrets", h.List)
	r.Post("/api/projects/{project}/services/{service}/secrets", h.Set)
	r.Delete("/api/projects/{project}/services/{service}/secrets/{key}", h.Unset)
}

func secretsCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// List returns the keys of the scoped Secret. Values are NEVER returned —
// only key listings, matching the TS contract.
func (h *SecretsHandler) List(w http.ResponseWriter, r *http.Request) {
	env := r.URL.Query().Get("env")
	ctx, cancel := secretsCtx(r)
	defer cancel()
	if !requireEnvScope(ctx, w, chi.URLParam(r, "project"), func(ctx context.Context) ([]string, error) {
		return h.Svc.ScopeTargets(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "service"), env, "")
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	keys, err := h.Svc.ListKeys(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "service"), env)
	if err != nil {
		h.fail(w, "list secrets", err)
		return
	}
	if keys == nil {
		keys = []string{}
	}
	envOut := any(env)
	if env == "" {
		envOut = nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys, "env": envOut})
}

// setSecretRequest is the body of POST .../secrets.
type setSecretRequest struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Env   string `json:"env,omitempty"`
	// Force=true bypasses the shadow check that warns when this
	// service-scoped value would override a project-shared value of
	// the same key. The override itself is usually intentional, but
	// requiring the user to opt in prevents accidentally diverging
	// values. CLI maps this to --force.
	Force bool `json:"force,omitempty"`
}

// Set upserts a single (key, value) into the scoped Secret. The key is
// required; value may be empty (legitimate use case: "I want this key
// present but blank").
func (h *SecretsHandler) Set(w http.ResponseWriter, r *http.Request) {
	var req setSecretRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := secretsCtx(r)
	defer cancel()
	if !requireEnvScope(ctx, w, chi.URLParam(r, "project"), func(ctx context.Context) ([]string, error) {
		return h.Svc.ScopeTargets(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "service"), req.Env, req.Key)
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	// The Secret is mounted with envFrom, so its keys are env vars.
	if refuseExecUnlessAdmin(ctx, w, h.DB, project, projects.ExecSecretValueFields(req.Key, req.Value)) {
		return
	}
	if err := h.Svc.SetKeyOpts(ctx, project, service, req.Env, req.Key, req.Value, secrets.SetOptions{Force: req.Force}); err != nil {
		h.fail(w, "set secret", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "secret.set",
			Pipeline: project,
			App:      service,
			Resource: "secret",
			Message:  fmt.Sprintf("set key=%q env=%q (value redacted)", req.Key, req.Env),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// Unset removes a single key from the scoped Secret. Returns 404 when
// the key wasn't present.
func (h *SecretsHandler) Unset(w http.ResponseWriter, r *http.Request) {
	env := r.URL.Query().Get("env")
	ctx, cancel := secretsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	key := chi.URLParam(r, "key")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.Svc.UnsetKey(ctx, project, service, env, key); err != nil {
		h.fail(w, "unset secret", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "secret.unset",
			Pipeline: project,
			App:      service,
			Resource: "secret",
			Message:  fmt.Sprintf("unset key=%q env=%q", key, env),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *SecretsHandler) fail(w http.ResponseWriter, op string, err error) {
	if shadow := secrets.AsShadowed(err); shadow != nil {
		// 409 + structured body so the CLI can render a helpful
		// "this will override project-shared X; pass --force to
		// proceed" message instead of just "conflict".
		writeErrExtra(w, http.StatusConflict, err.Error(), "shadowed", map[string]any{
			"key":   shadow.Key,
			"scope": shadow.Scope,
		})
		return
	}
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, secrets.ErrNotFound, "secret"))
	case errors.Is(err, secrets.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, kube.ErrServiceRenamed):
		writeErr(w, http.StatusConflict, kube.ErrServiceRenamed.Error())
	case errors.Is(err, projects.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, kube.ErrProjectDeleting):
		writeErr(w, http.StatusConflict, kube.ErrProjectDeleting.Error())
	default:
		h.Logger.Error("secrets handler", "op", op, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}
