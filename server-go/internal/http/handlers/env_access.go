package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/projects"
)

// GET /api/projects/{project}/services/{service}/envs/{env}/access
// Password protection (never the password) and maintenance state.
func (h *ProjectsHandler) GetEnvAccess(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.GetEnvAccess(ctx, project, service, env)
	if err != nil {
		h.fail(w, "get env access", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// PUT /api/projects/{project}/services/{service}/envs/{env}/password
// Body: {username?, password?}. With no password one is generated and
// returned here, once.
func (h *ProjectsHandler) SetEnvPassword(w http.ResponseWriter, r *http.Request) {
	var body projects.SetEnvPasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: invalid JSON body")
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	out, err := h.Svc.SetEnvPassword(ctx, project, service, env, body)
	if err != nil {
		h.fail(w, "set env password", err)
		return
	}
	h.auditEnvAccess(r, "environment.password.set", project, service,
		fmt.Sprintf("password protection set on %s/%s env %s (user %s)", project, service, env, out.Username))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// DELETE /api/projects/{project}/services/{service}/envs/{env}/password
func (h *ProjectsHandler) ClearEnvPassword(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.Svc.ClearEnvPassword(ctx, project, service, env); err != nil {
		h.fail(w, "clear env password", err)
		return
	}
	h.auditEnvAccess(r, "environment.password.clear", project, service,
		fmt.Sprintf("password protection removed from %s/%s env %s", project, service, env))
	w.WriteHeader(http.StatusNoContent)
}

// PUT /api/projects/{project}/services/{service}/envs/{env}/maintenance
// Body: {enabled, message?, retryAfterSeconds?}
func (h *ProjectsHandler) SetEnvMaintenance(w http.ResponseWriter, r *http.Request) {
	var body projects.EnvMaintenance
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: invalid JSON body")
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	out, err := h.Svc.SetEnvMaintenance(ctx, project, service, env, body)
	if err != nil {
		h.fail(w, "set env maintenance", err)
		return
	}
	state := "off"
	if out.Enabled {
		state = "on"
	}
	h.auditEnvAccess(r, "environment.maintenance."+state, project, service,
		fmt.Sprintf("maintenance %s for %s/%s env %s", state, project, service, env))
	writeJSON(w, http.StatusOK, out)
}

func (h *ProjectsHandler) auditEnvAccess(r *http.Request, action, project, service, msg string) {
	if h.Audit == nil {
		return
	}
	h.Audit.Log(r.Context(), audit.Entry{
		User:     auditUser(r.Context()),
		Severity: "warn",
		Action:   action,
		Pipeline: project,
		App:      service,
		Resource: "kusoenvironment",
		Message:  msg,
	})
}
