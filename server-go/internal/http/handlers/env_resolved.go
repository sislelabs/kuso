package handlers

import (
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
)

// GetResolvedEnv serves GET /api/projects/{project}/services/{service}/envs/{env}/resolved:
// every variable the environment's app sees, in plaintext, for `kuso env
// pull` and `kuso dev`. secrets:read on the project, audited, and absent
// from the scoped-token table on purpose.
func (h *ProjectsHandler) GetResolvedEnv(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if !callerCanReadSecrets(ctx, h.DB, project) {
		writeErr(w, http.StatusForbidden, "forbidden: reading an environment's values needs secrets:read (the project admin role)")
		return
	}
	out, err := h.Svc.ResolveEnv(ctx, project, service, env)
	if err != nil {
		h.fail(w, "resolve env", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(r.Context(), audit.Entry{
			User:     auditUser(r.Context()),
			Severity: "warn",
			Action:   "environment.values.read",
			Pipeline: project,
			App:      service,
			Resource: "kusoenvironment",
			Message:  fmt.Sprintf("read %d plaintext values of %s/%s env %s", len(out.Vars), project, service, out.Name),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
