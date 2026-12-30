package alerts

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/rollout"
	"kuso/server/internal/uptime"
)

// Defaults for the workload kinds when a rule leaves a threshold unset.
const (
	defaultCrashRestarts   = 3
	defaultHealthcheckMins = 5
)

// Build annotations the poller stamps (mirrors builds.AnnBuildPhase /
// AnnBuildCompletedAt; alerts can't import builds without a cycle risk).
const (
	annBuildPhase       = "kuso.sislelabs.com/build-phase"
	annBuildCompletedAt = "kuso.sislelabs.com/build-completed-at"
)

// ---- crashloop ---------------------------------------------------------

func (e *Engine) evalCrashloop(ctx context.Context, r *db.AlertRule, now time.Time) (finding, error) {
	envs, err := e.scopedEnvs(ctx, r)
	if err != nil || len(envs) == 0 {
		return finding{}, err
	}
	pods := map[string][]*corev1.Pod{}
	for _, t := range envs {
		ps, err := e.envPods(ctx, t)
		if err != nil {
			return finding{}, err
		}
		pods[t.name] = ps
	}
	return crashloopFinding(envs, pods, thresholdInt(r, defaultCrashRestarts), ruleWindow(r), now), nil
}

// envPods lists an env's pods, from the informer when it's warm.
func (e *Engine) envPods(ctx context.Context, t envTarget) ([]*corev1.Pod, error) {
	sel := labels.SelectorFromSet(labels.Set{"app.kubernetes.io/instance": t.name})
	if e.Kube.Cache != nil {
		if cached, ok := e.Kube.Cache.ListPodsByInstance(t.namespace, t.name); ok {
			return cached, nil
		}
	}
	if e.Kube.Clientset == nil {
		return nil, nil
	}
	list, err := e.Kube.Clientset.CoreV1().Pods(t.namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return nil, fmt.Errorf("list pods %s/%s: %w", t.namespace, t.name, err)
	}
	out := make([]*corev1.Pod, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, &list.Items[i])
	}
	return out, nil
}

// crashloopFinding flags an env when one of its containers is backing off
// right now, or has restarted at least `restarts` times with the latest
// restart inside the window. Kubernetes only keeps a cumulative restart
// count, so "recent" is judged by when the last run ended.
func crashloopFinding(envs []envTarget, pods map[string][]*corev1.Pod, restarts int64, window time.Duration, now time.Time) finding {
	var f finding
	for _, t := range envs {
		for _, p := range pods[t.name] {
			if p.DeletionTimestamp != nil || p.Labels["job-name"] != "" {
				continue
			}
			for _, c := range p.Status.ContainerStatuses {
				backingOff := c.State.Waiting != nil && c.State.Waiting.Reason == "CrashLoopBackOff"
				recent := false
				if term := c.LastTerminationState.Terminated; term != nil {
					recent = now.Sub(term.FinishedAt.Time) <= window
				}
				if backingOff || (int64(c.RestartCount) >= restarts && recent) {
					f.add(t.name, fmt.Sprintf("%s: container %s restarted %d times%s",
						t.scope(), c.Name, c.RestartCount, crashSuffix(backingOff)))
					break
				}
			}
			if _, hit := f.details[t.name]; hit {
				break
			}
		}
	}
	sort.Strings(f.targets)
	return f
}

func crashSuffix(backingOff bool) string {
	if backingOff {
		return " and is in CrashLoopBackOff"
	}
	return ""
}

// ---- deploy_failed -----------------------------------------------------

func (e *Engine) evalDeployFailed(ctx context.Context, r *db.AlertRule, now time.Time) (finding, error) {
	all, err := e.Kube.ListKusoBuilds(ctx, "")
	if err != nil {
		return finding{}, fmt.Errorf("list builds: %w", err)
	}
	svcs, err := e.Kube.ListKusoServices(ctx, "")
	if err != nil {
		return finding{}, fmt.Errorf("list services: %w", err)
	}
	archived, err := e.archivedBuilds(ctx, r, all)
	if err != nil {
		return finding{}, err
	}
	all, live, err := e.buildsForEnv(ctx, r, append(all, archived...), svcs)
	if err != nil {
		return finding{}, err
	}
	return deployFailedFinding(r, all, live, now), nil
}

// archivedBuilds reads what became of a firing rule's builds since it fired:
// the retention sweep deletes the CRs after a day.
func (e *Engine) archivedBuilds(ctx context.Context, r *db.AlertRule, live []kube.KusoBuild) ([]kube.KusoBuild, error) {
	if e.DB == nil || r.FiringSince == nil || len(r.FiringTargets) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(live))
	for i := range live {
		seen[live[i].Name] = true
	}
	var out []kube.KusoBuild
	for _, phase := range []string{"succeeded", "failed", "release-failed"} {
		recs, err := e.DB.ListBuildRecordsSince(ctx, *r.FiringSince, phase)
		if err != nil {
			return nil, err
		}
		for _, rec := range recs {
			key := rec.Project + "/" + rec.Service
			if seen[rec.BuildName] || !slices.Contains(r.FiringTargets, key) {
				continue
			}
			out = append(out, kube.KusoBuild{
				ObjectMeta: metav1.ObjectMeta{Name: rec.BuildName, Annotations: map[string]string{
					annBuildPhase: rec.Status, annBuildCompletedAt: rec.FinishedAt,
					builds.AnnPreviewEnv: rec.PreviewEnv, builds.AnnTargetEnv: rec.TargetEnv,
				}},
				Spec: kube.KusoBuildSpec{Project: rec.Project, Service: rec.Project + "-" + rec.Service, Branch: rec.Branch, Ref: rec.CommitSha},
			})
		}
	}
	return out, nil
}

