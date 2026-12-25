// Cron HTTP handler. Routes hang off /api/projects/{p}/services/{s}/crons
// so a cron is always discoverable from its parent service. The list
// endpoint at the project level (/api/projects/{p}/crons) is the
// project-wide rollup the dashboard uses.

package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/crons"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
)

type CronsHandler struct {
	Svc *crons.Service
	// RepoFiles reads cron source files from GitHub. Nil when the App
	// isn't configured; the source endpoint then reports unavailable.
	RepoFiles crons.RepoFileFetcher
	DB        *db.DB
	Audit     *audit.Service
	Logger    *slog.Logger
}

func (h *CronsHandler) Mount(r chi.Router) {
	// Project-wide rollup.
	r.Get("/api/projects/{project}/crons", h.ListForProject)
	// Project-scoped create — kind=http or kind=command crons that
	// don't belong to any service. Drive from the canvas right-click
	// "Add cron" and from the project Crons tab (also project-level).
	r.Post("/api/projects/{project}/crons", h.AddProject)
	r.Patch("/api/projects/{project}/crons/{name}", h.UpdateProject)
	r.Delete("/api/projects/{project}/crons/{name}", h.DeleteProject)
	// Per-service surface.
	r.Get("/api/projects/{project}/services/{service}/crons", h.List)
	r.Post("/api/projects/{project}/services/{service}/crons", h.Add)
	r.Get("/api/projects/{project}/services/{service}/crons/{name}", h.Get)
	r.Patch("/api/projects/{project}/services/{service}/crons/{name}", h.Update)
	r.Delete("/api/projects/{project}/services/{service}/crons/{name}", h.Delete)
	r.Post("/api/projects/{project}/services/{service}/crons/{name}/sync", h.Sync)
	r.Get("/api/projects/{project}/services/{service}/crons/{name}/source", h.Source)
	h.mountRuns(r)
}

// AddProject creates a project-scoped cron (kind=http / kind=command).
// Service-attached crons go through Add at the per-service route.
func (h *CronsHandler) AddProject(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	var req crons.CreateProjectCronRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if req.OnFailure != nil && req.OnFailure.WebhookURL == envMaskSentinel {
		writeErr(w, http.StatusBadRequest, "onFailure.webhookURL is the mask placeholder; send the real URL")
		return
	}
	out, err := h.Svc.AddProject(ctx, project, req)
	if err != nil {
		h.fail(w, "add project cron", err)
		return
	}
	writeJSON(w, http.StatusCreated, maskCronIfNeeded(ctx, h.DB, project, out))
}

// UpdateProject patches a project-scoped cron. Service-attached
// crons go through the per-service Update at the older route.
func (h *CronsHandler) UpdateProject(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	name := chi.URLParam(r, "name")
	if !requireEnvScope(ctx, w, project, h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	var req crons.UpdateProjectCronRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if req.OnFailure != nil && !req.OnFailure.Clear && req.OnFailure.WebhookURL == envMaskSentinel {
		var existing *kube.KusoCronOnFailure
		all, err := h.Svc.List(ctx, project)
		if err != nil {
			h.fail(w, "update project cron", err)
			return
		}
		for i := range all {
			if all[i].Name == project+"-"+name {
				existing = all[i].Spec.OnFailure
				break
			}
		}
		if err := resolveCronWebhookSentinel(req.OnFailure, existing); err != nil {
			h.fail(w, "update project cron", err)
			return
		}
	}
	req.ReadSecrets = callerCanReadSecrets(ctx, h.DB, project)
	out, err := h.Svc.UpdateProject(ctx, project, name, req)
	if err != nil {
		h.fail(w, "update project cron", err)
		return
	}
	writeJSON(w, http.StatusOK, maskCronIfNeeded(ctx, h.DB, project, out))
}

// DeleteProject removes a project-scoped cron. Service-attached crons
// have their own delete route (different CR-name shape).
func (h *CronsHandler) DeleteProject(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	name := chi.URLParam(r, "name")
	if !requireEnvScope(ctx, w, project, h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.Svc.DeleteProject(ctx, project, name); err != nil {
		h.fail(w, "delete project cron", err)
		return
	}
	h.auditCronDelete(ctx, project, "", name)
	w.WriteHeader(http.StatusNoContent)
}

func (h *CronsHandler) Sync(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	if !requireEnvScope(ctx, w, chi.URLParam(r, "project"), h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	out, err := h.Svc.SyncFromService(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "name"))
	if err != nil {
		h.fail(w, "sync cron", err)
		return
	}
	writeJSON(w, http.StatusOK, maskCronIfNeeded(ctx, h.DB, chi.URLParam(r, "project"), out))
}

func cronsCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 10*time.Second)
}

