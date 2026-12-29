package handlers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/auth"
	"kuso/server/internal/backuphealth"
	"kuso/server/internal/db"
	"kuso/server/internal/failures"
	"kuso/server/internal/forecast"
	"kuso/server/internal/health"
	"kuso/server/internal/hostcheck"
	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/needs"
	"kuso/server/internal/notify"
	"kuso/server/internal/platformdrift"
	"kuso/server/internal/playbooks"
	"kuso/server/internal/podreason"
	"kuso/server/internal/podusage"
	"kuso/server/internal/projects"
	"kuso/server/internal/runs"
	"kuso/server/internal/serverstate"
	"kuso/server/internal/snapshot"
	"kuso/server/internal/version"
)

// needsSnapshot is the instance-wide list before it is narrowed to one
// caller, shared by every caller for needsFresh.
type needsSnapshot struct {
	items   []needs.Item
	partial []string
}

const (
	needsFresh    = 30 * time.Second
	needsMax      = 5 * time.Minute
	needsBudget   = 45 * time.Second
	buildLookBack = 14 * 24 * time.Hour
	// tokenWarn: an API token this close to expiry is worth renewing.
	tokenWarn = 7 * 24 * time.Hour
	// sandboxWarn: a sandbox this close to its end is worth extending.
	sandboxWarn = time.Hour
	// diskShowWithin: disks forecast to fill further out stay off the list.
	diskShowWithin = 30
	diskFullPct    = 85
)

// MountNeeds registers the "Needs you" list, the fix playbooks, cost and
// capacity routes.
func (h *ProjectsHandler) MountNeeds(r chi.Router) {
	r.Get("/api/needs", h.GetNeeds)
	r.Post("/api/needs/{id}/dismiss", h.DismissNeed)
	r.Delete("/api/needs/{id}/dismiss", h.RestoreNeed)
	r.Get("/api/fixes", h.ListFixes)
	r.Post("/api/projects/{project}/fixes/{playbook}", h.RunFix)
	r.Get("/api/cost", h.FleetCost)
	r.Get("/api/projects/{project}/cost", h.ProjectCost)
	r.Get("/api/capacity", h.Capacity)
	r.Post("/api/projects/{project}/services/{service}/envs/{env}/domains/{host}/reissue", h.ReissueCert)
}

func (h *ProjectsHandler) needsCache() *snapshot.Cache[needsSnapshot] {
	h.needsOnce.Do(func() {
		h.needsSnap = &snapshot.Cache[needsSnapshot]{Fresh: needsFresh, Max: needsMax, Timeout: needsBudget}
	})
	return h.needsSnap
}

// needsViewer resolves who is asking. ok=false when the response was
// written.
func (h *ProjectsHandler) needsViewer(ctx context.Context, w http.ResponseWriter) (needs.Viewer, bool) {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return needs.Viewer{}, false
	}
	v := needs.Viewer{Admin: auth.CallerIsInstanceAdmin(claims), Self: claims.UserID, Projects: map[string]bool{}, Env: claims.SeesEnvironment}
	if v.Admin {
		return v, true
	}
	all, err := h.Svc.List(ctx)
	if err != nil {
		h.fail(w, "needs", err)
		return v, false
	}
	visible, ok := h.filterProjectsForCaller(ctx, w, all)
	if !ok {
		return v, false
	}
	for _, p := range visible {
		v.Projects[p.Name] = true
	}
	return v, true
}

// GetNeeds is GET /api/needs[?project=][&all=true][&limit=]: the ranked
// list of things the caller should act on.
func (h *ProjectsHandler) GetNeeds(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), needsBudget+5*time.Second)
	defer cancel()
	v, ok := h.needsViewer(ctx, w)
	if !ok {
		return
	}
	if p := r.URL.Query().Get("project"); p != "" {
		if !v.Admin && !v.Projects[p] {
			writeErr(w, http.StatusNotFound, "project not found")
			return
		}
		if projectMissing(ctx, h.Kube, h.Namespace, p) {
			writeErr(w, http.StatusNotFound, "project not found")
			return
		}
		v.Admin, v.Projects = false, map[string]bool{p: true}
	}
	snap, _, err := h.needsCache().Get(ctx, h.buildNeeds)
	if err != nil {
		w.Header().Set("Retry-After", "10")
		writeErr(w, http.StatusServiceUnavailable, "the list is still being worked out, retry shortly")
		return
	}
	items := append(append([]needs.Item(nil), snap.items...), h.personalNeeds(ctx, v)...)
	dismissed := map[string]needs.Dismissal{}
	dismissProject := map[string]string{}
	if h.DB != nil {
		rows, derr := h.DB.ListNeedsDismissals(ctx, v.Self)
		if derr != nil {
			h.Logger.Warn("needs: dismissals", "err", derr)
		}
		for _, d := range rows {
			dismissed[d.ItemID] = needs.Dismissal{ItemID: d.ItemID, Episode: d.Episode, Until: d.Until}
			dismissProject[d.ItemID] = d.Project
		}
	}
	limit := 0
	fmt.Sscan(r.URL.Query().Get("limit"), &limit)
	now := time.Now()
	out := needs.Select(items, v, dismissed, now, r.URL.Query().Get("all") == "true", limit)
	if h.Dispatch != nil {
		offerableFixes(subCaller{h: h.Dispatch, r: r.WithContext(ctx)}, out.Items)
	}
	out.Partial = snap.partial
	if len(snap.partial) == 0 && h.DB != nil {
		if stale := needs.Stale(dismissed, items, v, func(id string) string { return dismissProject[id] }); len(stale) > 0 {
			if err := h.DB.DeleteNeedsDismissals(context.WithoutCancel(ctx), v.Self, stale...); err != nil {
				h.Logger.Warn("needs: clear stale dismissals", "err", err)
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type dismissNeedRequest struct {
	// For snoozes the item for a while: "1h", "1d", "7d". Empty dismisses
	// it until the problem starts over.
	For string `json:"for,omitempty"`
}

// DismissNeed is POST /api/needs/{id}/dismiss {for?}.
func (h *ProjectsHandler) DismissNeed(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), needsBudget+5*time.Second)
	defer cancel()
	if h.DB == nil {
		writeErr(w, http.StatusServiceUnavailable, "dismissing needs the database")
		return
	}
	var req dismissNeedRequest
	if r.ContentLength > 0 {
		if err := decodeStrict(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
			return
		}
	}
	var until *time.Time
	if req.For != "" {
		d, err := parseRangeDuration(req.For)
		if err != nil || d <= 0 || d > 90*24*time.Hour {
			writeErr(w, http.StatusBadRequest, "for must be a duration like 1h, 1d or 7d, at most 90d")
			return
		}
		t := time.Now().Add(d).UTC()
		until = &t
	}
	v, ok := h.needsViewer(ctx, w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	snap, _, err := h.needsCache().Get(ctx, h.buildNeeds)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "the list is still being worked out, retry shortly")
		return
	}
	all := append(append([]needs.Item(nil), snap.items...), h.personalNeeds(ctx, v)...)
	var item *needs.Item
	for i := range all {
		if all[i].ID == id {
			item = &all[i]
			break
		}
	}
	if item == nil || len(needs.Select([]needs.Item{*item}, v, nil, time.Now(), false, 1).Items) == 0 {
		writeErr(w, http.StatusNotFound, "no open item "+id)
		return
	}
	if err := h.DB.SetNeedsDismissal(ctx, v.Self, db.NeedsDismissal{ItemID: id, Project: item.Project, Episode: item.Episode, Until: until}); err != nil {
		h.fail(w, "dismiss", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "until": until})
}

