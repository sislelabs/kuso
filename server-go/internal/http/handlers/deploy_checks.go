package handlers

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/fixbrief"
	"kuso/server/internal/github"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/rollout"
	"kuso/server/internal/vulnscan"
)

// DeployChecksHandler serves the deploy check verdicts and the fix brief.
type DeployChecksHandler struct {
	DB     *db.DB
	Builds *builds.Service
	// Compare lists base..head on GitHub; nil without a GitHub App.
	Compare func(ctx context.Context, installationID int64, owner, repo, base, head string) (github.CompareResult, error)
	Logger  *slog.Logger
}

func (h *DeployChecksHandler) Mount(r chi.Router) {
	r.Get("/api/projects/{project}/services/{service}/deploy-checks", h.List)
	r.Get("/api/projects/{project}/services/{service}/fix-brief", h.FixBrief)
}

// deployCheck is one verdict on the wire.
type deployCheck struct {
	ID            int64           `json:"id"`
	Service       string          `json:"service"`
	Environment   string          `json:"environment"`
	Build         string          `json:"build,omitempty"`
	PreviousBuild string          `json:"previousBuild,omitempty"`
	Image         string          `json:"image,omitempty"`
	PreviousImage string          `json:"previousImage,omitempty"`
	DeployedAt    time.Time       `json:"deployedAt"`
	ServingSince  time.Time       `json:"servingSince"`
	WindowEndsAt  time.Time       `json:"windowEndsAt"`
	State         string          `json:"state"`
	Summary       string          `json:"summary,omitempty"`
	Evidence      json.RawMessage `json:"evidence"`
	Signals       json.RawMessage `json:"signals"`
	Checks        json.RawMessage `json:"checks"`
	Guard         string          `json:"guard,omitempty"`
	GuardDetail   string          `json:"guardDetail,omitempty"`
	DecidedAt     *time.Time      `json:"decidedAt,omitempty"`
}

func toDeployCheck(v db.DeployVerdict) deployCheck {
	out := deployCheck{
		ID: v.ID, Service: v.Service, Environment: v.Env, Build: v.Build, PreviousBuild: v.PreviousBuild,
		Image: v.Image, PreviousImage: v.PreviousImage, DeployedAt: v.DeployedAt, ServingSince: v.ServingSince,
		WindowEndsAt: v.WindowEndsAt, State: v.State, Summary: v.Summary, Evidence: v.Evidence, Signals: v.Signals,
		Checks: v.Checks, Guard: v.Guard, GuardDetail: v.GuardDetail,
	}
	if !v.DecidedAt.IsZero() {
		out.DecidedAt = &v.DecidedAt
	}
	return out
}