func (h *CronsHandler) ListForProject(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleViewer) {
		return
	}
	project := chi.URLParam(r, "project")
	if !requireParent(ctx, w, h.Svc.Kube, h.Svc.Namespace, project, "") {
		return
	}
	out, err := h.Svc.List(ctx, project)
	if err != nil {
		h.fail(w, "list crons", err)
		return
	}
	out = withCronJobStatus(ctx, h.Svc.Kube, out)
	writeJSON(w, http.StatusOK, scopedCrons(ctx, maskCronsIfNeeded(ctx, h.DB, project, envVisibleCrons(ctx, project, out))))
}

func (h *CronsHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleViewer) {
		return
	}
	project := chi.URLParam(r, "project")
	if !requireParent(ctx, w, h.Svc.Kube, h.Svc.Namespace, project, chi.URLParam(r, "service")) {
		return
	}
	out, err := h.Svc.ListForService(ctx, project, chi.URLParam(r, "service"))
	if err != nil {
		h.fail(w, "list crons", err)
		return
	}
	out = withCronJobStatus(ctx, h.Svc.Kube, out)
	writeJSON(w, http.StatusOK, scopedCrons(ctx, maskCronsIfNeeded(ctx, h.DB, project, envVisibleCrons(ctx, project, out))))
}

func (h *CronsHandler) Get(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.Get(ctx, project, chi.URLParam(r, "service"), chi.URLParam(r, "name"))
	if err != nil {
		h.fail(w, "get cron", err)
		return
	}
	if out != nil {
		out = &withCronJobStatus(ctx, h.Svc.Kube, []kube.KusoCron{*out})[0]
	}
	writeJSON(w, http.StatusOK, maskCronIfNeeded(ctx, h.DB, project, out))
}