// RestoreNeed is DELETE /api/needs/{id}/dismiss: show the item again.
func (h *ProjectsHandler) RestoreNeed(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if h.DB == nil {
		writeErr(w, http.StatusServiceUnavailable, "dismissing needs the database")
		return
	}
	if err := h.DB.DeleteNeedsDismissals(r.Context(), claims.UserID, chi.URLParam(r, "id")); err != nil {
		h.fail(w, "restore", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// buildNeeds collects every source. A source that fails is named in
// partial rather than failing the list.
func (h *ProjectsHandler) buildNeeds(ctx context.Context) (needsSnapshot, error) {
	var out needsSnapshot
	add := func(name string, items []needs.Item, err error) {
		if err != nil {
			h.Logger.Warn("needs: source failed", "source", name, "err", err)
			out.partial = append(out.partial, name)
		}
		out.items = append(out.items, items...)
	}
	envs, envErr := h.needsEnvs(ctx)
	if envErr != nil {
		out.partial = append(out.partial, "environments")
	}
	items, err := h.needsWorkloads(ctx, envs)
	add("workloads", items, err)
	down := map[string]bool{}
	for _, it := range items {
		down[needs.ID("", it.Project, it.Service, it.Env)] = true
	}
	items, err = h.needsServerErrors(ctx, envs, down)
	add("traffic", items, err)
	items, err = h.needsBuilds(ctx, envs)
	add("builds", items, err)
	add("release hooks", needsReleaseHooks(envs), nil)
	items, err = h.needsCrons()
	add("crons", items, err)
	items, err = h.needsBackups(ctx)
	add("backups", items, err)
	items, err = h.needsCerts(ctx, envs)
	add("certificates", items, err)
	items, err = h.needsCapacity(ctx)
	add("capacity", items, err)
	add("memory", h.needsMemory(envs), nil)
	items, err = h.needsFeed(ctx)
	add("alerts", items, err)
	items, err = h.needsPlatform(ctx)
	add("platform", items, err)
	items, err = h.needsSandboxes(ctx)
	add("sandboxes", items, err)
	items, err = h.needsSeeds(ctx)
	add("database copies", items, err)
	return out, nil
}

// needsSeeds reports environment databases whose copy from another
// environment failed: the environment runs, on an empty or partial one.
func (h *ProjectsHandler) needsSeeds(ctx context.Context) ([]needs.Item, error) {
	if h.Kube == nil || h.Kube.Dynamic == nil {
		return nil, nil
	}
	snap, err := h.crs(ctx)
	if err != nil {
		return nil, err
	}
	return seedNeeds(snap.addons), nil
}

func seedNeeds(addons []kube.KusoAddon) []needs.Item {
	var out []needs.Item
	for i := range addons {
		a := &addons[i]
		state, reason := kube.SeedStateOf(a.Annotations)
		project, env := a.Labels[kube.LabelProject], a.Labels[kube.LabelEnv]
		if state != kube.SeedFailed || project == "" || env == "" || kube.InBin(a.Annotations) {
			continue
		}
		addon := shortAddon(project, a.Name)
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindSeedFailed, project, addon), Kind: needs.KindSeedFailed, Severity: needs.Medium,
			Project: project, Env: env, Addon: addon, Episode: reason,
			Title:  fmt.Sprintf("Copying data into %s failed", addon),
			Cause:  reason,
			Impact: fmt.Sprintf("Environment %s runs on an empty or partial database.", env),
			Fixes: []needs.Fix{{Label: "Create the environment again", CLI: fmt.Sprintf("kuso environment delete %s %s --yes", project, env),
				Note: "Then add it again with --seed-from to copy the data once more."}},
		})
	}
	return out
}

// needsEnv is one environment CR, by its name.
type needsEnv struct {
	ns, cr, project, service, env string
	hosts                         []string
	spec                          *kube.KusoEnvironmentSpec
	// releaseFailure: the image deployed here is held back because its
	// release hook failed (projects.ReleaseHookFailure).
	releaseFailure  string
	releaseFailedAt string
}

func (h *ProjectsHandler) needsEnvs(ctx context.Context) (map[string]needsEnv, error) {
	out := map[string]needsEnv{}
	if h.Kube == nil || h.Kube.Dynamic == nil {
		return out, nil
	}
	snap, err := h.crs(ctx)
	if err != nil {
		return out, err
	}
	envs := snap.envs
	for i := range envs {
		e := &envs[i]
		name := e.Labels[kube.LabelEnv]
		if name == "" {
			name = "production"
			if !kube.IsProductionEnv(e) {
				name = strings.TrimPrefix(e.Name, e.Spec.Service+"-")
			}
		}
		hosts := []string{}
		for _, host := range append([]string{e.Spec.Host}, e.Spec.AdditionalHosts...) {
			if host != "" {
				hosts = append(hosts, strings.ToLower(host))
			}
		}
		out[e.Namespace+"/"+e.Name] = needsEnv{ns: e.Namespace, cr: e.Name, project: e.Spec.Project,
			service: strings.TrimPrefix(e.Spec.Service, e.Spec.Project+"-"), env: name, hosts: hosts, spec: &e.Spec,
			releaseFailure: projects.ReleaseHookFailure(e), releaseFailedAt: e.Annotations[imagerelease.AnnFailedAt]}
	}
	return out, nil
}

func svcTarget(project, service, env string) playbooks.Target {
	return playbooks.Target{Project: project, Name: service, Env: env}
}

func shortAddon(project, cr string) string { return strings.TrimPrefix(cr, project+"-") }

