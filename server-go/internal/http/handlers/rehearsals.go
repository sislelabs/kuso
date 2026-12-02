package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/rehearsal"
)

// Release rehearsals: the release hook run on a throwaway copy of
// production's Postgres.
//
//	POST /api/projects/{p}/services/{s}/rehearsals       {build?, image?, env?} → 202 rehearsal
//	GET  /api/projects/{p}/services/{s}/rehearsals       ?env= newest first
//	GET  /api/projects/{p}/services/{s}/rehearsals/{id}  ?env=
//
// env is the environment whose data is copied, production when empty.
type RehearsalsHandler struct {
	Svc    *rehearsal.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
}

func (h *RehearsalsHandler) Mount(r chi.Router) {
	r.Post("/api/projects/{project}/services/{service}/rehearsals", h.Start)
	r.Get("/api/projects/{project}/services/{service}/rehearsals", h.List)
	r.Get("/api/projects/{project}/services/{service}/rehearsals/{id}", h.Get)
}

func (h *RehearsalsHandler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, rehearsal.ErrNotFound), errors.Is(err, db.ErrRehearsalNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	case rehearsal.IsRefused(err):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		h.Logger.Error("rehearsals handler", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}

// env checks the token may act on the environment a request names and the
// caller holds minRole, then resolves it, writing the error when it can't.
// Membership comes before the lookup, so a 404 tells only a member what
// exists.
func (h *RehearsalsHandler) env(ctx context.Context, w http.ResponseWriter, project, service, from string, minRole db.ProjectRole) (*kube.KusoEnvironment, bool) {
	var env *kube.KusoEnvironment
	resolve := func(ctx context.Context) ([]string, error) {
		if h.Svc == nil {
			return nil, errors.New("rehearsals need a cluster connection")
		}
		e, err := h.Svc.Env(ctx, project, service, from)
		if err != nil {
			return nil, err
		}
		env = e
		label := e.Labels[kube.LabelEnv]
		if label == "" && kube.IsProductionEnv(e) {
			label = "production"
		}
		return []string{label}, nil
	}
	if !requireEnvScope(ctx, w, project, resolve) {
		return nil, false
	}
	if !requireProjectAccess(ctx, w, h.DB, project, minRole) {
		return nil, false
	}
	if env == nil {
		if _, err := resolve(ctx); err != nil {
			h.fail(w, err)
			return nil, false
		}
	}
	return env, true
}

// Start copies production's data into a pod running a not yet deployed
// image, so it takes the project admin role, like changing production.
func (h *RehearsalsHandler) Start(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	var req rehearsal.Request
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
			return
		}
	}
	if _, ok := h.env(ctx, w, project, service, req.Env, db.ProjectRoleAdmin); !ok {
		return
	}
	env, image, build, err := h.Svc.Resolve(ctx, project, service, req)
	if err != nil {
		h.fail(w, err)
		return
	}
	reh, err := h.Svc.Start(ctx, env, image, build, auditUser(ctx))
	if err != nil {
		h.fail(w, err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: "info", Action: "service.release_rehearse", Pipeline: project, App: service,
			Resource: "service", Message: fmt.Sprintf("rehearsing the release hook of %s on a copy of %s's database (rehearsal %d)", image.Ref(), env.Name, reh.ID)})
	}
	writeJSON(w, http.StatusAccepted, reh)
}

func (h *RehearsalsHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	env, ok := h.env(ctx, w, project, service, r.URL.Query().Get("env"), db.ProjectRoleViewer)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := h.DB.ListRehearsals(ctx, project, kube.ServiceShort(project, env.Spec.Service), limit)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := make([]db.Rehearsal, 0, len(list))
	for _, reh := range list {
		if reh.Env == env.Name {
			out = append(out, reh)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *RehearsalsHandler) Get(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	env, ok := h.env(ctx, w, project, service, r.URL.Query().Get("env"), db.ProjectRoleViewer)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "id must be a number")
		return
	}
	reh, err := h.DB.GetRehearsal(ctx, project, kube.ServiceShort(project, env.Spec.Service), id)
	if err == nil && reh.Env != env.Name {
		err = fmt.Errorf("%w: rehearsal %d of %s", db.ErrRehearsalNotFound, id, env.Name)
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		db.Rehearsal
		Report string `json:"report"`
	}{reh, rehearsal.Report(reh)})
}