// Source returns the repo file the cron's command runs, read at the
// commit its image was built from. Editor-gated: the App token can read
// code the caller may not have GitHub access to.
func (h *CronsHandler) Source(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	out, err := h.Svc.Source(ctx, project, chi.URLParam(r, "service"), chi.URLParam(r, "name"), h.RepoFiles)
	if err != nil {
		if errors.Is(err, crons.ErrNotFound) {
			h.fail(w, "cron source", err)
			return
		}
		h.Logger.Warn("cron source", "project", project, "err", err)
		writeErr(w, http.StatusBadGateway, "couldn't read the file from GitHub")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *CronsHandler) Add(w http.ResponseWriter, r *http.Request) {
	var req crons.CreateCronRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	// A service cron mounts the parent service's full envFromSecrets
	// (DATABASE_URL, API keys, signing secrets) and runs a caller-
	// supplied command inside that environment — exactly the capability
	// the run + pod-shell endpoints admin-gate (an editor could
	// otherwise `printenv` past the env-value + shell restrictions).
	// Require the same secrets:read (admin) boundary here.
	if !callerCanReadSecrets(ctx, h.DB, project) {
		writeErr(w, http.StatusForbidden, "forbidden: creating a service cron requires the admin role")
		return
	}
	out, err := h.Svc.Add(ctx, project, chi.URLParam(r, "service"), req)
	if err != nil {
		h.fail(w, "add cron", err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (h *CronsHandler) Update(w http.ResponseWriter, r *http.Request) {
	var req crons.UpdateCronRequest
	if err := decodeStrict(r.Body, &req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	// Editing a service cron re-resolves the parent service's
	// envFromSecrets and can change the command it runs against them —
	// same secret-bearing arbitrary-exec surface as Add, so it carries
	// the same admin gate the run + pod-shell endpoints use.
	if !callerCanReadSecrets(ctx, h.DB, project) {
		writeErr(w, http.StatusForbidden, "forbidden: editing a service cron requires the admin role")
		return
	}
	out, err := h.Svc.Update(ctx, project, chi.URLParam(r, "service"), chi.URLParam(r, "name"), req)
	if err != nil {
		h.fail(w, "update cron", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *CronsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project, service, name := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "name")
	if !requireEnvScope(ctx, w, project, h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.Svc.Delete(ctx, project, service, name); err != nil {
		h.fail(w, "delete cron", err)
		return
	}
	h.auditCronDelete(ctx, project, service, name)
	w.WriteHeader(http.StatusNoContent)
}

// auditCronDelete records a cron delete; service is empty for a
// project-scoped cron.
func (h *CronsHandler) auditCronDelete(ctx context.Context, project, service, name string) {
	if h.Audit == nil {
		return
	}
	target := project + "/" + name
	if service != "" {
		target = project + "/" + service + "/" + name
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "info",
		Action:   "cron.delete",
		Pipeline: project,
		App:      service,
		Resource: "kusocron",
		Message:  "deleted cron " + target,
	})
}

func (h *CronsHandler) fail(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, crons.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, crons.ErrNotFound, "cron"))
	case errors.Is(err, crons.ErrConflict):
		// Pass the wrapped error through so the UI shows
		// "cron foo/bar already exists" not bare "409 Conflict".
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, crons.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, kube.ErrProjectDeleting):
		writeErr(w, http.StatusConflict, kube.ErrProjectDeleting.Error())
	default:
		h.Logger.Error("crons handler", "op", op, "err", err)
		if writeTimedOut(w, err) {
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}

// scopedCrons is the list for a read or deploy token: what runs when and
// how it went, without what it runs (no scope below full sees commands).
func scopedCrons(ctx context.Context, in []kube.KusoCron) []kube.KusoCron {
	c, _ := auth.ClaimsFromContext(ctx)
	if c == nil || c.Scope == nil || c.Scope.Access == auth.AccessFull {
		return in
	}
	out := make([]kube.KusoCron, len(in))
	for i := range in {
		out[i] = in[i]
		sp := in[i].Spec
		out[i].Annotations = nil
		out[i].Spec = kube.KusoCronSpec{
			Project: sp.Project, Kind: sp.Kind, Service: sp.Service, Schedule: sp.Schedule, Suspend: sp.Suspend,
			ConcurrencyPolicy: sp.ConcurrencyPolicy, EnvScope: sp.EnvScope, DisplayName: sp.DisplayName,
		}
	}
	return out
}

// maskCronsIfNeeded hides each cron's failure-webhook URL (Slack/Discord
// hook URLs embed their token in the path), env values and the credentials
// in its command and URL from callers without secrets:read. Returns copies;
// the informer-cache objects are never mutated.
func maskCronsIfNeeded(ctx context.Context, dbConn *db.DB, project string, in []kube.KusoCron) []kube.KusoCron {
	if callerCanReadSecrets(ctx, dbConn, project) {
		return in
	}
	out := make([]kube.KusoCron, len(in))
	for i := range in {
		out[i] = in[i]
		maskCronSpec(&out[i].Spec)
	}
	return out
}

func maskCronIfNeeded(ctx context.Context, dbConn *db.DB, project string, in *kube.KusoCron) *kube.KusoCron {
	if in == nil || callerCanReadSecrets(ctx, dbConn, project) {
		return in
	}
	out := *in
	maskCronSpec(&out.Spec)
	return &out
}

// maskCronSpec replaces the secret-bearing fields of s with masked copies.
// The cron updates take a redacted command or URL sent
// back as "keep the stored one".
func maskCronSpec(s *kube.KusoCronSpec) {
	s.OnFailure = maskedOnFailure(s.OnFailure)
	s.Env = maskedCronEnv(s.Env)
	s.Command = redact.Argv(s.Command)
	s.URL = redact.URL(s.URL)
}

// maskedCronEnv masks the env literals a service cron copies from its
// production env (crons.EnvForCron) — the same values /envs withholds from
// viewers. Copies first: the input slice is shared with the informer cache.
func maskedCronEnv(in []kube.KusoRunEnv) []kube.KusoRunEnv {
	if in == nil {
		return nil
	}
	out := append([]kube.KusoRunEnv(nil), in...)
	maskKusoRunEnv(out)
	return out
}

func maskedOnFailure(of *kube.KusoCronOnFailure) *kube.KusoCronOnFailure {
	if of == nil {
		return nil
	}
	c := *of
	if c.WebhookURL != "" {
		c.WebhookURL = envMaskSentinel
	}
	return &c
}

// resolveCronWebhookSentinel swaps a read-back mask in an update for the
// stored URL, so a client editing only the signing secretRef doesn't
// overwrite the real webhook with the placeholder. A mask with nothing
// stored behind it is rejected rather than saved as the URL.
func resolveCronWebhookSentinel(req *crons.OnFailureUpdate, existing *kube.KusoCronOnFailure) error {
	if req == nil || req.Clear || req.WebhookURL != envMaskSentinel {
		return nil
	}
	if existing == nil || existing.WebhookURL == "" {
		return fmt.Errorf("%w: onFailure.webhookURL is the mask placeholder and no webhook is stored", crons.ErrInvalid)
	}
	req.WebhookURL = existing.WebhookURL
	return nil
}
