package handlers

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/db"
	"kuso/server/internal/projects"
)

// GET /api/projects/{project}/services/{service}/envs/{env}/overrides
// Per field group: whether the env follows production or keeps its own
// value, both values, and its unset variables and build args.
func (h *ProjectsHandler) GetEnvOverrides(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.GetEnvOverrides(ctx, project, service, env)
	if err != nil {
		h.fail(w, "get env overrides", err)
		return
	}
	if !callerCanReadSecrets(ctx, h.DB, project) {
		out.Mask()
	}
	writeJSON(w, http.StatusOK, out)
}

// PATCH /api/projects/{project}/services/{service}/envs/{env}/overrides
// Body: {set?, pin?, reset?, varsUnset?, buildArgs?}.
func (h *ProjectsHandler) PatchEnvOverrides(w http.ResponseWriter, r *http.Request) {
	var body projects.PatchEnvOverridesRequest
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, badBody(err, "bad request: invalid JSON body"))
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	// The env runs with the service's own secrets, so it takes the service
	// PATCH's rules: refuseConfinedPatch and the exec-field gate.
	if envConfined(ctx, project) {
		if f := projects.ConfinedOverrideRefused(body); len(f) > 0 {
			writeErr(w, http.StatusForbidden, "forbidden: access limited to environments can't change "+strings.Join(f, ", "))
			return
		}
	}
	if !mayExec(ctx, h.DB, project) {
		f, err := h.Svc.EnvOverrideExecFields(ctx, project, service, env, body)
		if err != nil {
			h.fail(w, "patch env overrides", err)
			return
		}
		if len(f) > 0 {
			refuseExecFields(w, f)
			return
		}
	}
	out, err := h.Svc.PatchEnvOverrides(ctx, project, service, env, body)
	if err != nil {
		h.fail(w, "patch env overrides", err)
		return
	}
	if out.Warning != "" {
		setWarning(w, []string{out.Warning})
	}
	h.auditEnvAccess(r, "environment.overrides.set", project, service,
		fmt.Sprintf("overrides of %s/%s env %s now %s", project, service, env, overrideSummary(out)))
	if !callerCanReadSecrets(ctx, h.DB, project) {
		out.Mask()
	}
	writeJSON(w, http.StatusOK, out)
}

func overrideSummary(o *projects.EnvOverrides) string {
	var own []string
	for _, f := range o.Fields {
		if f.Origin == projects.OriginEnv {
			own = append(own, f.Field)
		}
	}
	if len(own) == 0 {
		own = []string{"none"}
	}
	return fmt.Sprintf("fields [%s], %d unset variables, %d build args", strings.Join(own, ", "), len(o.VarsUnset), len(o.BuildArgs))
}