func addonLink(project, addon string) string {
	return "/projects/" + project + "/addons/" + addon
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// needsWorkloads turns pods that can't run into items.
func (h *ProjectsHandler) needsWorkloads(ctx context.Context, envs map[string]needsEnv) ([]needs.Item, error) {
	if h.Kube == nil {
		return nil, nil
	}
	pods, err := h.Kube.ListProjectPods(ctx)
	if err != nil {
		return nil, err
	}
	var out []needs.Item
	for _, b := range health.BadWorkloads(pods, time.Now()) {
		if b.Project == "" {
			continue
		}
		if b.Reason == corev1.PodReasonUnschedulable {
			out = append(out, unschedulableItem(b, envs))
			continue
		}
		cause, fixKey := workloadCause(b)
		if b.Addon != "" {
			addon := shortAddon(b.Project, b.Addon)
			out = append(out, needs.Item{
				ID: needs.ID(needs.KindCrashing, b.Project, "addon", addon), Kind: needs.KindCrashing, Severity: needs.Critical,
				Project: b.Project, Addon: addon, Since: timePtr(b.Since), Episode: b.Since.UTC().Format(time.RFC3339),
				Title:  fmt.Sprintf("Addon %s is not running", addon),
				Cause:  cause,
				Impact: "Every service that uses it fails its requests to it.",
				Fixes: []needs.Fix{
					needs.CommandFix("See why", fmt.Sprintf("kuso project addon events %s %s", b.Project, addon), addonLink(b.Project, addon)),
				},
			})
			continue
		}
		e, ok := envs[b.Namespace+"/"+b.EnvCR]
		env := e.env
		if !ok || env == "" {
			env = "production"
		}
		link := notify.ServiceLink(b.Project, b.Service, "logs", env)
		it := needs.Item{
			Project: b.Project, Service: b.Service, Env: env, Since: timePtr(b.Since), Episode: b.Since.UTC().Format(time.RFC3339),
			Cause: cause,
		}
		t := svcTarget(b.Project, b.Service, env)
		why := needs.CommandFix("See why", fmt.Sprintf("kuso service crash %s %s --env %s", b.Project, b.Service, env), link)
		var missing []needs.Fix
		if fixKey == "" && !b.OOM {
			report := h.crashReport(ctx, b)
			switch {
			case report == nil:
			case report.Classification.MissingEnvName() != "":
				name := report.Classification.MissingEnvName()
				fixKey = "env"
				it.Cause = fmt.Sprintf("It exits because %s is not set.", name)
				missing = []needs.Fix{missingEnvFix(b.Project, b.Service, env, name, notify.ServiceLink(b.Project, b.Service, "variables", env))}
			case report.StoppedByHealthcheck:
				fixKey = "healthcheck"
				it.Cause = report.Classification.Summary
				missing = healthcheckFixes(b.Project, b.Service, env, e.spec, notify.ServiceLink(b.Project, b.Service, "settings", env))
			}
		}
		if b.Serving {
			it.Kind, it.Severity = needs.KindRolloutFailing, needs.High
			it.Title = fmt.Sprintf("%s (%s): the new version can't start", b.Service, env)
			it.Impact = "The previous version keeps serving, so users are fine for now, but this deploy never lands."
			it.Fixes = append(missing, needs.PlaybookFix(playbooks.Rollback, "Stop it and keep the old version", t),
				needs.CommandFix("Go back to what is serving", fmt.Sprintf("kuso rollout revert %s %s --env %s --dry-run", b.Project, b.Service, env), link), why)
		} else {
			it.Kind, it.Severity = needs.KindCrashing, needs.Critical
			if env != "production" {
				it.Severity = needs.High
			}
			it.Title = fmt.Sprintf("%s (%s) is down", b.Service, env)
			it.Impact = "Requests to it fail until it starts again."
			it.Fixes = append(missing, needs.PlaybookFix(playbooks.Rollback, "", t), needs.PlaybookFix(playbooks.RevertConfig, "", t), why)
			if fixKey == "" && !b.OOM {
				it.Fixes = append([]needs.Fix{needs.PlaybookFix(playbooks.Restart, "", t)}, it.Fixes...)
			}
		}
		it.ID = needs.ID(it.Kind, b.Project, b.Service, env)
		out = append(out, it)
	}
	return out, nil
}

// crashReport is what `kuso service crash` says about a crashing
// service's last run; nil when it was not classified or could not be read.
func (h *ProjectsHandler) crashReport(ctx context.Context, b health.BadWorkload) *projects.CrashReport {
	if h.Svc == nil || b.EnvCR == "" {
		return nil
	}
	report, _, err := h.Svc.CrashReport(ctx, b.Project, b.Service, b.EnvCR)
	if err != nil || report == nil || report.Classification == nil {
		return nil
	}
	return report
}

// healthcheckFixes are the commands for a service its liveness check
// keeps stopping: see what the check gets, or take the check away.
func healthcheckFixes(project, service, env string, spec *kube.KusoEnvironmentSpec, link string) []needs.Fix {
	set := fmt.Sprintf("kuso service set %s %s", project, service)
	if spec == nil {
		return nil
	}
	if spec.Healthcheck == nil || spec.Healthcheck.Path == "" {
		return []needs.Fix{needs.CommandFix("Run it as a worker if it serves no port", set+" --runtime worker", link)}
	}
	test := fmt.Sprintf("kuso service test-healthcheck %s %s --path %s", project, service, spec.Healthcheck.Path)
	if p := spec.Healthcheck.Port; p > 0 {
		test += fmt.Sprintf(" --port %d", p)
	}
	if env != "" && env != "production" {
		test += " --env " + env
	}
	return []needs.Fix{
		needs.CommandFix("Test the health check", test, link),
		needs.CommandFix("Remove the health check", set+" --healthcheck-path ''", link),
	}
}

// missingEnvFix is the command that sets the variable a crash names.
func missingEnvFix(project, service, env, name, link string) needs.Fix {
	cli := fmt.Sprintf("kuso env set %s %s %s=<value>", project, service, name)
	if env != "" && env != "production" {
		cli += " --env " + env
	}
	return needs.CommandFix("Set "+name, cli, link)
}

// offerableFixes drops the one-click fixes the fix handler would refuse
// for the caller (a rollback with no earlier build, an undo with no config
// change), judged by the handler's own precondition. Fixes are replaced,
// never edited in place: they share arrays with the cached snapshot.
func offerableFixes(sub subCaller, items []needs.Item) {
	type key struct {
		pb playbooks.ID
		t  playbooks.Target
	}
	known := map[key]bool{}
	for i := range items {
		kept := []needs.Fix{}
		for _, f := range items[i].Fixes {
			if f.Target != nil && (f.Playbook == playbooks.Rollback || f.Playbook == playbooks.RevertConfig) {
				k := key{f.Playbook, *f.Target}
				ok, seen := known[k]
				if !seen {
					ok = fixApplies(sub, f.Playbook, *f.Target)
					known[k] = ok
				}
				if !ok {
					continue
				}
			}
			kept = append(kept, f)
		}
		items[i].Fixes = kept
	}
}

// unschedulableItem is the item for a workload whose pod no node has room
// for. Restarting or rolling back changes nothing here: the pod asks for
// more than any node has free, so the fixes ask for less.
func unschedulableItem(b health.BadWorkload, envs map[string]needsEnv) needs.Item {
	msg := trimSchedulerMessage(b.SchedulerMessage)
	resources := strings.Contains(strings.ToLower(msg), "insufficient")
	cause := "No node has room: " + msg
	if !resources {
		cause = podreason.SummarizeScheduling(b.SchedulerMessage) + ": " + msg
	}
	if msg == "" {
		cause = podreason.SummarizeScheduling(b.SchedulerMessage) + "."
	}
	it := needs.Item{Project: b.Project, Since: timePtr(b.Since), Episode: b.Since.UTC().Format(time.RFC3339), Cause: cause}
	if b.Addon != "" {
		addon := shortAddon(b.Project, b.Addon)
		it.ID = needs.ID(needs.KindCrashing, b.Project, "addon", addon)
		it.Kind, it.Severity, it.Addon = needs.KindCrashing, needs.Critical, addon
		it.Title = fmt.Sprintf("Addon %s can't start: no node can take it", addon)
		it.Impact = "Every service that uses it fails its requests to it."
		if resources {
			it.Fixes = append(it.Fixes, needs.CommandFix("Use a smaller size",
				fmt.Sprintf("kuso project addon update %s %s --size small", b.Project, addon), addonLink(b.Project, addon)))
		}
		it.Fixes = append(it.Fixes, needs.CommandFix("See why", fmt.Sprintf("kuso project addon events %s %s", b.Project, addon), addonLink(b.Project, addon)))
		return it
	}
	e, ok := envs[b.Namespace+"/"+b.EnvCR]
	env := e.env
	if !ok || env == "" {
		env = "production"
	}
	it.Service, it.Env = b.Service, env
	if b.Serving {
		it.Kind, it.Severity = needs.KindRolloutFailing, needs.High
		it.Title = fmt.Sprintf("%s (%s): the new version is waiting for a node with room", b.Service, env)
		it.Impact = "The pods already running keep serving, but this deploy can't finish until a node has room."
	} else {
		it.Kind, it.Severity = needs.KindCrashing, needs.Critical
		if env != "production" {
			it.Severity = needs.High
		}
		it.Title = fmt.Sprintf("%s (%s) can't start: no node can take it", b.Service, env)
		it.Impact = "Requests to it fail until a node has room for it."
	}
	settings := notify.ServiceLink(b.Project, b.Service, "settings", env)
	if resources {
		it.Fixes = append(it.Fixes, needs.CommandFix("Use a smaller size",
			fmt.Sprintf("kuso project service set %s %s --size small", b.Project, b.Service), settings))
		if replicas := envReplicas(e.spec); replicas > 1 {
			it.Fixes = append(it.Fixes, needs.CommandFix(fmt.Sprintf("Run fewer copies (now %d)", replicas),
				fmt.Sprintf("kuso project service set %s %s --replicas %d", b.Project, b.Service, replicas-1), settings))
		}
	}
	t := svcTarget(b.Project, b.Service, env)
	it.Fixes = append(it.Fixes, needs.PlaybookFix(playbooks.RevertConfig, "", t),
		needs.CommandFix("See why", fmt.Sprintf("kuso service crash %s %s --env %s", b.Project, b.Service, env), notify.ServiceLink(b.Project, b.Service, "logs", env)))
	it.ID = needs.ID(it.Kind, b.Project, b.Service, env)
	return it
}

// envReplicas is the fewest pods the environment runs; 0 when unknown.
func envReplicas(spec *kube.KusoEnvironmentSpec) int {
	if spec == nil {
		return 0
	}
	if spec.Autoscaling != nil && spec.Autoscaling.Enabled && spec.Autoscaling.MinReplicas > 0 {
		return spec.Autoscaling.MinReplicas
	}
	if spec.ReplicaCount != nil {
		return *spec.ReplicaCount
	}
	return 0
}

// trimSchedulerMessage keeps the part of a scheduler message that names
// what is short: "0/3 nodes are available: 3 Insufficient memory.
// preemption: ..." becomes "3 Insufficient memory".
func trimSchedulerMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	if i := strings.Index(msg, " preemption:"); i >= 0 {
		msg = msg[:i]
	}
	if _, rest, ok := strings.Cut(msg, "nodes are available: "); ok {
		msg = rest
	}
	msg = strings.TrimSuffix(strings.TrimSpace(msg), ".")
	if len(msg) > 160 {
		msg = msg[:157] + "..."
	}
	return msg
}