// buildsForEnv keeps the builds that deploy to an env the rule covers, and
// the services that have one. Without an env the rule covers each service's
// own environment, not its previews and named environments: their builds
// must neither open nor close an alert about it.
func (e *Engine) buildsForEnv(ctx context.Context, r *db.AlertRule, all []kube.KusoBuild, svcs []kube.KusoService) ([]kube.KusoBuild, map[string]bool, error) {
	var envs []kube.KusoEnvironment
	var err error
	if r.Project != "" {
		envs, err = e.Kube.ListProjectEnvironments(ctx, "", r.Project)
	} else {
		envs, err = e.Kube.ListKusoEnvironments(ctx, "")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("list environments: %w", err)
	}
	projs, err := e.Kube.ListKusoProjects(ctx, "")
	if err != nil {
		return nil, nil, fmt.Errorf("list projects: %w", err)
	}
	projByName := make(map[string]*kube.KusoProject, len(projs))
	for i := range projs {
		projByName[projs[i].Name] = &projs[i]
	}
	live := map[string]bool{}
	var out []kube.KusoBuild
	for i := range envs {
		env := &envs[i]
		if !inScope(r, toEnvTarget(env)) {
			continue
		}
		if r.Env == "" && (kube.IsPreviewEnv(env) || env.Spec.Kind == "custom") {
			continue
		}
		live[env.Spec.Project+"/"+strings.TrimPrefix(env.Spec.Service, env.Spec.Project+"-")] = true
		var svc *kube.KusoService
		for j := range svcs {
			if svcs[j].Name == env.Spec.Service && svcs[j].Namespace == env.Namespace {
				svc = &svcs[j]
			}
		}
		branch := builds.EffectiveDefaultBranch(projByName[env.Spec.Project], svc)
		for j := range all {
			if builds.DeploysTo(&all[j], env, branch) {
				out = append(out, all[j])
			}
		}
	}
	return out, live, nil
}

// deployFailedFinding flags a service whose newest finished build failed
// (build or release hook). Only failures inside the window open a target,
// so a new rule doesn't page for last month's broken branch; an open
// target stays firing until a later build of that service succeeds.
// Cancelled builds (deleted branch, superseded) are not failures. live holds
// the "project/service" keys that still exist.
func deployFailedFinding(r *db.AlertRule, builds []kube.KusoBuild, live map[string]bool, now time.Time) finding {
	type latest struct {
		at    time.Time
		phase string
		ref   string
	}
	newest := map[string]latest{}
	for i := range builds {
		b := &builds[i]
		phase := b.Annotations[annBuildPhase]
		if phase != "succeeded" && phase != "failed" && phase != "release-failed" {
			continue
		}
		project := b.Spec.Project
		svc := strings.TrimPrefix(b.Spec.Service, project+"-")
		if r.Project != "" && project != r.Project {
			continue
		}
		if r.Service != "" && svc != r.Service {
			continue
		}
		at, err := time.Parse(time.RFC3339, b.Annotations[annBuildCompletedAt])
		if err != nil {
			continue
		}
		key := project + "/" + svc
		if cur, ok := newest[key]; !ok || at.After(cur.at) {
			newest[key] = latest{at: at, phase: phase, ref: buildRefLabel(b)}
		}
	}
	firing := map[string]bool{}
	for _, t := range r.FiringTargets {
		firing[t] = true
	}
	window := ruleWindow(r)
	var f finding
	for key, l := range newest {
		if l.phase == "succeeded" {
			continue
		}
		if !firing[key] && now.Sub(l.at) > window {
			continue
		}
		what := "build"
		if l.ref != "" {
			what += " of " + l.ref
		}
		what += " failed"
		if l.phase == "release-failed" {
			what = "release hook failed"
			if l.ref != "" {
				what += " for " + l.ref
			}
			what += "; the previous version keeps serving"
		}
		f.add(key, key+": "+what)
	}
	for _, key := range r.FiringTargets {
		if _, known := newest[key]; !known && live[key] {
			f.add(key, key+": the last build failed")
		}
	}
	sort.Strings(f.targets)
	return f
}

// ---- healthcheck_failing -----------------------------------------------

