package handlers

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
)

// BuildsHandler exposes the build list + trigger routes for a service.
type BuildsHandler struct {
	Svc    *builds.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
}

// Mount registers builds routes onto the given chi router.
func (h *BuildsHandler) Mount(r chi.Router) {
	r.Get("/api/projects/{project}/services/{service}/builds", h.List)
	r.Post("/api/projects/{project}/services/{service}/builds", h.Create)
	// One-click rollback: re-point the production env at a previous
	// successful build's image. The user picks the build by name (CR
	// name); we patch spec.image to that build's image tag.
	r.Post("/api/projects/{project}/services/{service}/builds/{build}/rollback", h.Rollback)
	// Cancel an in-flight build: marks it cancelled + tears down the
	// kaniko Job. Coolify-equivalent: lets the user unjam a wedged build
	// without ssh. Returns 400 if the build is already in a terminal
	// phase (succeeded/failed/cancelled) — there's nothing to stop.
	r.Post("/api/projects/{project}/services/{service}/builds/{build}/cancel", h.Cancel)
	r.Post("/api/projects/{project}/services/{service}/builds/{build}/retry-release", h.RetryRelease)
	r.Post("/api/projects/{project}/services/{service}/restart", h.Restart)
	// Project-scoped "latest build per service" — used by the canvas
	// to color service nodes by their pending/failed/succeeded build
	// status without N round-trips. Returns a map keyed by short
	// service name.
	r.Get("/api/projects/{project}/builds/latest", h.LatestPerService)
	r.Get("/api/projects/{project}/services/{service}/env-example", h.EnvExample)
	r.Get("/api/projects/{project}/services/{service}/branches", h.Branches)
}

