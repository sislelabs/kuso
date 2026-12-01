package handlers

import (
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/projects"
)

// GetResolvedEnv serves GET /api/projects/{project}/services/{service}/envs/{env}/resolved:
// every variable the environment's app sees, in plaintext, for `kuso env
// pull` and `kuso dev`. With secrets:read on the whole project that is all of
// them. A caller limited to environments gets the values that belong to the
// environment alone, and an editor the connection values of addons they may
// tunnel to; the names of the rest are listed as withheld. Audited.
func (h *ProjectsHandler) GetResolvedEnv(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	readAll := callerCanReadSecrets(ctx, h.DB, project)
	if !readAll && !callerHasProjectPerm(ctx, h.DB, project, auth.PermAddonsWrite) {
		writeErr(w, http.StatusForbidden, "forbidden: reading an environment's values needs secrets:read (the project admin role)")
		return
	}
	tunnels := &addonTunnels{Kube: h.Kube, Namespace: h.Namespace, DB: h.DB, Production: cachedProductionAddons(h.Svc.ProductionAddons)}
	verdict := map[string]bool{}
	mayTunnel := func(project, cr string) bool {
		ok, seen := verdict[project+"/"+cr]
		if !seen {
			ok = tunnels.check(ctx, project, cr) == nil
			verdict[project+"/"+cr] = ok
		}
		return ok
	}
	var limit *projects.ResolveLimit
	if confined := envConfined(ctx, project); confined || !readAll {
		limit = &projects.ResolveLimit{Own: confined && readAll, Addon: func(cr string) bool { return mayTunnel(project, cr) }}
	}
	out, err := h.Svc.ResolveEnv(ctx, project, service, env, limit)
	if err != nil {
		h.fail(w, "resolve env", err)
		return
	}
	if limit != nil && out.Production && !readAll {
		writeErr(w, http.StatusForbidden, "forbidden: reading production's values needs secrets:read (the project admin role)")
		return
	}
	for i := range out.Addons {
		a := &out.Addons[i]
		a.Tunnel = a.InCluster && mayTunnel(a.Project, a.Host)
	}
	if h.Audit != nil {
		h.Audit.Log(r.Context(), audit.Entry{
			User:     auditUser(r.Context()),
			Severity: "warn",
			Action:   "environment.values.read",
			Pipeline: project,
			App:      service,
			Resource: "kusoenvironment",
			Message:  fmt.Sprintf("read %d plaintext values of %s/%s env %s (%d withheld)", len(out.Vars), project, service, out.Name, len(out.Withheld)),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
