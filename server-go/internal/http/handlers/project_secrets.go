// Project-level shared secrets handler. Routes:
//   GET    /api/projects/{project}/shared-secrets        → key list
//   PUT    /api/projects/{project}/shared-secrets        → upsert key
//   DELETE /api/projects/{project}/shared-secrets/{key}  → remove key
//
// The values are write-only; the GET endpoint returns keys only so
// secrets can't leak via screen-share / browser cache. The kuso-server
// pre-populates every new env's envFromSecrets to include
// "<project>-shared" so the keys are auto-mounted as env vars in
// every service container.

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
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/projectsecrets"
	"kuso/server/internal/secrets"
)

type ProjectSecretsHandler struct {
	Svc    *projectsecrets.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
}

func (h *ProjectSecretsHandler) Mount(r chi.Router) {
	r.Get("/api/projects/{project}/shared-secrets", h.List)
	r.Put("/api/projects/{project}/shared-secrets", h.Set)
	r.Delete("/api/projects/{project}/shared-secrets/{key}", h.Unset)
}

func projectSecretsCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

func (h *ProjectSecretsHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectSecretsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	keys, err := h.Svc.ListKeys(ctx, chi.URLParam(r, "project"))
	if err != nil {
		h.fail(w, "list shared secrets", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

type setSharedSecretBody struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Force=true bypasses the shadow check that would otherwise
	// refuse the write when a service-scoped Secret holds the same
	// key. CLI maps this to --force.
	Force bool `json:"force"`
}

func (h *ProjectSecretsHandler) Set(w http.ResponseWriter, r *http.Request) {
	var body setSharedSecretBody
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if body.Key == "" {
		writeErr(w, http.StatusBadRequest, "key required")
		return
	}
	ctx, cancel := projectSecretsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	// Shared keys reach subscribed services as env vars.
	if refuseExecUnlessAdmin(ctx, w, h.DB, chi.URLParam(r, "project"), projects.ExecSecretValueFields(body.Key, body.Value)) {
		return
	}
	res, err := h.Svc.SetKey(ctx, chi.URLParam(r, "project"), body.Key, body.Value, projectsecrets.SetOptions{Force: body.Force})
	if err != nil {
		h.fail(w, "set shared secret", err)
		return
	}
	// 200 with body so the CLI can surface the rollout count and the
	// subscribing services. Previous 204-no-content gave the user no
	// signal that anything happened downstream of the Secret update —
	// leading to the "set the value but pods don't see it" trap that
	// motivated this fix.
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   "sharedsecret.set",
		Pipeline: chi.URLParam(r, "project"),
		Resource: "sharedsecret",
		Message:  fmt.Sprintf("set shared key=%q force=%v (value redacted)", body.Key, body.Force),
	})
	writeJSON(w, http.StatusOK, res)
}

func (h *ProjectSecretsHandler) Unset(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectSecretsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	res, err := h.Svc.UnsetKey(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "key"))
	if err != nil {
		h.fail(w, "unset shared secret", err)
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   "sharedsecret.unset",
		Pipeline: chi.URLParam(r, "project"),
		Resource: "sharedsecret",
		Message:  fmt.Sprintf("unset shared key=%q", chi.URLParam(r, "key")),
	})
	writeJSON(w, http.StatusOK, res)
}

func (h *ProjectSecretsHandler) fail(w http.ResponseWriter, op string, err error) {
	if shadow := secrets.AsShadowed(err); shadow != nil {
		// 409 + structured body so the CLI can render a helpful
		// "X already set on service <svc> as service-scoped; unset
		// it or pass --force" message instead of just "conflict".
		writeErrExtra(w, http.StatusConflict, err.Error(), "shadowed", map[string]any{
			"key":      shadow.Key,
			"scope":    shadow.Scope,
			"services": shadow.Services,
		})
		return
	}
	switch {
	case errors.Is(err, projectsecrets.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, projectsecrets.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, projectsecrets.ErrNotFound, "secret"))
	case errors.Is(err, projects.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, projects.ErrNotFound, "project"))
	case errors.Is(err, kube.ErrProjectDeleting):
		writeErr(w, http.StatusConflict, kube.ErrProjectDeleting.Error())
	case errors.Is(err, projectsecrets.ErrRollPending):
		h.Logger.Warn("project secrets handler", "op", op, "err", err)
		writeErr(w, http.StatusServiceUnavailable, projectsecrets.ErrRollPending.Error())
	default:
		h.Logger.Error("project secrets handler", "op", op, "err", err)
		if writeTimedOut(w, err) {
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}