// LatestPerService returns {<serviceShortName>: buildSummary} for the
// project. Newest build wins per service; services with no builds are
// omitted from the map.
//
// Why "short" name (e.g. "hello") vs the FQ "<proj>-<svc>": the canvas
// already has the short name on each node and looking it up by the
// fully-qualified form means stripping the project prefix client-side.
// Doing the strip server-side keeps the consumer dumb.
func (h *BuildsHandler) LatestPerService(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := buildsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	// Env-aware filter (B1.2 from v0.17.0 audit). Pre-fix the handler
	// returned the newest build globally per service, so a staging
	// build that landed after a production build masked production's
	// status on the canvas. Now an `?env=<name>` query param filters
	// to the env-group's branch (production = the project's default
	// branch; staging = `staging` by convention; preview-pr-N = the
	// matching pr-N build). Empty env = legacy "newest globally"
	// behaviour preserved for any external caller that hasn't been
	// updated.
	envFilter := r.URL.Query().Get("env")

	raw, err := h.Svc.List(ctx, project, "")
	if err != nil {
		h.fail(w, "list project builds", err)
		return
	}
	// Build the branch-allow predicate, per service. Production uses
	// the project's default branch; preview-pr-N looks up each
	// service's env CR and uses its spec.branch (the PR's head ref);
	// custom envs (staging, qa, ...) use the env CR's branch when set
	// or fall back to matching the env name as the branch.
	//
	// Per-service because different services within the same env can
	// (in theory) track different branches — buildAllowedByService
	// caches the answer per service FQN so we make at most one env
	// fetch per service in the loop, not N×M.
	type predFn func(branch string) bool
	allowAny := func(_ string) bool { return true }
	// Archived build rows outlive their service. Only report services
	// that exist, so a deleted service's old failed build doesn't show
	// on a healthy project. A listing error keeps the old behaviour.
	liveBranches, lerr := h.Svc.LiveServiceBranches(ctx, project)
	if lerr != nil {
		h.Logger.Warn("latest builds: list services", "project", project, "err", lerr)
		liveBranches = nil
	}
	ns := h.Svc.NamespaceFor(ctx, project)
	// Production follows each service's own deploy branch (the service
	// repo's default branch, else the project's). Cache: serviceFQN →
	// predicate.
	serviceBranchAllowed := map[string]predFn{}
	resolveForService := func(serviceFQN string) predFn {
		if envFilter == "" {
			return allowAny
		}
		if cached, ok := serviceBranchAllowed[serviceFQN]; ok {
			return cached
		}
		if envFilter == "production" {
			expect, ok := liveBranches[strings.TrimPrefix(serviceFQN, project+"-")]
			if !ok {
				expect = h.Svc.DefaultBranchFor(ctx, project, strings.TrimPrefix(serviceFQN, project+"-"))
			}
			pred := func(b string) bool { return b == expect || b == "" }
			serviceBranchAllowed[serviceFQN] = pred
			return pred
		}
		envName := serviceFQN + "-" + envFilter
		env, _ := h.Svc.Kube.GetKusoEnvironment(ctx, ns, envName)
		var pred predFn
		if env != nil && env.Spec.Branch != "" {
			expect := env.Spec.Branch
			pred = func(b string) bool { return b == expect || b == "" }
		} else {
			// Env CR missing or branch unset — fall back to matching
			// the env name as the branch (staging env tracking the
			// "staging" branch is the common case).
			expect := envFilter
			pred = func(b string) bool { return b == expect || b == "" }
		}
		serviceBranchAllowed[serviceFQN] = pred
		return pred
	}
	// Newest-first ordering already enforced by Service.List, so the
	// first matching build we see for a given service IS the latest.
	seen := map[string]bool{}
	out := map[string]buildSummary{}
	for _, b := range raw {
		fq := b.Spec.Service
		short := fq
		if prefix := project + "-"; len(fq) > len(prefix) && fq[:len(prefix)] == prefix {
			short = fq[len(prefix):]
		}
		if seen[short] {
			continue
		}
		pred := resolveForService(fq)
		if !pred(b.Spec.Branch) {
			continue
		}
		if t := b.Annotations[builds.AnnTargetEnv]; envFilter != "" && t != "" && t != envFilter {
			continue
		}
		seen[short] = true
		out[short] = toBuildSummary(b)
	}
	// Backfill from the archive for services whose live CRs the 24h
	// retention sweep already deleted (mirrors the per-service List
	// handler). Without this the canvas loses the latest-build badge +
	// commit chip the morning after a deploy day and decays to "env
	// created Nd ago". Best-effort: an archive read failure still
	// returns the live results.
	if h.DB != nil {
		records, rerr := h.DB.LatestProjectBuildRecords(ctx, project)
		if rerr != nil {
			h.Logger.Warn("latest builds: archive read", "project", project, "err", rerr)
		} else {
			backfillLatestFromArchive(out, records, project, func(serviceFQN, branch string) bool {
				return resolveForService(serviceFQN)(branch)
			})
		}
	}
	if liveBranches != nil {
		for short := range out {
			if _, ok := liveBranches[short]; !ok {
				delete(out, short)
			}
		}
	}
	h.stampLiveBuilds(ctx, project, ns, envFilter, out, raw)
	// Stamp queue positions on any queued latest-builds so the canvas
	// can mirror the deployments tab's "QUEUED #N" badge.
	if len(out) > 0 {
		flat := make([]buildSummary, 0, len(out))
		keys := make([]string, 0, len(out))
		for k, v := range out {
			keys = append(keys, k)
			flat = append(flat, v)
		}
		stampQueuePositions(ctx, h.Svc, flat)
		stampStalls(ctx, h.Svc, raw, flat)
		for i, k := range keys {
			out[k] = flat[i]
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// stampLiveBuilds sets Live on each latest-build summary whose service's
// env (in the requested group) runs a different build, e.g. after a
// rollback or when the newest build failed. The canvas showed the latest
// build's commit as if it were serving. Best-effort: an env list error
// leaves the summaries as they are.
func (h *BuildsHandler) stampLiveBuilds(ctx context.Context, project, ns, envFilter string, out map[string]buildSummary, raw []kube.KusoBuild) {
	if len(out) == 0 || h.Svc.Kube == nil {
		return
	}
	group := envFilter
	if group == "" {
		group = "production"
	}
	envs, err := h.Svc.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		h.Logger.Warn("latest builds: list envs", "project", project, "err", err)
		return
	}
	liveName := map[string]string{}
	for i := range envs {
		if envs[i].Labels[kube.LabelEnv] != group {
			continue
		}
		if b := envs[i].Annotations[kube.AnnPromotedBuild]; b != "" {
			liveName[envs[i].Labels[kube.LabelService]] = b
		}
	}
	shortOf := func(s string) string { return strings.TrimPrefix(s, project+"-") }
	for short, latest := range out {
		name := liveName[short]
		if name == "" || name == latest.ID {
			continue
		}
		var history []buildSummary
		seen := map[string]bool{}
		for _, b := range raw {
			if shortOf(b.Spec.Service) == short {
				history = append(history, toBuildSummary(b))
				seen[b.Name] = true
			}
		}
		if h.DB != nil {
			records, err := h.DB.ListBuildRecords(ctx, project, short, 0)
			if err != nil {
				h.Logger.Warn("latest builds: archive read", "project", project, "service", short, "err", err)
			}
			for _, rec := range records {
				if !seen[rec.BuildName] {
					history = append(history, recordToSummary(rec))
				}
			}
		}
		latest.Live = liveBuildFor(name, history)
		out[short] = latest
	}
}

// liveBuildRef is the build an env actually runs, when it isn't the
// latest build.
type liveBuildRef struct {
	ID        string `json:"id"`
	Branch    string `json:"branch,omitempty"`
	CommitSha string `json:"commitSha,omitempty"`
	Ref       string `json:"ref,omitempty"`
	// RolledBack: a newer successful build of the same branch exists, so
	// the env was pinned back to this one and the next deploy replaces it.
	RolledBack bool `json:"rolledBack,omitempty"`
}

// liveBuildFor describes build name from history (one service's builds,
// newest first). A build missing from history (archive aged out) still
// yields its id.
func liveBuildFor(name string, history []buildSummary) *liveBuildRef {
	ref := &liveBuildRef{ID: name}
	idx := -1
	for i := range history {
		if history[i].ID == name {
			idx = i
			ref.Branch, ref.CommitSha, ref.Ref = history[i].Branch, history[i].CommitSha, history[i].Ref
			break
		}
	}
	if idx < 0 {
		return ref
	}
	for _, b := range history[:idx] {
		if b.Status == "succeeded" && b.Branch == ref.Branch {
			ref.RolledBack = true
			break
		}
	}
	return ref
}

// backfillLatestFromArchive fills services missing from `out` with their
// newest branch-matching archived build. `records` must be newest-first
// (LatestProjectBuildRecords order); the first hit per service wins. A
// service already in `out` (live CR) is never overwritten — the CR is
// the fresher source. Record.Service is the short name, but tolerate a
// project-prefixed form for robustness.
func backfillLatestFromArchive(out map[string]buildSummary, records []db.BuildRecord, project string, branchAllowed func(serviceFQN, branch string) bool) {
	for _, rec := range records {
		short := rec.Service
		if prefix := project + "-"; len(short) > len(prefix) && short[:len(prefix)] == prefix {
			short = short[len(prefix):]
		}
		if _, ok := out[short]; ok {
			continue
		}
		if !branchAllowed(project+"-"+short, rec.Branch) {
			continue
		}
		out[short] = recordToSummary(rec)
	}
}

func (h *BuildsHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := buildsCtx(r)
	defer cancel()
	project, service, build := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "build")
	if !requireEnvScope(ctx, w, project, func(ctx context.Context) ([]string, error) {
		return h.Svc.BuildTargets(ctx, project, service, build, true)
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	err := h.Svc.Cancel(ctx, project, service, build)
	if err != nil {
		h.fail(w, "cancel build", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// rollbackRequest is the optional rollback body. env may also come from
// ?env= (the pre-body contract); force skips the same-branch check.
type rollbackRequest struct {
	Env   string `json:"env,omitempty"`
	Force bool   `json:"force,omitempty"`
}

func (h *BuildsHandler) Rollback(w http.ResponseWriter, r *http.Request) {
	var req rollbackRequest
	if r.ContentLength > 0 {
		if err := decodeStrict(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
			return
		}
	}
	if q := r.URL.Query().Get("env"); q != "" {
		req.Env = q
	}
	if r.URL.Query().Get("force") == "true" {
		req.Force = true
	}
	ctx, cancel := buildsCtx(r)
	defer cancel()
	project, service, build := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "build")
	service, req.Env = h.Svc.EnvTarget(ctx, project, service, req.Env)
	if !requireEnvScope(ctx, w, project, envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
		return h.Svc.ResolveEnv(ctx, project, service, req.Env)
	})) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if req.Force && envConfined(ctx, project) {
		writeErr(w, http.StatusForbidden, "forbidden: access limited to environments can't force a rollback across branches")
		return
	}
	if req.Force && !callerCanReadSecrets(ctx, h.DB, project) {
		writeErr(w, http.StatusForbidden, "forbidden: a forced rollback across branches requires the project admin role, because it runs another branch's code with the environment's secrets. Roll back to a build of the branch the environment deploys instead")
		return
	}
	out, err := h.Svc.Rollback(ctx, project, service, req.Env, build, builds.RollbackOptions{
		Force: req.Force,
		Actor: actorName(ctx),
	})
	if err != nil && !errors.Is(err, builds.ErrFollowersBehind) {
		h.fail(w, "rollback build", err)
		return
	}
	// The environment rolled back either way: it is audited before saying
	// what did not follow it.
	if h.Audit != nil {
		env := req.Env
		if env == "" {
			env = "production"
		}
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "build.rollback",
			Pipeline: project,
			Phase:    env,
			App:      service,
			Resource: "build",
			Message:  fmt.Sprintf("rolled %s back to build %s (env CR %s, force=%v)", env, build, out.Name, req.Force),
		})
	}
	if err != nil {
		h.fail(w, "rollback build", err)
		return
	}
	maskEnvIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

func buildsCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 10*time.Second)
}

