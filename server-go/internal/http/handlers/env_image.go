package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/projects"
)

// imageDeployCtx is longer than projectCtx: the tag is looked up in its
// registry before anything is written.
func imageDeployCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 20*time.Second)
}

// PUT /api/projects/{project}/services/{service}/envs/{env}/image
// Body: {tag, repository?, skipImageCheck?}
func (h *ProjectsHandler) DeployEnvImage(w http.ResponseWriter, r *http.Request) {
	var req projects.DeployImageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: invalid JSON body")
		return
	}
	ctx, cancel := imageDeployCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	req.AllowExec = !envConfined(ctx, project) && callerCanReadSecrets(ctx, h.DB, project)
	out, err := h.Svc.DeployEnvImage(ctx, project, service, env, req)
	if err != nil {
		h.failImage(w, "deploy env image", err)
		return
	}
	h.auditEnvAccess(r, "environment.image.deploy", project, out.Service,
		fmt.Sprintf("deployed %s to %s/%s env %s", deployedRef(out), project, out.Service, out.Environment))
	writeJSON(w, http.StatusOK, out)
}

// DELETE /api/projects/{project}/services/{service}/envs/{env}/image puts
// the environment back on the service's image.
func (h *ProjectsHandler) FollowServiceImage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := imageDeployCtx(r)
	defer cancel()
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	out, err := h.Svc.FollowServiceImage(ctx, project, service, env)
	if err != nil {
		h.failImage(w, "follow service image", err)
		return
	}
	h.auditEnvAccess(r, "environment.image.follow", project, out.Service,
		fmt.Sprintf("%s/%s env %s follows the service image again (%s)", project, out.Service, out.Environment, deployedRef(out)))
	writeJSON(w, http.StatusOK, out)
}

// POST /api/projects/{project}/services/{service}/promote
// Body: {from, to?, force?}
func (h *ProjectsHandler) PromoteImage(w http.ResponseWriter, r *http.Request) {
	var req projects.PromoteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: invalid JSON body")
		return
	}
	if req.To == "" {
		req.To = "production"
	}
	ctx, cancel := imageDeployCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	from := serviceEnvTarget(h.Kube, h.Namespace, project, service, req.From)
	to := serviceEnvTarget(h.Kube, h.Namespace, project, service, req.To)
	if !requireEnvScope(ctx, w, project, func(ctx context.Context) ([]string, error) {
		a, err := from(ctx)
		if err != nil {
			return nil, err
		}
		b, err := to(ctx)
		return append(a, b...), err
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	req.AllowExec = !envConfined(ctx, project) && callerCanReadSecrets(ctx, h.DB, project)
	out, err := h.Svc.PromoteImage(ctx, project, service, req)
	if err != nil {
		h.failImage(w, "promote image", err)
		return
	}
	h.auditEnvAccess(r, "environment.image.promote", project, out.Service,
		fmt.Sprintf("promoted %s from %s to %s of %s/%s (force=%v)", deployedRef(out), req.From, out.Environment, project, out.Service, req.Force))
	writeJSON(w, http.StatusOK, out)
}

func deployedRef(out *projects.DeployImageResult) string {
	if out.Digest != "" {
		return out.Image + "@" + out.Digest
	}
	return out.Image
}

// writeImageErr answers the errors only an image deploy has.
func writeImageErr(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, projects.ErrForbidden):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, projects.ErrImageMissing):
		writeErrCode(w, http.StatusUnprocessableEntity, err.Error(), "image_not_found")
	case errors.Is(err, projects.ErrImageBlocked):
		writeErrCode(w, http.StatusUnprocessableEntity, err.Error(), "image_vulnerable")
	default:
		return false
	}
	return true
}

func (h *ProjectsHandler) failImage(w http.ResponseWriter, op string, err error) {
	if !writeImageErr(w, err) {
		h.fail(w, op, err)
	}
}

// deployHookImage is ?tag= on a service's deploy hook: it deploys a tag of
// the repository the environment already runs, never another one.
func (h *DeployHookHandler) deployHookImage(w http.ResponseWriter, r *http.Request, project, service, tag string) {
	ctx, cancel := imageDeployCtx(r)
	defer cancel()
	env := r.URL.Query().Get("env")
	if env == "" {
		env = "production"
	}
	if h.Images == nil {
		writeErr(w, http.StatusServiceUnavailable, "image deploys are not available")
		return
	}
	out, err := h.Images.DeployEnvImage(ctx, project, service, env, projects.DeployImageRequest{Tag: tag, DeployHook: true})
	switch {
	case err == nil:
	case writeImageErr(w, err):
		return
	case errors.Is(err, projects.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
		return
	case errors.Is(err, projects.ErrInvalid), errors.Is(err, projects.ErrConflict):
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	default:
		h.fail(w, "deploy hook image", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User: "deploy-hook", Severity: "warn", Action: "environment.image.deploy",
			Pipeline: project, App: out.Service, Phase: out.Environment, Resource: "environment",
			Message: fmt.Sprintf("deploy hook deployed %s to %s/%s env %s", deployedRef(out), project, out.Service, out.Environment),
		})
	}
	h.Logger.Info("deploy hook: image deployed", "project", project, "service", service, "env", env, "image", out.Image)
	writeJSON(w, http.StatusOK, out)
}