// workloadCause says in plain words why a pod can't run. fixKey is set
// when restarting can't help.
func workloadCause(b health.BadWorkload) (cause, fixKey string) {
	r := strings.TrimPrefix(b.Reason, "init:")
	switch {
	case b.OOM:
		return "It runs out of memory and is killed. Give it more memory (kuso project service set <project> <service> --size large) or find what grows.", "oom"
	case r == "ImagePullBackOff" || r == "ErrImagePull":
		return "The image it should run can't be downloaded: it was deleted, the name is wrong, or the registry refuses the pull.", "image"
	case r == "CreateContainerConfigError":
		return "A variable or secret it reads does not exist, so the app can't be started.", "config"
	case podreason.WaitingKind(r) == podreason.KindImagePull:
		return podreason.Summarize(r, "") + ".", "image"
	case podreason.WaitingKind(r) == podreason.KindConfig:
		return podreason.Summarize(r, "") + ".", "config"
	}
	return "The app starts and then exits, again and again. Its logs say why.", ""
}

// cveBlockedMarker is in the message the vulnerability gate writes on a
// build it refused (vulnscan.BlockMessage).
const cveBlockedMarker = "fixable critical"

// branchKey names one service's branch; service may be short or full.
func branchKey(project, service, branch string) string {
	return project + "/" + strings.TrimPrefix(service, project+"-") + "/" + branch
}

// isBumpCheck reports whether rec only checked that a dependency bump
// builds. A record from before that was stored counts when it built a bump
// branch no environment deploys.
func isBumpCheck(rec db.BuildRecord, tracked map[string]bool) bool {
	if rec.BuildCheck != nil {
		return *rec.BuildCheck
	}
	return kube.IsBumpBranch(rec.Branch) && rec.PreviewEnv == "" && rec.TargetEnv == "" &&
		!tracked[branchKey(rec.Project, rec.Service, rec.Branch)]
}

// needsBuilds reports services whose newest build failed. envs says
// whether a version is already serving; nil when they could not be read.
func (h *ProjectsHandler) needsBuilds(ctx context.Context, envs map[string]needsEnv) ([]needs.Item, error) {
	if h.DB == nil {
		return nil, nil
	}
	recs, capped, err := h.DB.ListLatestUnsucceededBuilds(ctx, time.Now().Add(-buildLookBack))
	if err != nil {
		return nil, err
	}
	if capped {
		err = errNeedsBuildsCapped
	}
	tracked := map[string]bool{}
	for _, e := range envs {
		if e.spec != nil {
			tracked[branchKey(e.project, e.service, e.spec.Branch)] = true
		}
	}
	recs = slices.DeleteFunc(recs, func(r db.BuildRecord) bool { return isBumpCheck(r, tracked) })
	refineBuildCauses(ctx, recs, h.DB.GetBuildLog)
	var out []needs.Item
	for _, rec := range recs {
		if rec.Status != "failed" && rec.Status != "release-failed" {
			continue
		}
		out = append(out, buildNeed(rec, envs))
	}
	return out, err
}

// refineBuildCauses gives a failed record whose stored message names no
// cause ("container exited with code 1 (clone)") the cause its archived
// log names, as the deployments page does, so the queue doesn't offer
// "Build again" for a branch that no longer exists.
func refineBuildCauses(ctx context.Context, recs []db.BuildRecord, fetchLog func(ctx context.Context, project, build string) (string, error)) {
	var sums []buildSummary
	var idx []int
	for i, rec := range recs {
		if rec.Status != "failed" || strings.Contains(rec.ErrorMessage, cveBlockedMarker) {
			continue
		}
		if _, ok := specificClass([]string{rec.ErrorMessage}); ok {
			continue
		}
		sums = append(sums, buildSummary{ID: rec.BuildName, Status: rec.Status, Branch: rec.Branch, ErrorMessage: rec.ErrorMessage})
		idx = append(idx, i)
	}
	if len(sums) == 0 {
		return
	}
	reclassifyGenericFailures(ctx, sums, func(ctx context.Context, build string) (string, error) {
		for _, rec := range recs {
			if rec.BuildName == build {
				return fetchLog(ctx, rec.Project, build)
			}
		}
		return "", nil
	})
	explainMissingBranch(sums)
	for j, s := range sums {
		if s.FailureClass != nil && s.FailureClass.Summary != "" {
			recs[idx[j]].ErrorMessage = s.FailureClass.Summary
		}
	}
}

// Copy for what a failed build leaves running.
const (
	impactOldServes   = "The previous version keeps serving; the change you pushed is not live."
	impactNoneServing = "Nothing is serving yet: no version of it has deployed."
	impactUnknown     = "The change you pushed is not live."
)

func buildNeed(rec db.BuildRecord, envs map[string]needsEnv) needs.Item {
	svc := strings.TrimPrefix(rec.Service, rec.Project+"-")
	it := needs.Item{
		Project: rec.Project, Service: svc, Severity: needs.High, Since: timePtr(rec.CreatedAt),
		Episode: rec.BuildName, Cause: firstLine(rec.ErrorMessage),
	}
	impact := impactUnknown
	if serving, known := buildServing(envs, rec, svc); known && serving {
		impact = impactOldServes
	} else if known {
		impact = impactNoneServing
	}
	link := notify.BuildLink(rec.Project, svc, rec.BuildName)
	why := needs.CommandFix("See why", fmt.Sprintf("kuso build why %s %s", rec.Project, svc), link)
	switch {
	case strings.Contains(rec.ErrorMessage, cveBlockedMarker):
		it.Kind = needs.KindCVEBlocked
		it.Title = fmt.Sprintf("%s: the newest build was held back for a critical vulnerability", svc)
		it.Impact = impact
		it.Fixes = []needs.Fix{needs.CommandFix("See the vulnerabilities", fmt.Sprintf("kuso vulns show %s %s", rec.Project, svc), notify.ServiceLink(rec.Project, svc, "vulnerabilities", ""))}
	case rec.Status == "release-failed":
		it.Kind = needs.KindBuildFailing
		it.Title = fmt.Sprintf("%s: the release command of the newest build failed", svc)
		it.Impact = "The new version is not serving, and the database may be half-migrated."
		it.Fixes = []needs.Fix{why, needs.CommandFix("Run the release command again", fmt.Sprintf("kuso build retry-release %s %s %s", rec.Project, svc, rec.BuildName), link)}
	case failures.IsRefMissing(rec.ErrorMessage):
		it.Kind = needs.KindBuildFailing
		it.Title = fmt.Sprintf("%s: the branch it builds no longer exists", svc)
		it.Impact = impact
		// Building again clones the same missing branch.
		it.Fixes = []needs.Fix{
			needs.CommandFix("Change branch", fmt.Sprintf("kuso project service set %s %s --branch <branch> && kuso build trigger %s %s", rec.Project, svc, rec.Project, svc), notify.ServiceLink(rec.Project, svc, "settings", "")),
			why,
		}
	default:
		it.Kind = needs.KindBuildFailing
		it.Title = fmt.Sprintf("%s: the newest build failed", svc)
		it.Impact = impact
		it.Fixes = []needs.Fix{why, needs.CommandFix("Build again", fmt.Sprintf("kuso build trigger %s %s", rec.Project, svc), link)}
	}
	if rec.Branch != "" {
		it.Title += " (" + rec.Branch + ")"
	}
	if rec.PreviewEnv != "" {
		it.Env, it.Severity = rec.PreviewEnv, needs.Low
	}
	it.ID = needs.ID(it.Kind, rec.Project, svc, rec.Branch)
	return it
}