// buildSummary is the wire shape returned to the React client. It's a
// thin projection of KusoBuild that exposes a stable `id` (the CR
// name) and pulls a few status fields out of the unstructured map so
// the frontend doesn't need to know about kube internals.
type buildSummary struct {
	// repo is the registry repository of the image, for matching only.
	repo        string
	ID          string `json:"id"`
	ServiceName string `json:"serviceName"`
	Branch      string `json:"branch,omitempty"`
	// CommitSha is set only when the build's ref is a real commit. A
	// manual build without GitHub branch resolution carries a synthetic
	// "<branch>-<nonce>" ref, which read as a SHA in every UI; that ref
	// is in Ref.
	CommitSha     string `json:"commitSha,omitempty"`
	Ref           string `json:"ref,omitempty"`
	CommitMessage string `json:"commitMessage,omitempty"`
	ImageTag      string `json:"imageTag,omitempty"`
	Status        string `json:"status"`
	StartedAt     string `json:"startedAt,omitempty"`
	FinishedAt    string `json:"finishedAt,omitempty"`
	// CreatedAt is the CR's creation time, set for live builds only. A
	// queued build, or one that failed before it started, has no
	// StartedAt; this is what still ranks it as the newest.
	CreatedAt       string `json:"createdAt,omitempty"`
	TriggeredBy     string `json:"triggeredBy,omitempty"`     // user|webhook|api|system
	TriggeredByUser string `json:"triggeredByUser,omitempty"` // username for source=user
	// ErrorMessage is the extracted failure cause for status=failed
	// builds. archiveLogs.extractFailureReason regex-scans the build's
	// tail logs and stamps the hit (or the kubelet's terminated reason
	// — OOMKilled, exit code, eviction) onto kuso.sislelabs.com/build-
	// message. The Deployments-tab UI renders it as a sticky red banner
	// above the log viewer so users don't have to hand-grep 200-600
	// lines of kaniko noise to find "why".
	ErrorMessage string `json:"errorMessage,omitempty"`
	// FailureClass is the parsed failure classification for status=failed
	// builds: the kind, the overlay tab to route to, a human summary, and
	// — when kuso recognises the failure — an actionable Remediation with
	// a copy-pasteable fix. Stamped on the CR as JSON by builds.markFailed;
	// nil for non-failed builds or builds from before the field existed.
	FailureClass *failures.Classification `json:"failureClass,omitempty"`
	// QueuePosition is the build's 1-based place in the cluster-wide
	// build queue, present only while status=queued. Ordered by CR
	// creation time (see builds.Service.QueuePositions for the exact
	// semantics vs the dispatcher's round-robin promote order). 0 /
	// absent = not queued, or position unknown.
	QueuePosition int `json:"queuePosition,omitempty"`
	// PromoteHold is the atomic same-repo promotion gate's hold reason
	// (builds/promotion_group.go): the Job succeeded but the image is
	// not promoted until every same-repo sibling build of the same
	// commit is green. Present only while held.
	PromoteHold string `json:"promoteHold,omitempty"`
	// Live is the build the env actually runs when it differs from this
	// one. Set by LatestPerService only.
	Live *liveBuildRef `json:"live,omitempty"`
	// LiveEnvs names the env groups this build is currently promoted to
	// (the env's promoted-build annotation). Set by List only.
	LiveEnvs []string `json:"liveEnvs,omitempty"`
	// PromotedFrom is the env-group copy ("web-staging") a build was made
	// for, when it is in this service's list because one of its envs runs
	// or ran it by promotion. Set by List only.
	PromotedFrom string `json:"promotedFrom,omitempty"`
	// ServingEnvs names the env groups whose ready pods run this build:
	// a promotion whose rollout fails is in LiveEnvs but not here. null
	// when the server has no pod information. Set by List only.
	ServingEnvs []string `json:"servingEnvs"`
	// WaitingFor names what a queued build waits on beyond the queue
	// (e.g. "GitHub CI checks").
	WaitingFor string `json:"waitingFor,omitempty"`
	// NotPromotedReason explains a succeeded build that reached no env.
	NotPromotedReason string `json:"notPromotedReason,omitempty"`
	// CancelReason is the recorded reason of a cancelled build.
	CancelReason string `json:"cancelReason,omitempty"`
	// ReleaseJob + ReleaseLogTail describe a release-failed build's
	// release hook: the Job name and up to 200 redacted log lines.
	ReleaseJob     string `json:"releaseJob,omitempty"`
	ReleaseLogTail string `json:"releaseLogTail,omitempty"`
	// Stalled explains an in-flight build whose pod hasn't started a
	// minute in (unschedulable, builder image pull failure, …).
	Stalled *builds.Stall `json:"stalled,omitempty"`
	// DeployChecks are the deploy check verdicts of the build, one per
	// environment it went live in. Set by List only.
	DeployChecks []buildDeployCheck `json:"deployChecks,omitempty"`
}