// List: GET .../deploy-checks?env=production&limit=20, newest first. With
// no env it lists every environment's.
func (h *DeployChecksHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	project := chi.URLParam(r, "project")
	service, env, ok := h.target(ctx, w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, err := h.DB.ListDeployVerdicts(ctx, project, service, env, limit)
	if err != nil {
		h.Logger.Error("deploy checks: list", "project", project, "service", service, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	out := make([]deployCheck, 0, len(rows))
	for _, v := range rows {
		out = append(out, toDeployCheck(v))
	}
	writeJSON(w, http.StatusOK, out)
}

// target resolves the request's service and env to the names verdicts are
// stored under (an env-group copy's own name), checking access.
func (h *DeployChecksHandler) target(ctx context.Context, w http.ResponseWriter, r *http.Request) (service, env string, ok bool) {
	project := chi.URLParam(r, "project")
	if h.DB == nil {
		writeErr(w, http.StatusServiceUnavailable, "deploy checks need the database")
		return "", "", false
	}
	service, env, ok = storedEnvFilter(ctx, w, h.Builds.Kube, h.Builds.Namespace, project, chi.URLParam(r, "service"), r.URL.Query().Get("env"))
	if !ok {
		return "", "", false
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return "", "", false
	}
	if !requireParent(ctx, w, h.Builds.Kube, h.Builds.Namespace, project, service) {
		return "", "", false
	}
	return kube.ServiceShort(project, service), env, true
}

// FixBrief: GET .../fix-brief?env=production&build=<id>. What changed
// between the last good build and the first bad one, and the one thing
// to do next. Values never appear: variables are listed by name.
func (h *DeployChecksHandler) FixBrief(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	project := chi.URLParam(r, "project")
	service, env, ok := h.target(ctx, w, r)
	if !ok {
		return
	}
	if env == "" {
		env = "production"
	}
	f := fixbrief.Facts{Project: project, Service: service, Env: env, Want: r.URL.Query().Get("build")}
	summaries, err := h.buildSummaries(ctx, project, service)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	ids := make([]string, 0, len(summaries))
	for _, b := range summaries {
		ids = append(ids, b.ID)
	}
	byBuild, err := h.DB.DeployVerdictsByBuild(ctx, project, service, ids)
	if err != nil {
		h.Logger.Warn("fix brief: verdicts by build", "err", err)
	}
	for _, b := range summaries {
		fb := fixbrief.Build{ID: b.ID, Status: b.Status, Branch: b.Branch, Commit: b.CommitSha, Message: b.CommitMessage, Image: b.ImageTag,
			StartedAt: parseRFC3339(cmp.Or(b.StartedAt, b.CreatedAt))}
		if b.FailureClass != nil {
			fb.FailureKind, fb.FailureSummary = string(b.FailureClass.Kind), b.FailureClass.Summary
		}
		if fb.FailureSummary == "" && b.Status != "succeeded" {
			fb.FailureSummary = b.ErrorMessage
		}
		for _, v := range byBuild[b.ID] {
			if v.Env == env {
				fb.Verdict = v.State
			}
		}
		f.Builds = append(f.Builds, fb)
	}
	slices.SortStableFunc(f.Builds, func(a, b fixbrief.Build) int { return b.StartedAt.Compare(a.StartedAt) })
	if f.Want != "" && !slices.ContainsFunc(f.Builds, func(b fixbrief.Build) bool { return b.ID == f.Want }) {
		writeErr(w, http.StatusNotFound, "build "+f.Want+" not found for "+project+"/"+service)
		return
	}
	if latest, err := h.DB.ListDeployVerdicts(ctx, project, service, env, 1); err == nil && len(latest) == 1 {
		f.Verdict = &fixbrief.Verdict{Build: latest[0].Build, State: latest[0].State, Summary: latest[0].Summary}
	}
	ns := h.Builds.NamespaceFor(ctx, project)
	f.Rollout, f.Nodes = h.rolloutFacts(ctx, ns, project, service, env)
	// The service's history covers every environment of it.
	if claims, _ := auth.ClaimsFromContext(ctx); !claims.EnvLimited(project) {
		f.Changes = h.configChanges(ctx, project, service)
	}
	f.Addons = h.addonFacts(ctx, ns, project)
	if bad, good, _ := fixbrief.Pick(f); bad != nil && good != nil {
		f.Commits, f.Files, f.CompareNote = h.compare(ctx, ns, good, bad)
	}
	writeJSON(w, http.StatusOK, fixbrief.Make(f))
}

// buildSummaries is the service's builds, live and archived.
func (h *DeployChecksHandler) buildSummaries(ctx context.Context, project, service string) ([]buildSummary, error) {
	raw, err := h.Builds.List(ctx, project, service)
	if err != nil {
		h.Logger.Warn("fix brief: list builds", "project", project, "service", service, "err", err)
		return nil, err
	}
	out := make([]buildSummary, 0, len(raw))
	live := map[string]bool{}
	for _, b := range raw {
		out = append(out, toBuildSummary(b))
		live[b.Name] = true
	}
	records, err := h.DB.ListBuildRecords(ctx, project, service, 0)
	if err != nil {
		h.Logger.Warn("fix brief: build archive", "project", project, "service", service, "err", err)
	}
	for _, rec := range records {
		if !live[rec.BuildName] {
			out = append(out, recordToSummary(rec))
		}
	}
	// Same reading as the deployments page, so the brief's next action
	// matches the fix that page shows.
	reclassifyGenericFailures(ctx, out, func(ctx context.Context, build string) (string, error) {
		return h.DB.GetBuildLog(ctx, project, build)
	})
	explainMissingBranch(out)
	return out, nil
}

// buildDeployCheck is a build's verdict in one environment.
type buildDeployCheck struct {
	Environment string `json:"environment"`
	State       string `json:"state"`
	Summary     string `json:"summary,omitempty"`
	Guard       string `json:"guard,omitempty"`
}

// stampDeployChecks fills DeployChecks on out. Best-effort: a failed read
// leaves them out.
func (h *BuildsHandler) stampDeployChecks(ctx context.Context, project, service string, out []buildSummary) {
	if h.DB == nil || len(out) == 0 {
		return
	}
	ids := make([]string, len(out))
	for i := range out {
		ids[i] = out[i].ID
	}
	byBuild, err := h.DB.DeployVerdictsByBuild(ctx, project, service, ids)
	if err != nil {
		h.Logger.Warn("list builds: deploy checks", "project", project, "service", service, "err", err)
		return
	}
	for i := range out {
		for _, v := range byBuild[out[i].ID] {
			out[i].DeployChecks = append(out[i].DeployChecks, buildDeployCheck{Environment: v.Env, State: v.State, Summary: v.Summary, Guard: v.Guard})
		}
	}
}

func parseRFC3339(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func (h *DeployChecksHandler) rolloutFacts(ctx context.Context, ns, project, service, env string) (fixbrief.Rollout, []string) {
	nodes := []string{}
	e, err := h.Builds.Kube.ResolveServiceEnv(ctx, ns, project, service, env)
	if err != nil || h.Builds.Kube.Cache == nil {
		return fixbrief.Rollout{}, nodes
	}
	pods, ok := h.Builds.Kube.Cache.ListPodsByInstance(ns, e.Name)
	if !ok {
		return fixbrief.Rollout{}, nodes
	}
	dep, _ := h.Builds.Kube.Cache.GetDeployment(ns, e.Name)
	facts := rollout.Analyze(pods, e.Spec.Healthcheck, rollout.DeadlineExceeded(dep), time.Now())
	out := fixbrief.Rollout{Failing: facts.Failing, Cause: facts.Cause, Image: facts.NewImage}
	seen := map[string]bool{}
	for _, p := range pods {
		if n := p.Spec.NodeName; n != "" && !seen[n] {
			seen[n] = true
			nodes = append(nodes, n)
		}
		if p.Name == facts.NewPod {
			out.Node = p.Spec.NodeName
		}
	}
	// The env's image is the tag alone in build summaries.
	out.Image = rollout.ImageTag(out.Image)
	slices.Sort(nodes)
	return out, nodes
}

func (h *DeployChecksHandler) configChanges(ctx context.Context, project, service string) []fixbrief.Change {
	revs, err := h.DB.ListRevisions(ctx, project, "service", service, 50)
	if err != nil {
		h.Logger.Warn("fix brief: revisions", "err", err)
		return nil
	}
	out := make([]fixbrief.Change, 0, len(revs))
	for _, rev := range revs {
		out = append(out, fixbrief.Change{At: rev.CreatedAt, Actor: rev.Actor, Summary: rev.Summary, Names: projects.RevisionChangedKeys(rev.Snapshot)})
	}
	return out
}

func (h *DeployChecksHandler) addonFacts(ctx context.Context, ns, project string) []fixbrief.Addon {
	addons, err := h.Builds.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil
	}
	states, err := vulnscan.LoadAddonUpdateStates(ctx, h.DB)
	if err != nil {
		states = nil
	}
	out := make([]fixbrief.Addon, 0, len(addons))
	for _, a := range addons {
		x := fixbrief.Addon{Name: strings.TrimPrefix(a.Name, project+"-"), Kind: a.Spec.Kind, Version: a.Spec.Version}
		if st, ok := states[a.Namespace+"/"+a.Name]; ok {
			x.Image, x.UpdatedAt = st.Image, st.AppliedAt
		}
		out = append(out, x)
	}
	return out
}

// compare lists the commits and files between the two builds on GitHub.
func (h *DeployChecksHandler) compare(ctx context.Context, ns string, good, bad *fixbrief.Build) ([]fixbrief.Commit, []string, string) {
	commits, files := []fixbrief.Commit{}, []string{}
	if good.Commit == "" || bad.Commit == "" || good.Commit == bad.Commit {
		return commits, files, "no commit range: the builds don't both name a commit"
	}
	if h.Compare == nil {
		return commits, files, "commits unavailable: no GitHub App is connected"
	}
	facts, err := h.Builds.BuildFacts(ctx, ns, bad.ID)
	if err != nil || !facts.HasTarget || facts.Target.Owner == "" {
		return commits, files, "commits unavailable: only GitHub repos behind the App are compared"
	}
	res, err := h.Compare(ctx, facts.Target.InstallationID, facts.Target.Owner, facts.Target.Repo, good.Commit, bad.Commit)
	if err != nil {
		return commits, files, "commits unavailable: " + err.Error()
	}
	for _, c := range res.Commits {
		commits = append(commits, fixbrief.Commit{SHA: c.SHA, Message: c.Message, Author: c.Author})
	}
	return commits, append(files, res.Files...), ""
}