// buildServing reports whether the env a build was for runs an image.
// known is false when that env is not in envs.
func buildServing(envs map[string]needsEnv, rec db.BuildRecord, svc string) (serving, known bool) {
	want := rec.TargetEnv
	if want == "" {
		want = "production"
	}
	for _, e := range envs {
		if e.project != rec.Project || e.service != svc {
			continue
		}
		if rec.PreviewEnv != "" {
			if e.cr != rec.PreviewEnv && e.env != rec.PreviewEnv {
				continue
			}
		} else if e.env != want {
			continue
		}
		return e.spec != nil && e.spec.Image != nil && e.spec.Image.Repository != "", true
	}
	return false, false
}

// errNeedsBuildsCapped marks the builds source partial: more services have
// a failing newest build than one read returns.
var errNeedsBuildsCapped = errors.New("more failing builds than listed")

// needsBackups reports addon backups that fail and databases with none.
func (h *ProjectsHandler) needsBackups(ctx context.Context) ([]needs.Item, error) {
	if h.Kube == nil || h.Kube.Clientset == nil || h.Kube.Dynamic == nil {
		return nil, nil
	}
	rows, complete := backuphealth.ComputeAddons(ctx, h.Kube, h.Namespace)
	if !backuphealth.ApplyPITR(ctx, h.Kube, h.Namespace, rows) {
		complete = false
	}
	var out []needs.Item
	for _, b := range rows {
		if b.Project == "" {
			continue
		}
		addon := shortAddon(b.Project, b.Addon)
		t := playbooks.Target{Project: b.Project, Name: addon}
		switch {
		case !b.Healthy && b.Covered:
			it := needs.Item{
				ID: needs.ID(needs.KindBackupFailing, b.Project, addon), Kind: needs.KindBackupFailing, Severity: needs.High,
				Project: b.Project, Addon: addon, Episode: b.LastSuccessAt,
				Title:  fmt.Sprintf("Backups of %s are failing", addon),
				Cause:  b.Detail,
				Impact: "If its data is lost now, it can only be restored from " + lastGood(b.LastSuccessAt) + ".",
				Fixes:  []needs.Fix{needs.PlaybookFix(playbooks.RerunBackup, "", t)},
			}
			if !b.SecretPresent {
				it.Severity = needs.Critical
				it.Cause = "Backup storage is not set up, so every backup run fails."
				it.Fixes = []needs.Fix{{Label: "Set up backup storage", Link: "/settings/backups", CLI: "kuso backup settings set --help", Note: "Needs an instance admin."}}
			}
			if ts, err := time.Parse(time.RFC3339, b.LastSuccessAt); err == nil {
				it.Since = timePtr(ts)
			}
			out = append(out, it)
		case b.Unprotected && b.InstanceShared:
			// The shared server's next nightly run makes the first one, and the
			// project can't start it.
		case b.Unprotected && b.ScheduleConfigured:
			out = append(out, needs.Item{
				ID: needs.ID(needs.KindBackupMissing, b.Project, addon), Kind: needs.KindBackupMissing, Severity: needs.Low,
				Project: b.Project, Addon: addon,
				Title:  fmt.Sprintf("%s has no backup yet", addon),
				Cause:  "Backups are scheduled, but the first one hasn't run.",
				Impact: "Until then its data can't be brought back if the disk or the database is lost.",
				Fixes:  []needs.Fix{needs.PlaybookFix(playbooks.RerunBackup, "", t)},
			})
		case b.Unprotected:
			out = append(out, needs.Item{
				ID: needs.ID(needs.KindBackupMissing, b.Project, addon), Kind: needs.KindBackupMissing, Severity: needs.Medium,
				Project: b.Project, Addon: addon,
				Title:  fmt.Sprintf("%s has no backup", addon),
				Cause:  b.Detail,
				Impact: "Its data can't be brought back if the disk or the database is lost.",
				Fixes: []needs.Fix{needs.CommandFix("Back it up every night",
					fmt.Sprintf("kuso addon-backup schedule %s %s --schedule \"0 3 * * *\"", b.Project, addon), addonLink(b.Project, addon)).
					CallAPI(http.MethodPatch, "/api/projects/"+b.Project+"/addons/"+addon, map[string]any{"backup": map[string]string{"schedule": "0 3 * * *"}})},
			})
		}
	}
	doubts, err := h.needsBackupDoubts(ctx, rows)
	out = append(out, doubts...)
	if !complete {
		err = errors.Join(err, errors.New("backup health read was incomplete"))
	}
	return out, err
}

// needsBackupDoubts reports backups that run but may not hold the data: the
// last restore test failed, or the newest is far smaller than before.
func (h *ProjectsHandler) needsBackupDoubts(ctx context.Context, rows []backuphealth.AddonBackupStatus) ([]needs.Item, error) {
	if h.DB == nil {
		return nil, nil
	}
	tests, terr := restoreTests(ctx, h.DB)
	shrunk, serr := shrunkBackups(ctx, h.DB)
	var out []needs.Item
	for _, b := range rows {
		if !hasBackup(b) {
			continue
		}
		addon := shortAddon(b.Project, b.Addon)
		list := needs.CommandFix("See its backups", fmt.Sprintf("kuso addon-backup list %s %s", b.Project, addon), addonLink(b.Project, addon))
		if t, ok := tests[b.Project+"/"+b.Addon]; ok && t.Status == db.RestoreTestFailed {
			out = append(out, needs.Item{
				ID: needs.ID(needs.KindRestoreTest, b.Project, addon), Kind: needs.KindRestoreTest, Severity: needs.High,
				Project: b.Project, Addon: addon, Episode: t.Key, Since: timePtr(t.At),
				Title:  fmt.Sprintf("A backup of %s could not be restored", addon),
				Cause:  "A test restore of " + t.Key + " failed: " + t.Detail,
				Impact: "Its data may be lost for good if the database is.",
				Fixes: []needs.Fix{needs.CommandFix("Restore it yourself into an empty addon",
					fmt.Sprintf("kuso addon-backup restore %s %s %s --into <addon>", b.Project, addon, t.Key), addonLink(b.Project, addon))},
			})
		}
		for _, s := range shrunk {
			if s.Project != b.Project || s.Addon != b.Addon {
				continue
			}
			out = append(out, needs.Item{
				ID: needs.ID(needs.KindBackupShrunk, b.Project, addon), Kind: needs.KindBackupShrunk, Severity: needs.Medium,
				Project: b.Project, Addon: addon, Episode: s.WasKey, Since: timePtr(s.When),
				Title:  fmt.Sprintf("The newest backup of %s is much smaller than before", addon),
				Cause:  fmt.Sprintf("It holds %s; the one of %s held %s.", mbText(s.Bytes), s.WasTakenAt.UTC().Format("Jan 2"), mbText(s.WasBytes)),
				Impact: "If the data went missing, the older backups are the last full ones, and they are removed as they age.",
				Fixes: []needs.Fix{list, needs.CommandFix("Keep a copy of the older one",
					fmt.Sprintf("kuso addon-backup download %s %s --key %s", b.Project, addon, s.WasKey), "")},
			})
		}
	}
	on, oerr := h.DB.RestoreTestsOn(ctx)
	if oerr == nil && !on && slices.ContainsFunc(rows, hasBackup) {
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindRestoreTests), Kind: needs.KindRestoreTests, Severity: needs.Low,
			Title:  "Nobody checks that the backups can be restored",
			Cause:  "Nightly restore tests are off. One restores the newest backup of one addon a night into a copy and deletes that again.",
			Impact: "A backup that can't be restored is found out on the day it is needed.",
			Fixes: []needs.Fix{needs.CommandFix("Turn on nightly restore tests", "kuso backup restore-tests on", "/settings/backups").
				CallAPI(http.MethodPut, restoreTestsPath, map[string]bool{"enabled": true})},
		})
	}
	return out, errors.Join(terr, serr, oerr)
}