// stampStalls fills Stalled on in-flight summaries from their live CRs.
func stampStalls(ctx context.Context, svc *builds.Service, raw []kube.KusoBuild, out []buildSummary) {
	stalls := svc.Stalls(ctx, raw, time.Now())
	if len(stalls) == 0 {
		return
	}
	for i := range out {
		if st, ok := stalls[out[i].ID]; ok && (out[i].Status == "pending" || out[i].Status == "running") {
			out[i].Stalled = st
		}
	}
}

// stampQueuePositions fills QueuePosition on any queued summaries in
// out. The extra kube list only happens when the response actually
// contains a queued build — the common all-terminal case pays nothing.
func stampQueuePositions(ctx context.Context, svc *builds.Service, out []buildSummary) {
	hasQueued := false
	for i := range out {
		if out[i].Status == "queued" {
			hasQueued = true
			break
		}
	}
	if !hasQueued {
		return
	}
	pos := svc.QueuePositions(ctx)
	for i := range out {
		if out[i].Status == "queued" {
			out[i].QueuePosition = pos[out[i].ID]
		}
	}
}

var commitSHARe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

func commitSHAOnly(ref string) string {
	if commitSHARe.MatchString(ref) {
		return ref
	}
	return ""
}

func toBuildSummary(b kube.KusoBuild) buildSummary {
	out := buildSummary{
		ID:          b.Name,
		ServiceName: b.Spec.Service,
		Branch:      b.Spec.Branch,
		CommitSha:   commitSHAOnly(b.Spec.Ref),
		Ref:         b.Spec.Ref,
	}
	if b.Spec.Image != nil {
		out.ImageTag = b.Spec.Image.Tag
		out.repo = b.Spec.Image.Repository
	}
	if !b.CreationTimestamp.IsZero() {
		out.CreatedAt = b.CreationTimestamp.UTC().Format(time.RFC3339)
	}
	// Phase + timing live on annotations because helm-operator
	// rewrites .status on every reconcile. The legacy .status.phase
	// fallback covers CRs created before v0.6.3 — see builds.buildPhase
	// for the source of truth.
	if b.Annotations != nil {
		if v, ok := b.Annotations["kuso.sislelabs.com/build-phase"]; ok {
			out.Status = v
		}
		if v, ok := b.Annotations["kuso.sislelabs.com/build-started-at"]; ok {
			out.StartedAt = v
		}
		if v, ok := b.Annotations["kuso.sislelabs.com/build-completed-at"]; ok {
			out.FinishedAt = v
		}
		if v, ok := b.Annotations["kuso.sislelabs.com/build-triggered-by"]; ok {
			out.TriggeredBy = v
		}
		if v, ok := b.Annotations["kuso.sislelabs.com/build-triggered-by-user"]; ok {
			out.TriggeredByUser = v
		}
		if v, ok := b.Annotations["kuso.sislelabs.com/promote-hold"]; ok {
			out.PromoteHold = v
		}
		if v, ok := b.Annotations["kuso.sislelabs.com/build-commit-message"]; ok {
			out.CommitMessage = v
		}
		// build-message is the extracted failure cause. Only meaningful
		// for terminal failed/cancelled phases; succeeded builds may
		// also stamp this (e.g. cancelled-then-cleaned) but the UI gates
		// on status=failed.
		if v, ok := b.Annotations["kuso.sislelabs.com/build-message"]; ok {
			out.ErrorMessage = v
		}
		// Parse the persisted failure classification (kind + remediation).
		// Best-effort: a malformed/absent value just leaves FailureClass
		// nil and the UI falls back to ErrorMessage + logs.
		if v, ok := b.Annotations["kuso.sislelabs.com/build-classification"]; ok && v != "" {
			var c failures.Classification
			if err := json.Unmarshal([]byte(v), &c); err == nil && c.Kind != "" {
				out.FailureClass = &c
			}
		}
	}
	if out.Status == "" && b.Status != nil {
		if s, ok := b.Status["phase"].(string); ok {
			out.Status = s
		}
		if s, ok := b.Status["startedAt"].(string); ok {
			out.StartedAt = s
		}
		if s, ok := b.Status["finishedAt"].(string); ok {
			out.FinishedAt = s
		}
	}
	if out.Status == "" {
		out.Status = "pending"
	}
	out.WaitingFor = builds.WaitingFor(&b)
	switch out.Status {
	case "cancelled":
		out.CancelReason = out.ErrorMessage
	case "release-failed":
		out.ReleaseJob = b.Annotations[builds.AnnReleaseJob]
		out.ReleaseLogTail = b.Annotations[builds.AnnReleaseLogTail]
	case "succeeded":
		if b.Spec.DryRun {
			out.NotPromotedReason = "dry run: image was not pushed or promoted"
		}
	}
	// Fallback: a running build that hasn't had its build-started-at
	// annotation stamped yet (kaniko Job hasn't gone Active) still
	// has a CR creationTimestamp. Use that as the lower bound so the
	// deployments panel can render an elapsed timer instead of "—".
	//
	// Scoped to running ONLY — for queued/pending we deliberately
	// leave startedAt empty. A queued build that sat 10 minutes
	// behind another should not display "10m duration" because it
	// hasn't actually started any work yet.
	if out.StartedAt == "" && out.Status == "running" {
		if !b.CreationTimestamp.IsZero() {
			out.StartedAt = b.CreationTimestamp.UTC().Format(time.RFC3339)
		}
	}
	return out
}

