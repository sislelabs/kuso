// HTTP surface for KusoRun (one-shot task pods). Endpoints:
//
//   GET    /api/projects/{p}/services/{s}/runs          list
//   POST   /api/projects/{p}/services/{s}/runs          create (production)
//   GET    /api/projects/{p}/services/{s}/envs/{e}/runs list, one environment
//   POST   /api/projects/{p}/services/{s}/envs/{e}/runs create in it
//   GET    /api/projects/{p}/runs/{run}                 get
//   POST   /api/projects/{p}/runs/{run}/cancel          cancel
//   DELETE /api/projects/{p}/runs/{run}                 delete (terminal only)
//
// All routes require Deployer+ on the project (creation, cancel,
// delete) or Viewer+ (list, get). Mirrors the builds endpoints.

package handlers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
	"kuso/server/internal/runs"
)

type RunsHandler struct {
	Svc    *runs.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
}

func (h *RunsHandler) Mount(r chi.Router) {
	if h.Svc == nil {
		return
	}
	r.Get("/api/projects/{project}/services/{service}/runs", h.List)
	r.Post("/api/projects/{project}/services/{service}/runs", h.Create)
	r.Get("/api/projects/{project}/services/{service}/envs/{env}/runs", h.List)
	r.Post("/api/projects/{project}/services/{service}/envs/{env}/runs", h.Create)
	r.Get("/api/projects/{project}/runs/{run}", h.Get)
	r.Post("/api/projects/{project}/runs/{run}/cancel", h.Cancel)
	r.Delete("/api/projects/{project}/runs/{run}", h.Delete)
}

func runsCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 10*time.Second)
}