func mbText(b int64) string { return fmt.Sprintf("%.1f MB", float64(b)/(1<<20)) }

func lastGood(rfc3339 string) string {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return "no backup at all"
	}
	return "the last good backup, " + t.UTC().Format("Jan 2 15:04 UTC")
}

// needsCerts reports certificates that are failing or about to expire.
func (h *ProjectsHandler) needsCerts(ctx context.Context, envs map[string]needsEnv) ([]needs.Item, error) {
	if h.Kube == nil || h.Kube.Dynamic == nil {
		return nil, nil
	}
	certs, err := h.insightsCerts.list(ctx, h.Kube.Dynamic)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	byHost := map[string]needsEnv{}
	for _, e := range envs {
		for _, host := range e.hosts {
			if _, taken := byHost[host]; !taken || e.env == "production" {
				byHost[host] = e
			}
		}
	}
	now := time.Now()
	var out []needs.Item
	for _, c := range certs {
		problem, bad := hostcheck.CertProblem(c, now, certWarnDays)
		if !bad {
			continue
		}
		for _, name := range c.DNSNames {
			e, ok := byHost[strings.ToLower(name)]
			if !ok {
				continue
			}
			sev := needs.High
			if c.NotAfter != nil && c.NotAfter.Before(now.Add(48*time.Hour)) {
				sev = needs.Critical
			}
			t := svcTarget(e.project, e.service, e.env)
			t.Host = name
			out = append(out, needs.Item{
				ID: needs.ID(needs.KindCertFailing, e.project, name), Kind: needs.KindCertFailing, Severity: sev,
				Project: e.project, Service: e.service, Env: e.env,
				Title:  fmt.Sprintf("The certificate for %s: %s", name, problem),
				Cause:  "kuso could not get a new certificate. The usual reason is DNS that does not point at this server.",
				Impact: "Once it expires, browsers show a security warning and most visitors leave.",
				Fixes: []needs.Fix{
					needs.CommandFix("Check DNS", fmt.Sprintf("kuso domains status %s %s --env %s", e.project, e.service, e.env), notify.ServiceLink(e.project, e.service, "domains", e.env)),
					needs.PlaybookFix(playbooks.ReissueCert, "", t),
				},
			})
		}
	}
	return out, nil
}

// needsCapacity reports database disks and node disks filling up.
func (h *ProjectsHandler) needsCapacity(ctx context.Context) ([]needs.Item, error) {
	if h.DB == nil {
		return nil, nil
	}
	now := time.Now()
	vols, err := h.DB.ListVolumeUsageSince(ctx, now.Add(-forecast.Window))
	if err != nil {
		return nil, err
	}
	var out []needs.Item
	for _, v := range forecast.Volumes(vols, now) {
		pct := 0
		if v.Capacity > 0 {
			pct = int(v.Used * 100 / v.Capacity)
		}
		soon := v.FullAt != nil && v.Days <= diskShowWithin
		if !soon && pct < diskFullPct {
			continue
		}
		sev := needs.Medium
		switch {
		case pct >= 95 || (v.FullAt != nil && v.Days <= 1):
			sev = needs.Critical
		case v.Soon() || pct >= diskFullPct:
			sev = needs.High
		}
		state := v.Text()
		if state == "" {
			state = fmt.Sprintf("%d%% full", pct)
		}
		it := needs.Item{
			Kind: needs.KindDiskFilling, Severity: sev, Project: v.Project,
			Impact: "A full disk stops the database accepting writes.",
		}
		if v.Addon == "" {
			it.ID = needs.ID(needs.KindDiskFilling, "control-plane", v.PVC)
			it.Title = "kuso's own database disk is " + state
			it.Cause = "Its data and write-ahead log grow faster than space is freed."
			it.Project = ""
			it.Fixes = []needs.Fix{{Label: "Grow the disk with your storage provider", Note: "kuso can't grow its own database disk; it needs access to the server."}}
		} else {
			addon := shortAddon(v.Project, v.Addon)
			it.ID, it.Addon = needs.ID(needs.KindDiskFilling, v.Project, addon), addon
			it.Title = fmt.Sprintf("The disk of %s is %s", addon, state)
			it.Cause = "Its data grows faster than space is freed."
			t := playbooks.Target{Project: v.Project, Name: addon, Size: grownSize(int64(v.Capacity))}
			it.Fixes = []needs.Fix{needs.PlaybookFix(playbooks.GrowDisk, "Grow it to "+t.Size, t)}
		}
		out = append(out, it)
	}
	metrics, err := h.DB.ListNodeMetricsSince(ctx, now.Add(-forecast.Window))
	if err != nil {
		return out, err
	}
	reserved := h.nodeMemoryReserved()
	for _, n := range forecast.Nodes(metrics, now) {
		if pct, ok := reserved[n.Node]; ok && pct >= memReservedPct {
			out = append(out, needs.Item{
				ID: needs.ID(needs.KindMemoryFilling, "node", n.Node), Kind: needs.KindMemoryFilling, Severity: needs.High, Node: n.Node,
				Title:  fmt.Sprintf("Server %s memory is %d%% reserved by its pods", n.Node, pct),
				Cause:  "The scheduler places a pod by the memory it asks for, not what is in use, so new pods and rollouts may not fit here however low use looks.",
				Impact: "A deploy or a restarted addon can wait for a node with room instead of starting.",
				Fixes:  []needs.Fix{{Label: "See what reserves it", Link: "/settings/nodes", CLI: "kuso node list"}},
			})
			n.Memory = forecast.Result{}
		}
		for _, part := range []struct {
			what   string
			r      forecast.Result
			impact string
		}{
			{"disk", n.Disk, "Once it is full the node evicts pods, and a database on it stops accepting writes."},
			{"memory", n.Memory, "Once it is full the node kills pods to free memory."},
		} {
			if part.r.FullAt == nil || part.r.Days > diskShowWithin {
				continue
			}
			sev := needs.Medium
			if part.r.Days <= 1 {
				sev = needs.Critical
			} else if part.r.Soon() {
				sev = needs.High
			}
			kind := needs.KindDiskFilling
			if part.what == "memory" {
				kind = needs.KindMemoryFilling
			}
			out = append(out, needs.Item{
				ID: needs.ID(kind, "node", n.Node), Kind: kind, Severity: sev, Node: n.Node,
				Title:  fmt.Sprintf("Server %s %s %s", n.Node, part.what, part.r.Text()),
				Cause:  "Use has grown steadily over the last week.",
				Impact: part.impact,
				Fixes:  []needs.Fix{{Label: "See what uses it", Link: "/settings/nodes", CLI: "kuso node list"}},
			})
		}
	}
	return out, nil
}

// memReservedPct is how much of a node's allocatable memory its pods may
// ask for before it is worth saying new pods may not fit.
const memReservedPct = 90

// nodeMemoryReserved is each node's requested memory as a percentage of
// its allocatable memory; nil when the caches aren't ready.
func (h *ProjectsHandler) nodeMemoryReserved() map[string]int {
	if h.Kube == nil {
		return nil
	}
	nodes, ok := h.Kube.Cache.ListNodes()
	if !ok {
		return nil
	}
	requested, ok := h.Kube.Cache.PodRequestsByNode()
	if !ok {
		return nil
	}
	out := map[string]int{}
	for _, n := range nodes {
		if alloc := n.Status.Allocatable.Memory().Value(); alloc > 0 {
			out[n.Name] = int(requested[n.Name].MemBytes * 100 / alloc)
		}
	}
	return out
}

// grownSize is the next disk size to offer: half again, at least 1 GiB
// more, in whole GiB.
func grownSize(capacity int64) string {
	g := (capacity + (1 << 30) - 1) >> 30
	next := max(g+g/2, g+1)
	return fmt.Sprintf("%dGi", next)
}

// memoryWarnWithin: a service's memory trend reaching its limit within
// this many hours is worth a word (the history covers podusage.Retention).
const memoryWarnWithin = 72

