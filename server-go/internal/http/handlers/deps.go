package handlers

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sync"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/db"
	"kuso/server/internal/deps"
	"kuso/server/internal/github"
	"kuso/server/internal/kube"
)

// BumpPRLister reads a repo's open Renovate PRs (*github.Client).
type BumpPRLister interface {
	ListBumpPRs(ctx context.Context, installationID int64, owner, repo string) ([]github.BumpPR, error)
}

// DepsHandler serves the dependency-bump surface: open bump PRs and
// manual run requests.
type DepsHandler struct {
	Kube      *kube.Client
	Namespace string
	DB        *db.DB
	Settings  func() deps.Settings
	// PRs is nil when no GitHub App is configured.
	PRs BumpPRLister
	// Installation resolves repos whose services pin no installation.
	Installation deps.InstallationResolver
	// MissingPermissions lists what an installation lacks for a run, so the
	// list says why its repos get no PRs; nil = not checked.
	MissingPermissions func(ctx context.Context, inst int64) ([]string, error)
	Logger             *slog.Logger
}

func (h *DepsHandler) Mount(r chi.Router) {
	r.Get("/api/deps/prs", h.ListPRs)
	r.Post("/api/deps/run", h.Run)
}

// depsRepoFetches bounds concurrent GitHub reads per request.
const depsRepoFetches = 10

type depsRepoError struct {
	Project string `json:"project"`
	Repo    string `json:"repo"`
	Error   string `json:"error"`
}

// ListPRs lists open bump PRs of the projects the caller can view.
// ?project= narrows to one project, ?failing=true to red PRs.
func (h *DepsHandler) ListPRs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var names []string
	if p := r.URL.Query().Get("project"); p != "" {
		if !requireProjectAccess(ctx, w, h.DB, p, db.ProjectRoleViewer) {
			return
		}
		names = []string{p}
	} else {
		var ok bool
		if names, ok = visibleProjectNames(ctx, w, h.Kube, h.Namespace, h.DB, h.Logger); !ok {
			return
		}
	}
	if h.PRs == nil {
		writeErr(w, http.StatusServiceUnavailable, "GitHub App not configured")
		return
	}
	plans, err := deps.PlanByProject(ctx, h.Kube, names, h.Installation, h.Logger)
	if err != nil {
		h.Logger.Error("deps prs: plan", "err", err)
		writeErr(w, http.StatusInternalServerError, "list projects")
		return
	}
	failingOnly := r.URL.Query().Get("failing") == "true"

	type job struct {
		project string
		inst    int64
		repo    deps.RepoPolicy
	}
	var jobs []job
	for _, p := range names {
		for _, run := range plans[p] {
			for _, repo := range run.Repos {
				jobs = append(jobs, job{p, run.InstallationID, repo})
			}
		}
	}
	results := make([][]github.BumpPR, len(jobs))
	errs := make([]error, len(jobs))
	sem := make(chan struct{}, depsRepoFetches)
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i], errs[i] = h.PRs.ListBumpPRs(ctx, j.inst, j.repo.Owner, j.repo.Repo)
		}()
	}
	missing := make(map[int64]error)
	if h.MissingPermissions != nil {
		for _, j := range jobs {
			if _, ok := missing[j.inst]; ok {
				continue
			}
			lacks, err := h.MissingPermissions(ctx, j.inst)
			if err != nil {
				h.Logger.Warn("deps prs: check permissions", "installation", j.inst, "err", err)
			}
			missing[j.inst] = nil
			if len(lacks) > 0 {
				missing[j.inst] = deps.PermissionError(j.inst, lacks)
			}
		}
	}
	wg.Wait()

	prs := []github.BumpPR{}
	repoErrs := []depsRepoError{}
	for i, j := range jobs {
		if err := missing[j.inst]; err != nil {
			repoErrs = append(repoErrs, depsRepoError{j.project, j.repo.Owner + "/" + j.repo.Repo, err.Error()})
		}
		if errs[i] != nil {
			h.Logger.Warn("deps prs: list", "project", j.project, "repo", j.repo.Owner+"/"+j.repo.Repo, "err", errs[i])
			repoErrs = append(repoErrs, depsRepoError{j.project, j.repo.Owner + "/" + j.repo.Repo, errs[i].Error()})
			continue
		}
		for _, pr := range results[i] {
			if failingOnly && pr.State != github.BumpRed {
				continue
			}
			pr.Project = j.project
			prs = append(prs, pr)
		}
	}
	slices.SortStableFunc(prs, func(a, b github.BumpPR) int { return cmp.Compare(a.Project, b.Project) })
	writeJSON(w, http.StatusOK, map[string]any{"prs": prs, "errors": repoErrs})
}

// Run asks the leader's worker for a run of one project's repos, or of
// every project when project is empty. Instance admins only.
func (h *DepsHandler) Run(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx := r.Context()
	var body struct {
		Project string `json:"project"`
		Service string `json:"service"`
	}
	if err := decodeJSON(w, r, &body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, badBody(err, "invalid body"))
		return
	}
	if body.Service != "" && body.Project == "" {
		writeErr(w, http.StatusBadRequest, "service needs a project")
		return
	}
	if h.PRs == nil {
		writeErr(w, http.StatusServiceUnavailable, "GitHub App not configured")
		return
	}
	if !h.Settings().Enabled {
		writeErr(w, http.StatusConflict, deps.ErrDisabled.Error())
		return
	}
	if body.Project != "" {
		if _, err := h.Kube.GetKusoProject(ctx, h.Namespace, body.Project); apierrors.IsNotFound(err) {
			writeErr(w, http.StatusNotFound, "project "+body.Project+" not found")
			return
		} else if err != nil {
			h.Logger.Error("deps run: get project", "project", body.Project, "err", err)
			writeErr(w, http.StatusInternalServerError, "read project")
			return
		}
	}
	if body.Service != "" {
		svcs, err := h.Kube.ListProjectServices(ctx, "", body.Project)
		if err != nil {
			h.Logger.Error("deps run: list services", "project", body.Project, "err", err)
			writeErr(w, http.StatusInternalServerError, "read services")
			return
		}
		fqn := kube.ServiceFQN(body.Project, body.Service)
		if !slices.ContainsFunc(svcs, func(s kube.KusoService) bool { return s.Name == fqn }) {
			writeErr(w, http.StatusNotFound, "service "+body.Project+"/"+body.Service+" not found")
			return
		}
	}
	if err := deps.RequestRun(ctx, h.Kube, h.Namespace, body.Project, body.Service); err != nil {
		h.Logger.Error("deps run: request", "project", body.Project, "err", err)
		writeErr(w, http.StatusInternalServerError, "queue run: "+err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": true})
}