// List returns the builds for a service, newest first. It unions the
// live KusoBuild CRs with the durable BuildRecord archive so the
// Deployments tab still shows past builds after the retention cleanup
// deletes their CRs. A live CR always wins over an archived record with
// the same build name (it's the fresher source — phase may have
// advanced since the archive snapshot). CRs are inherently newest, so
// they sort to the top; archived-only records follow, ordered by the
// archive's createdAt DESC.
//
// Pagination + truncation signal (agent-use W4): the wire shape is a
// bare JSON array and MUST stay that way, so "was this cut?" is
// signalled out-of-band:
//
//	?limit=N&offset=M         — window over the assembled newest-first list
//	X-Kuso-Truncated: true    — rows exist beyond the returned window
//	X-Kuso-Next-Offset: <n>   — pass as ?offset= for the next page
//
// No ?limit= keeps the legacy full response (no truncation headers).
// Depth is bounded either way: the archive backfill reads at most the
// newest 100 archived rows (db.buildRecordCap), the same bound the
// un-paginated response always had — offset paging cannot reach older
// history than live CRs + that cap.
func (h *BuildsHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := buildsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	limitQ, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offsetQ, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if !requireParent(ctx, w, h.Svc.Kube, h.Svc.Namespace, project, service) {
		return
	}
	raw, err := h.Svc.List(ctx, project, service)
	if err != nil {
		h.fail(w, "list builds", err)
		return
	}
	out := make([]buildSummary, 0, len(raw))
	live := make(map[string]bool, len(raw))
	for _, b := range raw {
		out = append(out, toBuildSummary(b))
		live[b.Name] = true
	}
	// Backfill from the archive: any record whose CR is gone. Best-effort
	// — if the DB read fails we still return the live builds rather than
	// erroring the whole tab. h.DB may be nil in stripped test wiring.
	if h.DB != nil {
		records, rerr := h.DB.ListBuildRecords(ctx, project, service, 0) // 0 → default cap
		if rerr != nil {
			h.Logger.Warn("list builds: archive read", "project", project, "service", service, "err", rerr)
		} else {
			for _, rec := range records {
				if live[rec.BuildName] {
					continue // live CR is authoritative
				}
				out = append(out, recordToSummary(rec))
			}
		}
	}
	stampQueuePositions(ctx, h.Svc, out)
	stampStalls(ctx, h.Svc, raw, out)
	if idx, ierr := h.Svc.PromotionIndex(ctx, project, service); ierr != nil {
		h.Logger.Warn("list builds: promotion index", "project", project, "service", service, "err", ierr)
	} else {
		out = mergeByTime(out, h.promotedCopyBuilds(ctx, project, service, idx, out))
		stampPromotion(out, idx)
	}
	out, truncated, next := paginateBuildSummaries(out, limitQ, offsetQ)
	if h.DB != nil {
		reclassifyGenericFailures(ctx, out, func(ctx context.Context, build string) (string, error) {
			return h.DB.GetBuildLog(ctx, project, build)
		})
	}
	explainMissingBranch(out)
	h.stampDeployChecks(ctx, project, service, out)
	if truncated {
		setTruncationHeaders(w, headerNextOffset, strconv.Itoa(next))
	}
	writeJSON(w, http.StatusOK, out)
}

