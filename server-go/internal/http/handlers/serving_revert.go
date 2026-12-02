package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/projects"
)

// GET /api/projects/{project}/services/{service}/envs/{env}/serving-revert
// previews going back to the config the version still serving runs.
func (h *ProjectsHandler) PreviewServingRevert(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	plan, err := h.Svc.PlanServingRevert(ctx, project, service, env)
	if err != nil {
		h.fail(w, "preview serving revert", err)
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// POST /api/projects/{project}/services/{service}/envs/{env}/serving-revert
// Body: {token} from the preview. The plan is worked out again and refused
// when it is no longer the one previewed.
func (h *ProjectsHandler) ApplyServingRevert(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := imageDeployCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	target := serviceEnvTarget(h.Kube, h.Namespace, project, service, env)
	if !requireEnvScope(ctx, w, project, target) {
		return
	}
	// It takes the service back as well, which production runs on too.
	if claims, ok := auth.ClaimsFromContext(ctx); ok {
		if labels, err := target(ctx); err == nil {
			claims.LeaveProduction(project, labels...)
		}
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" {
		writeErr(w, http.StatusBadRequest, "bad request: token is required (preview the revert first)")
		return
	}
	plan, err := h.Svc.PlanServingRevert(ctx, project, service, env)
	if err != nil {
		h.fail(w, "serving revert", err)
		return
	}
	// The checks below judge this plan; Apply applies the one whose token it
	// is given. Both must be the one the caller previewed.
	if plan.Token != req.Token {
		writeErr(w, http.StatusConflict, "conflict: the settings or the serving version changed since this was previewed; look at it again")
		return
	}
	if plan.ServiceWide() && envConfined(ctx, project) {
		writeErr(w, http.StatusForbidden, fmt.Sprintf("forbidden: this also changes %s, which your access doesn't cover", strings.Join(plan.OtherEnvironments, ", ")))
		return
	}
	if fields := plan.ExecFields(); len(fields) > 0 && !callerCanReadSecrets(ctx, h.DB, project) {
		refuseExecFields(w, fields)
		return
	}
	// Apply refuses anything but the plan just checked: it compares tokens.
	out, err := h.Svc.ApplyServingRevert(ctx, project, service, env, req.Token)
	switch {
	case errors.Is(err, projects.ErrNotRevertable):
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	case err != nil:
		h.fail(w, "serving revert", err)
		return
	}
	h.auditEnvAccess(r, "environment.revert", project, service,
		fmt.Sprintf("took %s/%s env %s back to the serving config (%d changes)", project, service, out.Environment, len(out.Changes)))
	writeJSON(w, http.StatusOK, out)
}