// needsMemory reports production services whose memory climbs toward
// their limit (a leak, or a size too small) before they are killed.
func (h *ProjectsHandler) needsMemory(envs map[string]needsEnv) []needs.Item {
	if h.Usage == nil {
		return nil
	}
	now := time.Now()
	var out []needs.Item
	for _, e := range envs {
		if e.env != "production" || e.spec == nil {
			continue
		}
		res := parseResources(e.spec.Resources)
		if res == nil || res.MemLimitBytes <= 0 {
			continue
		}
		hist := h.Usage.History(podusage.Key{Project: e.project, Service: e.service, Env: e.cr}, now, podusage.Retention, 0)
		var samples []forecast.Sample
		for _, s := range hist.Samples {
			if s.Pods > 0 {
				samples = append(samples, forecast.Sample{At: time.UnixMilli(s.T), Used: float64(s.MemBytes / int64(s.Pods))})
			}
		}
		r := forecast.Fit(samples, float64(res.MemLimitBytes), now)
		if r.FullAt == nil || r.FullAt.Sub(now) > memoryWarnWithin*time.Hour {
			continue
		}
		hours := int(r.FullAt.Sub(now).Hours())
		t := svcTarget(e.project, e.service, e.env)
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindMemoryFilling, e.project, e.service), Kind: needs.KindMemoryFilling, Severity: needs.High,
			Project: e.project, Service: e.service, Env: e.env,
			Title:  fmt.Sprintf("%s reaches its memory limit in ~%d hours", e.service, hours),
			Cause:  "Its memory use has climbed steadily over the last day: a leak, or a size too small for its load.",
			Impact: "At the limit it is killed and restarted, dropping the requests it was serving.",
			Fixes: []needs.Fix{
				needs.PlaybookFix(playbooks.Restart, "Restart to free memory for now", t),
				needs.CommandFix("Give it more memory", fmt.Sprintf("kuso project service set %s %s --size large", e.project, e.service), notify.ServiceLink(e.project, e.service, "settings", "")),
			},
		})
	}
	return out
}

// needsFeed turns open problems from the notification feed that no live
// source above covers (alert rules, uptime checks, nodes, platform parts,
// security notices) into items.
func (h *ProjectsHandler) needsFeed(ctx context.Context) ([]needs.Item, error) {
	if h.DB == nil {
		return nil, nil
	}
	events, err := h.DB.ListAttentionNotificationEvents(ctx, 200)
	if err != nil {
		return nil, err
	}
	// A deleted project's rows never get their closing event.
	var live map[string]bool
	if h.Svc != nil {
		ps, err := h.Svc.List(ctx)
		if err != nil {
			return nil, err
		}
		live = make(map[string]bool, len(ps))
		for _, p := range ps {
			live[p.Name] = true
		}
	}
	var out []needs.Item
	seen := map[string]bool{}
	for _, e := range events {
		if live != nil && e.Project != "" && !live[e.Project] {
			continue
		}
		kind, sev := "", needs.Medium
		switch {
		case e.Type == "alert.fired":
			if e.Extra["kind"] == "capacity.forecast" || e.Extra["pvc"] != "" {
				continue // needsCapacity reads the same disks live
			}
			if isInsecureJWTAlert(e) {
				continue // needsPlatform reads the secret's state live
			}
			kind = needs.KindAlert
			if e.Severity == "error" {
				sev = needs.High
			}
		case e.Type == "uptime.down":
			kind, sev = needs.KindSiteDown, needs.Critical
		case e.Type == "node.unreachable":
			kind, sev = needs.KindNodeDown, needs.Critical
		case e.Type == "platform.unhealthy" || e.Type == "ingress.down" || e.Type == "alert.engine_degraded":
			kind, sev = needs.KindPlatform, needs.High
			if e.Type == "ingress.down" {
				sev = needs.Critical
			}
		case strings.HasPrefix(e.Type, "security."):
			kind = needs.KindAlert
		default:
			continue
		}
		key := needs.ID(kind, e.Project, e.Service, e.Extra["rule_id"], e.Extra["node"], e.Extra["component"], e.Extra["env"])
		if kind == needs.KindAlert && e.Extra["rule_id"] == "" {
			key = needs.ID(kind, e.Project, fmt.Sprint(e.ID))
		}
		if seen[key] {
			continue // the newest row of the same problem is enough
		}
		seen[key] = true
		it := needs.Item{
			ID: key, Kind: kind, Severity: sev, Project: e.Project, Service: e.Service, Env: e.Extra["env"], Node: e.Extra["node"],
			Title: strings.TrimSpace(strings.TrimLeft(e.Title, "✓✗⚠⊘▶ ")), Cause: firstLine(e.Body),
			Since: timePtr(e.CreatedAt), Episode: fmt.Sprint(e.ID),
		}
		if e.URL != "" {
			it.Fixes = []needs.Fix{{Label: "Open", Link: e.URL}}
		}
		out = append(out, it)
	}
	return out, nil
}

// isInsecureJWTAlert is a boot's insecure JWT secret alert. Rows from
// before the alert carried its rule_id match on the title.
func isInsecureJWTAlert(e db.NotificationEvent) bool {
	if id := e.Extra["rule_id"]; id != "" {
		return id == serverstate.InsecureJWTRuleID
	}
	return strings.HasSuffix(e.Title, "Insecure JWT secret")
}

// needsPlatform reports kuso's own state: an unsafe JWT secret, an
// update, drifted platform pieces, the control-plane backup. Admin-only
// items (Project "").
func (h *ProjectsHandler) needsPlatform(ctx context.Context) ([]needs.Item, error) {
	var out []needs.Item
	if p := serverstate.InsecureJWT(); p != "" {
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindPlatform, "jwt-secret"), Kind: needs.KindPlatform, Severity: needs.Critical, Episode: p,
			Title:  "kuso's JWT secret is insecure",
			Cause:  p + ".",
			Impact: "Anyone who knows it can sign in as any user, admins included.",
			Fixes: []needs.Fix{{Label: "Rotate the secret", Note: "Set a new 32+ character random JWT_SECRET in Secret kuso/kuso-server-secrets and restart kuso-server " +
				"(this logs everyone out), or re-run hack/install.sh. Both need access to the server (ssh)."}},
		})
	}
	if h.Updater != nil {
		if st := h.Updater.State(); st.NeedsUpdate && st.Latest != "" {
			out = append(out, needs.Item{
				ID: needs.ID(needs.KindUpdate, st.Latest), Kind: needs.KindUpdate, Severity: needs.Low, Episode: st.Latest,
				Title:  fmt.Sprintf("kuso %s is available (you run %s)", st.Latest, st.Current),
				Impact: "Updates carry fixes; the further behind, the bigger each update.",
				Fixes:  []needs.Fix{{Label: "Update", CLI: "kuso upgrade", Link: "/settings/updates"}},
			})
		}
	}
	if h.Kube == nil || h.Kube.Clientset == nil || h.Kube.Dynamic == nil {
		return out, nil
	}
	items, err := platformdrift.Check(ctx, h.Kube, h.Namespace)
	if err != nil {
		return out, err
	}
	var outdated []string
	for _, it := range items {
		if n, ok := platformQuestion(it); ok {
			out = append(out, n)
		}
		if it.State == platformdrift.StateOutdated {
			outdated = append(outdated, it.Kind+" "+it.Name)
		}
	}
	if len(outdated) > 0 {
		sort.Strings(outdated)
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindDrift, "platform"), Kind: needs.KindDrift, Severity: needs.Medium, Episode: strings.Join(outdated, ","),
			Title:  fmt.Sprintf("%d platform pieces still run an older setup", len(outdated)),
			Cause:  "kuso can't update these itself: " + strings.Join(outdated, ", ") + ".",
			Impact: "Fixes in the newer setup (limits, security settings) are not in effect.",
			Fixes:  []needs.Fix{{Label: "See the differences", Link: "/settings/health", Note: "Applying them needs access to the server (ssh)."}},
		})
	}
	cp := backuphealth.Compute(ctx, h.Kube, h.Namespace)
	if cp.Configured && !cp.Healthy {
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindBackupFailing, "control-plane"), Kind: needs.KindBackupFailing, Severity: needs.Critical,
			Title:  "kuso's own database is not being backed up",
			Cause:  cp.Detail,
			Impact: "If this server is lost, every project's settings, users and history go with it.",
			Fixes:  []needs.Fix{{Label: "Open backup settings", Link: "/settings/backups", CLI: "kuso backup health"}},
		})
	}
	return out, nil
}