// stampPromotion fills LiveEnvs, and NotPromotedReason for green builds
// that are live nowhere because no env deploys their branch.
func stampPromotion(out []buildSummary, idx *builds.PromotionIndex) {
	tags := make([]builds.BuildTag, len(out))
	for i := range out {
		tags[i] = builds.BuildTag{Name: out[i].ID, Tag: out[i].ImageTag, Succeeded: out[i].Status == "succeeded"}
	}
	serving := idx.ServingEnvs(tags)
	for i := range out {
		out[i].LiveEnvs = idx.LiveEnvs(out[i].ID)
		if serving != nil {
			out[i].ServingEnvs = append([]string{}, serving[out[i].ID]...)
		}
		if out[i].Status == "succeeded" && len(out[i].LiveEnvs) == 0 && out[i].NotPromotedReason == "" {
			out[i].NotPromotedReason = idx.NotPromotedReason(out[i].Branch)
		}
	}
}

// paginateBuildSummaries windows the assembled newest-first build list.
// limit<=0 means "no windowing" (the legacy full response); a negative
// offset is treated as 0. truncated reports whether rows exist beyond
// the returned window; next is the offset of the first row NOT
// returned (only meaningful when truncated). Kept as a pure function
// so the windowing contract is unit-testable without handler wiring.
func paginateBuildSummaries(out []buildSummary, limit, offset int) (page []buildSummary, truncated bool, next int) {
	if offset < 0 {
		offset = 0
	}
	if offset >= len(out) && offset > 0 {
		return []buildSummary{}, false, 0
	}
	if limit <= 0 {
		return out[offset:], false, 0
	}
	end := offset + limit
	if end >= len(out) {
		return out[offset:], false, 0
	}
	return out[offset:end], true, end
}