func (h *RunsHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := runsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	envName := chi.URLParam(r, "env")
	resolve := func(ctx context.Context) (*kube.KusoEnvironment, error) {
		return h.Svc.ResolveEnv(ctx, project, service, envName)
	}
	if !requireEnvScope(ctx, w, project, envTarget(resolve)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if !requireParent(ctx, w, h.Svc.Kube, h.Svc.Namespace, project, service) {
		return
	}
	var out []kube.KusoRun
	var err error
	if envName == "" && !envConfined(ctx, project) {
		out, err = h.Svc.List(ctx, project, service)
	} else {
		var env *kube.KusoEnvironment
		if env, err = resolve(ctx); err == nil {
			out, err = h.Svc.ListInEnv(ctx, project, env)
		}
	}
	if err != nil {
		h.fail(w, "list", err)
		return
	}
	maskRunsIfNeeded(ctx, h.DB, project, out)
	// Nobody needs the credentials on this screen; GET one run has the full
	// command for a caller with secrets:read.
	for i := range out {
		out[i].Spec.Command = redact.Argv(runs.ShownCommand(&out[i]))
		out[i].Spec.Env = runs.ShownEnv(&out[i])
	}
	writeJSON(w, http.StatusOK, out)
}

// maskRunIfNeeded blanks literal env values and the credentials in the
// command of a KusoRun before it goes out to a caller without
// secrets:read. Mirrors maskEnvIfNeeded.
//
// A run's spec.env is a RESOLVED SNAPSHOT of its environment's
// env vars, taken at create time by runs.mergeRunEnv — the same data
// maskEnvIfNeeded withholds on /envs. Creating a run is deliberately
// admin-only ("equivalent to a pod shell … an editor could otherwise
// printenv past the env-value restriction"), but the read side handed the
// same printenv output back at VIEWER level, no shell required, and the
// CR persists until GC.
func maskRunIfNeeded(ctx context.Context, dbConn *db.DB, project string, run *kube.KusoRun) {
	if run == nil || callerCanReadSecrets(ctx, dbConn, project) {
		return
	}
	maskKusoRunEnv(run.Spec.Env)
	run.Spec.Command = redact.Argv(run.Spec.Command)
}

// maskRunsIfNeeded is the slice form for list endpoints.
func maskRunsIfNeeded(ctx context.Context, dbConn *db.DB, project string, runs []kube.KusoRun) {
	if len(runs) == 0 || callerCanReadSecrets(ctx, dbConn, project) {
		return
	}
	for i := range runs {
		maskKusoRunEnv(runs[i].Spec.Env)
	}
}

// redactRunCommand strips inline credentials from a run's argv before it
// is written to the audit log.
//
// Creating a run is admin-only precisely because it is equivalent to a
// pod shell. But the audit row it writes is tagged Pipeline: project and
// GET /api/audit?project=<p> serves project-scoped rows to any VIEWER —
// so `kuso run -- psql "postgres://app:hunter2@db/app"` handed that
// password to every viewer. Same privilege inversion the ssh-key and
// instance-secret audit paths already guard against (see
// audit_redaction_test.go).
//
// The command itself is deliberately still recorded: "who ran DELETE FROM
// users" is the whole point of auditing runs. Only the credential-shaped
// parts are replaced.
func redactRunCommand(argv []string) string { return strings.Join(redact.Argv(argv), " ") }

// maskKusoRunEnv is the KusoRunEnv counterpart of maskKusoEnvVars.
// valueFrom entries are left alone: they are secret REFERENCES, not
// values, and the same is true on the env path.
func maskKusoRunEnv(vars []kube.KusoRunEnv) {
	for i := range vars {
		if vars[i].Value != "" {
			vars[i].Value = envMaskSentinel
		}
	}
}

func (h *RunsHandler) Create(w http.ResponseWriter, r *http.Request) {
	var body struct {
		runs.CreateRunRequest
		// The path decides. A body that names another environment is refused
		// rather than run where the caller didn't mean.
		Environment string `json:"environment"`
	}
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	req := body.CreateRunRequest
	ctx, cancel := runsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	req.Environment = chi.URLParam(r, "env")
	if !requireEnvScope(ctx, w, project, envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
		return h.Svc.ResolveEnv(ctx, project, service, req.Environment)
	})) {
		return
	}
	req.Isolated = envConfined(ctx, project)
	// Triggering a run executes an ARBITRARY command inside the env's pod
	// with the service's full env (DATABASE_URL, secrets) — equivalent to
	// a pod shell, so it's ADMIN-ONLY in role-system v2 (an editor could
	// otherwise `printenv` past the env-value + shell restrictions). The
	// read-only run endpoints (Get/List/logs) stay at viewer/editor.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if !callerCanReadSecrets(ctx, h.DB, project) {
		refuseAdminOnly(ctx, w, "triggering a run")
		return
	}
	if body.Environment != "" && body.Environment != req.Environment {
		inPath, err := h.Svc.ResolveEnv(ctx, project, service, req.Environment)
		if err != nil {
			h.fail(w, "create", err)
			return
		}
		inBody, err := h.Svc.ResolveEnv(ctx, project, service, body.Environment)
		if err != nil && !errors.Is(err, runs.ErrNotFound) {
			h.fail(w, "create", err)
			return
		}
		if err != nil || inBody.Name != inPath.Name {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf(
				"environment %q in the body is not the one in the URL (%s); post to .../services/%s/envs/%s/runs to run there",
				body.Environment, cmp.Or(req.Environment, "production"), service, body.Environment))
			return
		}
	}
	if claims, ok := auth.ClaimsFromContext(ctx); ok && claims != nil {
		req.TriggeredBy = "user"
		req.TriggeredByUser = claims.Username
	} else {
		req.TriggeredBy = "api"
	}
	out, err := h.Svc.Create(ctx, project, service, req)
	if err != nil {
		h.fail(w, "create", err)
		return
	}
	if h.Audit != nil {
		// Runs execute arbitrary commands inside the production
		// environment with the service's full env (DATABASE_URL,
		// API keys, signing secrets). Every fire is privileged and
		// belongs in the audit trail with the full argv so a future
		// "who ran `DELETE FROM users`" forensic walk has the
		// evidence inline rather than requiring kubectl-archaeology
		// of long-since-GC'd Job pods.
		cmd := redactRunCommand(req.Command)
		if len(cmd) > 512 {
			cmd = strings.ToValidUTF8(cmd[:512], "") + "…"
		}
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "run.create",
			Pipeline: project,
			Phase:    out.Annotations[runs.AnnRunEnvLabel],
			App:      service,
			Resource: "kusorun",
			Message:  fmt.Sprintf("ran %q on %s/%s env %s as %s", cmd, project, service, out.Annotations[runs.AnnRunEnvLabel], out.Name),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *RunsHandler) Get(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := runsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
		return h.Svc.RunEnv(ctx, project, chi.URLParam(r, "run"))
	})) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.Get(ctx, project, chi.URLParam(r, "run"))
	if err != nil {
		h.fail(w, "get", err)
		return
	}
	out.Spec.Command, out.Spec.Env = runs.ShownCommand(out), runs.ShownEnv(out)
	maskRunIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

func (h *RunsHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := runsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
		return h.Svc.RunEnv(ctx, project, chi.URLParam(r, "run"))
	})) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	runName := chi.URLParam(r, "run")
	if err := h.Svc.Cancel(ctx, project, runName); err != nil {
		h.fail(w, "cancel", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "run.cancel",
			Pipeline: project,
			Resource: "kusorun",
			Message:  fmt.Sprintf("cancelled run %s in project %q", runName, project),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *RunsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := runsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
		return h.Svc.RunEnv(ctx, project, chi.URLParam(r, "run"))
	})) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	run := chi.URLParam(r, "run")
	if err := h.Svc.Delete(ctx, project, run); err != nil {
		h.fail(w, "delete", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "run.delete",
			Pipeline: project,
			App:      run,
			Resource: "kusorun",
			Message:  fmt.Sprintf("deleted run %s/%s", project, run),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *RunsHandler) fail(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, runs.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, runs.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, runs.ErrNotFound, "run"))
	case errors.Is(err, runs.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, kube.ErrProjectDeleting):
		writeErr(w, http.StatusConflict, kube.ErrProjectDeleting.Error())
	default:
		h.Logger.Error("runs handler", "op", op, "err", err)
		if writeTimedOut(w, err) {
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}