func (e *Engine) evalHealthcheck(ctx context.Context, r *db.AlertRule, now time.Time) (finding, error) {
	if e.DB == nil {
		return finding{}, nil
	}
	rows, err := e.DB.ListUptimeStates(ctx, r.Project)
	if err != nil {
		return finding{}, err
	}
	if r.Env == "" && r.Service == "" {
		return healthcheckFinding(r, rows, now), nil
	}
	haveKube := e.Kube != nil && e.Kube.Dynamic != nil
	if r.Env != "" && !haveKube {
		return finding{}, nil
	}
	var envs []envTarget
	if haveKube {
		if envs, err = e.scopedEnvs(ctx, r); err != nil {
			return finding{}, err
		}
	}
	if r.Env != "" {
		rows = slices.DeleteFunc(rows, func(row db.UptimeState) bool {
			return !slices.ContainsFunc(envs, func(t envTarget) bool { return t.namespace == row.Namespace && t.name == row.Env })
		})
	}
	// A rule on staging, a worker or a service with uptime checks off would
	// look healthy for ever. An open one is left to close.
	covered := slices.ContainsFunc(rows, func(row db.UptimeState) bool { return r.Service == "" || row.Service == r.Service })
	if !covered && len(envs) > 0 && len(r.FiringTargets) == 0 && !uptime.Disabled() {
		return finding{}, fmt.Errorf("no uptime check covers %s: they run for production web services that have them on",
			notify.Scope(r.Project, r.Service, r.Env))
	}
	return healthcheckFinding(r, rows, now), nil
}

// healthcheckFinding flags an env whose uptime check has been failing for
// at least ThresholdInt minutes. Paused envs (stopped, sleeping, rolling
// out) are left alone. A row whose last check is stale is the uptime loop
// being down, not the service: it opens nothing and closes nothing.
func healthcheckFinding(r *db.AlertRule, rows []db.UptimeState, now time.Time) finding {
	minFor := time.Duration(thresholdInt(r, defaultHealthcheckMins)) * time.Minute
	var f finding
	for _, row := range rows {
		if r.Project != "" && row.Project != r.Project {
			continue
		}
		if r.Service != "" && row.Service != r.Service {
			continue
		}
		if row.Paused != "" || row.DownSince.IsZero() || row.LastCheckedAt.IsZero() {
			continue
		}
		key := row.Namespace + "/" + row.Env
		if now.Sub(row.LastCheckedAt) > uptime.StaleAfter && !slices.Contains(r.FiringTargets, key) {
			continue
		}
		down := now.Sub(row.DownSince)
		if down < minFor {
			continue
		}
		detail := fmt.Sprintf("%s/%s (%s): uptime check failing for %s", row.Project, row.Service, row.Env, shortDuration(down))
		if row.LastError != "" {
			detail += " — " + summary(row.LastError, 120)
		} else if row.LastStatusCode != 0 {
			detail += fmt.Sprintf(" — HTTP %d", row.LastStatusCode)
		}
		f.add(key, detail)
	}
	sort.Strings(f.targets)
	return f
}

// ---- rollout_failing ---------------------------------------------------

func (e *Engine) evalRolloutFailing(ctx context.Context, r *db.AlertRule, now time.Time) (finding, error) {
	envs, err := e.scopedEnvs(ctx, r)
	if err != nil || len(envs) == 0 {
		return finding{}, err
	}
	pods := map[string][]*corev1.Pod{}
	deadline := map[string]bool{}
	for _, t := range envs {
		ps, err := e.envPods(ctx, t)
		if err != nil {
			return finding{}, err
		}
		pods[t.name] = ps
		if e.Kube.Cache != nil {
			if dep, ok := e.Kube.Cache.GetDeployment(t.namespace, t.name); ok {
				deadline[t.name] = rollout.DeadlineExceeded(dep)
			}
		}
	}
	return rolloutFailingFinding(envs, pods, deadline, now), nil
}

// rolloutFailingFinding flags an env whose new ReplicaSet's pods fail while
// an older one keeps serving: the same verdict as the service state
// "rollout_failing", so the alert and the dashboard agree. The episode
// resolves when the rollout completes or the change is reverted.
func rolloutFailingFinding(envs []envTarget, pods map[string][]*corev1.Pod, deadline map[string]bool, now time.Time) finding {
	var f finding
	for _, t := range envs {
		r := rollout.Analyze(pods[t.name], t.healthcheck, deadline[t.name], now)
		if !r.Failing || !r.PreviousServing {
			continue
		}
		f.add(t.name, fmt.Sprintf("%s: %s; the previous version is still serving", t.scope(), r.Cause))
	}
	sort.Strings(f.targets)
	return f
}

var hexSHARe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// buildRefLabel names a build the way a person does: "main@c850e9b",
// not its CR name ("shop-api-c850e9b0ef35-mw883yzn").
func buildRefLabel(b *kube.KusoBuild) string {
	ref := b.Spec.Ref
	if hexSHARe.MatchString(ref) {
		ref = ref[:7]
	} else {
		ref = ""
	}
	switch {
	case b.Spec.Branch != "" && ref != "":
		return b.Spec.Branch + "@" + ref
	case b.Spec.Branch != "":
		return b.Spec.Branch
	}
	return ref
}