// platformQuestion is a platform object kuso can't update without an answer.
func platformQuestion(it platformdrift.Item) (needs.Item, bool) {
	id := it.Kind + "/" + it.Name
	n := needs.Item{
		ID: needs.ID(needs.KindDrift, "platform", id), Kind: needs.KindDrift, Severity: needs.Medium,
		Episode: string(it.State) + ":" + version.Version() + ":" + strings.Join(it.Fields, ","),
		Impact:  "It stays on the older version until you decide.",
	}
	cmd := "kuso upgrade resolve " + id
	switch it.State {
	case platformdrift.StateConflict:
		n.Title = "Your change to " + it.Name + " and the update's don't fit together"
		n.Cause = "Both changed " + strings.Join(it.Fields, ", ") + "."
		n.Fixes = []needs.Fix{
			{Label: "Keep your values", CLI: cmd + " --keep-mine", Link: "/settings/health"},
			{Label: "Take the update's values", CLI: cmd + " --take-release", Link: "/settings/health"},
		}
	case platformdrift.StateFailed:
		n.Title = "Updating " + it.Name + " failed"
		n.Cause = it.Detail
		n.Impact = "The pieces after it wait too."
		n.Fixes = []needs.Fix{
			{Label: "Try again", CLI: cmd + " --retry", Link: "/settings/health"},
			{Label: "Stay on the older version", CLI: cmd + " --keep-mine", Link: "/settings/health"},
		}
	default:
		return needs.Item{}, false
	}
	return n, true
}

// needsSandboxes reports sandboxes about to be removed.
func (h *ProjectsHandler) needsSandboxes(ctx context.Context) ([]needs.Item, error) {
	if h.Kube == nil || h.Kube.Dynamic == nil {
		return nil, nil
	}
	list, err := h.Kube.ListKusoRunsSelector(ctx, "", runs.LabelSandbox+"=true")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var out []needs.Item
	for _, r := range list {
		exp, perr := time.Parse(time.RFC3339, r.Annotations[runs.AnnSandboxExpiresAt])
		if perr != nil || exp.Before(now) || exp.Sub(now) > sandboxWarn {
			continue
		}
		project := r.Spec.Project
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindSandboxExpires, project, r.Name), Kind: needs.KindSandboxExpires, Severity: needs.Low,
			Project: project, Episode: r.Annotations[runs.AnnSandboxExpiresAt],
			Title:  fmt.Sprintf("Sandbox %s is removed in %d minutes", r.Name, int(exp.Sub(now).Minutes())),
			Impact: "Whatever runs in it, and its files, go with it.",
			Fixes:  []needs.Fix{needs.CommandFix("Give it more time", fmt.Sprintf("kuso sandbox extend %s %s", project, r.Name), "")},
		})
	}
	return out, nil
}

// personalNeeds are the caller's own items: API tokens about to expire and
// change requests waiting for their decision. None for a caller signed in
// with an API token: that is an agent or a script, which can neither make
// its owner's tokens nor decide requests, and the owner's token names are
// none of its business.
func (h *ProjectsHandler) personalNeeds(ctx context.Context, v needs.Viewer) []needs.Item {
	if h.DB == nil || v.Self == "" {
		return nil
	}
	if c, ok := auth.ClaimsFromContext(ctx); !ok || c.Strategy == "token" {
		return nil
	}
	return append(h.tokenNeeds(ctx, v.Self), h.changeRequestNeeds(ctx, v)...)
}

func (h *ProjectsHandler) tokenNeeds(ctx context.Context, userID string) []needs.Item {
	toks, err := h.DB.ListTokensForUser(ctx, userID)
	if err != nil {
		h.Logger.Warn("needs: list tokens", "err", err)
		return nil
	}
	now := time.Now()
	var out []needs.Item
	for _, t := range toks {
		// A token made to live a day is warned about a quarter of its life
		// ahead, not from birth.
		warn := min(tokenWarn, t.ExpiresAt.Sub(t.CreatedAt)/4)
		if !t.IsActive || t.ExpiresAt.Before(now) || t.ExpiresAt.Sub(now) > warn || selfRenewing(t.Name.String) {
			continue
		}
		name := t.Name.String
		if name == "" {
			name = t.ID
		}
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindTokenExpiring, t.ID), Kind: needs.KindTokenExpiring, Severity: needs.Medium, Self: userID,
			Episode: t.ExpiresAt.UTC().Format(time.RFC3339),
			Title:   fmt.Sprintf("Your API token %q expires in %s", name, expiresIn(t.ExpiresAt.Sub(now))),
			Impact:  "Whatever uses it (CI, an agent, a script) stops working when it does.",
			Fixes:   []needs.Fix{{Label: "Make a new token", CLI: "kuso token create --help", Link: "/settings/tokens"}},
		})
	}
	return out
}

// selfRenewing: the token of an agent `kuso setup agent` made, which the
// CLI renews itself whenever the agent runs.
func selfRenewing(name string) bool {
	return strings.HasPrefix(name, "agent:")
}

// changeRequestNeeds is one item per project with change requests the
// caller may decide.
func (h *ProjectsHandler) changeRequestNeeds(ctx context.Context, v needs.Viewer) []needs.Item {
	var projects []string
	if v.Admin {
		all, err := h.Svc.List(ctx)
		if err != nil {
			h.Logger.Warn("needs: change requests: list projects", "err", err)
			return nil
		}
		for _, p := range all {
			projects = append(projects, p.Name)
		}
	} else {
		for p := range v.Projects {
			projects = append(projects, p)
		}
	}
	projects = slices.DeleteFunc(projects, func(p string) bool { return !mayDecide(ctx, h.DB, p) })
	if len(projects) == 0 {
		return nil
	}
	pending, err := h.DB.ListChangeRequests(ctx, db.ChangeFilter{Projects: projects, Status: db.ChangePending})
	if err != nil {
		h.Logger.Warn("needs: change requests", "err", err)
		return nil
	}
	byProject := map[string][]db.ChangeRequest{}
	for _, cr := range pending {
		if cr.RequestedBy != v.Self && slices.Contains(projects, cr.Project) {
			byProject[cr.Project] = append(byProject[cr.Project], cr)
		}
	}
	var out []needs.Item
	for _, p := range slices.Sorted(maps.Keys(byProject)) {
		crs := byProject[p] // newest first
		title := fmt.Sprintf("A change request in %s waits for your decision", p)
		if len(crs) > 1 {
			title = fmt.Sprintf("%d change requests in %s wait for your decision", len(crs), p)
		}
		first := crs[len(crs)-1]
		since := first.CreatedAt
		out = append(out, needs.Item{
			ID: needs.ID(needs.KindChangeRequest, p), Kind: needs.KindChangeRequest, Severity: needs.Medium,
			Project: p, Self: v.Self, Episode: crs[0].ID, Since: &since,
			Title:  title,
			Cause:  fmt.Sprintf("%s asked to %s", first.RequesterName, first.Summary),
			Impact: fmt.Sprintf("Nothing changes until someone decides; it expires on %s.", first.ExpiresAt.UTC().Format("Jan 2")),
			Fixes:  []needs.Fix{needs.CommandFix("Review and decide", "kuso request list --project "+p+" --status pending", "/projects/"+p+"/settings")},
		})
	}
	return out
}

// expiresIn is d in whole days, or hours under two days: "0 days" for a
// token with 23 hours left reads as already gone.
func expiresIn(d time.Duration) string {
	if h := int(d.Hours()); h < 48 {
		if h <= 1 {
			return "an hour"
		}
		return fmt.Sprintf("%d hours", h)
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}