// recordToSummary maps an archived db.BuildRecord to the same wire shape
// a live CR produces, so the client can't tell a backfilled build from
// a live one.
func recordToSummary(r db.BuildRecord) buildSummary {
	return buildSummary{
		repo:            builds.ServiceRepo(r.Project, cmp.Or(r.BuiltAs, r.Service)),
		ID:              r.BuildName,
		ServiceName:     r.Service,
		Branch:          r.Branch,
		CommitSha:       commitSHAOnly(r.CommitSha),
		Ref:             r.CommitSha,
		CommitMessage:   r.CommitMessage,
		ImageTag:        r.ImageTag,
		Status:          r.Status,
		StartedAt:       r.StartedAt,
		FinishedAt:      r.FinishedAt,
		TriggeredBy:     r.TriggeredBy,
		TriggeredByUser: r.TriggeredByUser,
		ErrorMessage:    r.ErrorMessage,
	}
}

// Create triggers a new build for the service. Body: {branch?, ref?}.
func (h *BuildsHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req builds.CreateBuildRequest
	// Empty body is legitimate: caller wants a build of the default
	// branch with synthetic ref.
	if r.ContentLength > 0 {
		if err := decodeStrict(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
			return
		}
	}
	ctx, cancel := buildsCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	if req.Env != "" {
		service, req.Env = h.Svc.EnvTarget(ctx, project, service, req.Env)
	}
	if !requireEnvScope(ctx, w, project, func(ctx context.Context) ([]string, error) {
		return h.Svc.CreateTargets(ctx, project, service, req)
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	// Stamp trigger context: who clicked Redeploy. The github webhook
	// dispatcher fills its own (source=webhook); requests with no
	// auth claims (shouldn't happen post-requireProjectAccess but is
	// defensive) fall back to source=api.
	if claims, ok := auth.ClaimsFromContext(ctx); ok && claims != nil {
		req.TriggeredBy = "user"
		req.TriggeredByUser = claims.Username
	} else {
		req.TriggeredBy = "api"
	}
	req.TrackedBranchOnly = envConfined(ctx, project) || !callerCanReadSecrets(ctx, h.DB, project)
	out, err := h.Svc.CreateWithOutcome(ctx, project, service, req)
	if err != nil {
		h.fail(w, "create build", err)
		return
	}
	status, body := createBuildResponse(out)
	writeJSON(w, status, body)
}

// createBuildBody is the trigger response: the build plus whether it was
// newly created. Existing=true means the trigger coalesced into an
// in-flight build for the same service+branch — callers must not report
// it as a fresh start.
type createBuildBody struct {
	buildSummary
	Existing bool `json:"existing"`
}

func createBuildResponse(out builds.CreateOutcome) (int, createBuildBody) {
	body := createBuildBody{Existing: out.Existing}
	if out.Build != nil {
		body.buildSummary = toBuildSummary(*out.Build)
	}
	if out.Existing {
		return http.StatusOK, body
	}
	return http.StatusCreated, body
}

func (h *BuildsHandler) fail(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, builds.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, builds.ErrNotFound, "build"))
	case errors.Is(err, builds.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, builds.ErrForbidden):
		writeErr(w, http.StatusForbidden, "forbidden: "+strings.TrimPrefix(err.Error(), builds.ErrForbidden.Error()+": "))
	case errors.Is(err, builds.ErrConflict):
		// Pass the conflict message through so the UI can show
		// "build already in flight" instead of a bare 409.
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, builds.ErrFollowersBehind):
		h.Logger.Warn("builds handler", "op", op, "err", err)
		writeErr(w, http.StatusServiceUnavailable, builds.ErrFollowersBehind.Error())
	case errors.Is(err, builds.ErrGitHubUnavailable):
		h.Logger.Warn("builds handler", "op", op, "err", err)
		writeErr(w, http.StatusServiceUnavailable, builds.ErrGitHubUnavailable.Error())
	case errors.Is(err, kube.ErrProjectDeleting):
		writeErr(w, http.StatusConflict, kube.ErrProjectDeleting.Error())
	case errors.Is(err, kube.ErrEnvInBin):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		h.Logger.Error("builds handler", "op", op, "err", err)
		if writeTimedOut(w, err) {
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}
