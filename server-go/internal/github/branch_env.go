package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/builds"
	"kuso/server/internal/config"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// previewTarget is what a preview is made for: a pull request, or a branch
// (a branch env, KusoPreviewsSpec.BranchEnvs). Everything a preview is
// named by derives from it; see kube.BranchEnvScopePrefix.
type previewTarget struct {
	pr   int
	slug string // branch env only
	name string // branch env only: the branch
	url  string // the pull request's page, "" for a branch env
}

func targetOf(pr *PullRequestEvent) previewTarget {
	if pr.branchSlug != "" {
		return previewTarget{slug: pr.branchSlug, name: pr.HeadRef}
	}
	return previewTarget{pr: pr.Number, url: pr.URL}
}

func (t previewTarget) branch() bool { return t.slug != "" }

// suffix names the env CR ("<fqn>-<suffix>"), its Service and its per-env
// Secret.
func (t previewTarget) suffix() string {
	if t.branch() {
		return "br-" + t.slug
	}
	return "pr-" + strconv.Itoa(t.pr)
}

// scope is the env label every env, clone and Secret of the preview carries.
func (t previewTarget) scope() string { return "preview-" + t.suffix() }

// host is the public host of service short's preview.
func (t previewTarget) host(short, baseDomain string) string {
	if t.branch() {
		return short + "-" + t.slug + "." + baseDomain
	}
	return fmt.Sprintf("%s-pr-%d.%s", short, t.pr, baseDomain)
}

// cardLinks is where a notification about the preview leads: its pull
// request, or the service (project without one) when there is none.
func (t previewTarget) cardLinks(project, service string) (string, []builds.EnvelopeLink) {
	if t.url != "" {
		return t.url, []builds.EnvelopeLink{{Label: "Pull request", URL: t.url}}
	}
	if service != "" {
		return notify.ServiceLink(project, service, "", ""), nil
	}
	return "/projects/" + project, nil
}

func (t previewTarget) String() string {
	if t.branch() {
		return "branch " + t.name
	}
	return "PR #" + strconv.Itoa(t.pr)
}

func (t previewTarget) pullRequest(headRef string) *kube.KusoPullRequest {
	if t.branch() {
		return nil
	}
	return &kube.KusoPullRequest{Number: t.pr, HeadRef: headRef}
}

func (t previewTarget) commitMessage(title string) string {
	if t.branch() {
		return title
	}
	return fmt.Sprintf("PR #%d: %s", t.pr, title)
}

// cloneSelector selects the preview's addon clones.
func (t previewTarget) cloneSelector(project string) map[string]string {
	if t.branch() {
		return map[string]string{kube.LabelProject: project, kube.LabelPreviewBranch: t.slug}
	}
	return map[string]string{kube.LabelProject: project, "kuso.sislelabs.com/preview-pr": strconv.Itoa(t.pr)}
}

// stampPush records a push on a preview env: idle reclaim counts from it,
// and a pending reclaim warning no longer applies.
func stampPush(e *kube.KusoEnvironment, at time.Time) {
	if e.Annotations == nil {
		e.Annotations = map[string]string{}
	}
	e.Annotations[kube.AnnLastPushAt] = at.UTC().Format(time.RFC3339)
	delete(e.Annotations, kube.AnnReclaimWarnedAt)
}

// branchStatusContext is the commit status that links a branch env.
const branchStatusContext = "kuso/branch-env"

// branchPush is a push to a branch, from any git host.
type branchPush struct {
	Repo    string // owner/name on GitHub, the repo identity elsewhere
	RepoID  string // kube.RepoIdentity form
	Branch  string
	SHA     string
	Pusher  string
	Message string
	Changes PushChanges
	// Forge posts the commit status. nil = GitHub through the App.
	Forge Forge
	// Project limits the push to one project ("" = every project).
	Project string
	// shaOnBranch: the SHA came from a deploy-hook payload, so its build
	// must find it on Branch (see PullRequestEvent.shaOnBranch).
	shaOnBranch bool
}

// branchEnvServices returns the services of proj a push to b gives a branch
// env: they build from b's repo, b matches the project's branchEnvs pattern,
// and b is not a branch the service already deploys (its default branch, or
// one a persistent env tracks).
func branchEnvServices(proj *kube.KusoProject, svcItems []unstructured.Unstructured, b *branchPush, envBranches map[string]map[string]bool) []int {
	if !proj.Spec.Previews.BranchEnvsOn() || !kube.BranchEnvMatches(proj.Spec.Previews.BranchEnvs.Pattern, b.Branch) {
		return nil
	}
	var out []int
	for i := range svcItems {
		u := &svcItems[i]
		if !serviceRepoIDMatches(u, proj, b.RepoID) || svcPreviewsDisabled(u) || isEnvGroupCloneService(u) {
			continue
		}
		short := strings.TrimPrefix(u.GetName(), proj.Name+"-")
		if _, svcBranch := serviceEffectiveRepo(u, proj); b.Branch == svcBranch || envBranches[short][b.Branch] {
			continue
		}
		out = append(out, i)
	}
	return out
}

// deployBranchEnvs brings up or refreshes the branch env of b for proj.
// It reuses the PR preview path end to end (ensurePreviewEnv): own database
// clones seeded from staging, staging's config, the previews password.
// Returns the number of services that got their env, and what a redelivery
// could fix.
func (d *Dispatcher) deployBranchEnvs(ctx context.Context, proj *kube.KusoProject, svcItems []unstructured.Unstructured, b *branchPush, envBranches map[string]map[string]bool) (int, error) {
	idx := branchEnvServices(proj, svcItems, b, envBranches)
	if len(idx) == 0 {
		return 0, nil
	}
	ns := d.nsFor(ctx, proj.Name)
	ev := &PullRequestEvent{
		Action:      PRActionSynchronize,
		Repo:        b.Repo,
		RepoID:      b.RepoID,
		Title:       firstLine(b.Message),
		Author:      b.Pusher,
		HeadRef:     b.Branch,
		HeadSHA:     b.SHA,
		BaseRef:     projectDefaultBranch(proj),
		Project:     proj.Name,
		Forge:       b.Forge,
		branchSlug:  d.branchEnvSlug(ctx, ns, proj.Name, b.Branch),
		shaOnBranch: b.shaOnBranch,
	}
	t := targetOf(ev)
	if err := d.branchEnvRoom(ctx, ns, proj, t); err != nil {
		d.Logger.Warn("branch env refused", "project", proj.Name, "branch", b.Branch, "err", err)
		d.notifyPreviewRefused(proj.Name, "", t, err)
		d.postBranchStatus(ctx, proj, b, CIStateFailure, truncateStatus(err.Error()), "")
		if refused(err) {
			return 0, nil
		}
		return 0, reportedError{err}
	}
	requestedBase := ""
	for _, tr := range proj.Spec.Previews.Triggers {
		if tr.Branch == ev.BaseRef {
			requestedBase = tr.BaseEnv
			break
		}
	}
	previewed := map[string]bool{}
	var noBase []string
	type candidate struct {
		fqn  string
		base *previewBase
	}
	var candidates []candidate
	var failed []error
	for _, i := range idx {
		fqn := svcItems[i].GetName()
		short := strings.TrimPrefix(fqn, proj.Name+"-")
		existing := false
		if e, err := d.Kube.GetKusoEnvironment(ctx, ns, fqn+"-"+t.suffix()); err == nil && e != nil && e.DeletionTimestamp == nil {
			existing = true
			previewed[short] = true
		}
		if ok, reason := pushTouchesService(serviceWatchPaths(&svcItems[i]), b.Changes); !ok {
			d.Logger.Info("branch env skipped", "project", proj.Name, "service", short, "branch", b.Branch, "existing", existing, "reason", reason)
			continue
		}
		base, err := d.resolvePreviewBase(ctx, ns, proj.Name, fqn, ev.BaseRef, requestedBase)
		if errors.Is(err, errNoStagingEnv) {
			noBase = append(noBase, short)
			continue
		}
		if err != nil {
			d.Logger.Warn("resolve branch env base", "service", fqn, "branch", b.Branch, "err", err)
			failed = append(failed, fmt.Errorf("branch env of %s: %w", fqn, err))
			continue
		}
		previewed[short] = true
		candidates = append(candidates, candidate{fqn: fqn, base: base})
	}
	deployed := 0
	host := ""
	for _, c := range candidates {
		if err := d.ensurePreviewEnv(ctx, proj, c.fqn, ev, c.base, previewed); err != nil {
			d.Logger.Warn("ensure branch env", "service", c.fqn, "branch", b.Branch, "err", err)
			if !refused(err) {
				failed = append(failed, fmt.Errorf("branch env of %s: %w", c.fqn, err))
			}
			continue
		}
		if host == "" {
			host = t.host(strings.TrimPrefix(c.fqn, proj.Name+"-"), previewBaseDomain(proj))
		}
		deployed++
	}
	if len(noBase) > 0 {
		d.reportPreviewSkipped(ctx, proj, ev, previewBaseName(requestedBase), noBase, deployed == 0)
	}
	if deployed > 0 {
		d.postBranchStatus(ctx, proj, b, CIStateSuccess, "Environment for this branch: https://"+host, "https://"+host)
	}
	return deployed, errors.Join(failed...)
}

// branchEnvScopes are the env labels branch's envs may carry: its slug, and
// the slug an env made before every changed name got a hash was given.
func branchEnvScopes(branch string) []string {
	out := []string{kube.BranchEnvScopePrefix + kube.BranchSlug(branch)}
	if old := kube.BranchEnvScopePrefix + kube.LegacyBranchSlug(branch); old != out[0] {
		out = append(out, old)
	}
	return out
}

// branchEnvSlug is the slug of branch's env: the legacy one while an env of
// this branch still carries it, else kube.BranchSlug.
func (d *Dispatcher) branchEnvSlug(ctx context.Context, ns, project, branch string) string {
	if old := kube.LegacyBranchSlug(branch); old != kube.BranchSlug(branch) {
		envs, err := d.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project, kube.LabelEnv: kube.BranchEnvScopePrefix + old})
		if err == nil && slices.ContainsFunc(envs, func(e kube.KusoEnvironment) bool {
			return kube.IsBranchEnv(&e) && e.DeletionTimestamp == nil && e.Spec.Branch == branch
		}) {
			return old
		}
	}
	return kube.BranchSlug(branch)
}

// branchEnvRoom refuses a new branch env once the project runs
// BranchEnvs.Limit() of them. A branch that already has one always fits.
func (d *Dispatcher) branchEnvRoom(ctx context.Context, ns string, proj *kube.KusoProject, t previewTarget) error {
	envs, err := d.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: proj.Name})
	if err != nil {
		return fmt.Errorf("list environments: %w", err)
	}
	scopes := map[string]bool{}
	for i := range envs {
		e := &envs[i]
		if !kube.IsBranchEnv(e) || e.DeletionTimestamp != nil {
			continue
		}
		scopes[e.Labels[kube.LabelEnv]] = true
	}
	if scopes[t.scope()] {
		return nil
	}
	if limit := proj.Spec.Previews.BranchEnvs.Limit(); len(scopes) >= limit {
		return refusedError{fmt.Errorf("the project already runs %d branch environments (the most it may); delete one or raise previews.branchEnvs.max", limit)}
	}
	return nil
}

// teardownBranchEnvs deletes every env of branch in proj, with its data
// (projects.Service.DeleteEnvironment), whatever the project's settings say
// now: a branch env outlives a pattern change until its branch goes. The
// error is what a redelivery could fix.
func (d *Dispatcher) teardownBranchEnvs(ctx context.Context, proj *kube.KusoProject, repoID, branch string) error {
	ns := d.nsFor(ctx, proj.Name)
	var envs []kube.KusoEnvironment
	for _, scope := range branchEnvScopes(branch) {
		l, err := d.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: proj.Name, kube.LabelEnv: scope})
		if err != nil {
			return fmt.Errorf("list branch envs of %s: %w", proj.Name, err)
		}
		envs = append(envs, l...)
	}
	svcItems, err := d.listProjectServices(ctx, proj.Name)
	if err != nil {
		return fmt.Errorf("list services of %s: %w", proj.Name, err)
	}
	repoOf := map[string]bool{}
	for i := range svcItems {
		repoOf[svcItems[i].GetName()] = serviceRepoIDMatches(&svcItems[i], proj, repoID)
	}
	var names []string
	hasEnv := map[string]bool{}
	for i := range envs {
		e := &envs[i]
		if !kube.IsBranchEnv(e) || e.Spec.Project != proj.Name || e.Spec.Branch != branch || !repoOf[e.Spec.Service] {
			continue
		}
		names = append(names, e.Name)
		hasEnv[e.Spec.Service] = true
	}
	// Deleting an env closes its problems; one that never came up has none
	// to delete.
	var missing []string
	for fqn, tracks := range repoOf {
		if tracks && !hasEnv[fqn] {
			missing = append(missing, strings.TrimPrefix(fqn, proj.Name+"-"))
		}
	}
	d.previewRemoved(ctx, proj.Name, previewTarget{slug: kube.BranchSlug(branch), name: branch}, missing)
	if len(names) == 0 {
		return nil
	}
	if d.Builds != nil {
		if _, err := d.Builds.CancelPreviewBuilds(ctx, proj.Name, names, "ref deleted (branch deleted)"); err != nil {
			d.Logger.Warn("cancel branch env builds", "project", proj.Name, "branch", branch, "err", err)
		}
	}
	if d.DeleteEnvironment == nil {
		d.Logger.Warn("branch deleted but environment delete is not wired; the TTL sweep removes it later", "project", proj.Name, "branch", branch)
		return nil
	}
	deleted := 0
	var failed []error
	for _, n := range names {
		if err := d.DeleteEnvironment(ctx, proj.Name, n); err != nil {
			failed = append(failed, fmt.Errorf("delete branch env %s: %w", n, err))
			continue
		}
		deleted++
	}
	d.Logger.Info("branch deleted → branch envs removed", "project", proj.Name, "branch", branch, "deleted", deleted)
	return errors.Join(failed...)
}

// postBranchStatus sets the kuso/branch-env commit status on the pushed
// commit. Best-effort.
func (d *Dispatcher) postBranchStatus(ctx context.Context, proj *kube.KusoProject, b *branchPush, state, desc, target string) {
	if b.SHA == "" {
		return
	}
	forge := b.Forge
	if forge == nil {
		inst := int64(0)
		if proj.Spec.GitHub != nil {
			inst = proj.Spec.GitHub.InstallationID
		}
		forge = &githubForge{c: d.Client, installationID: inst, repo: b.Repo}
	}
	if err := forge.PostStatus(ctx, b.SHA, CommitStatusInput{State: state, Context: branchStatusContext, Description: desc, TargetURL: target}); err != nil {
		d.Logger.Debug("branch env commit status", "project", proj.Name, "branch", b.Branch, "err", err)
	}
}

// previewBaseDomain is the domain preview hosts of proj live under.
func previewBaseDomain(proj *kube.KusoProject) string {
	if proj.Spec.Previews != nil && proj.Spec.Previews.BaseDomain != "" {
		return proj.Spec.Previews.BaseDomain
	}
	if proj.Spec.BaseDomain != "" {
		return proj.Spec.BaseDomain
	}
	return proj.Name + "." + config.DefaultBaseDomain()
}

// onBranchPush runs the branch env side of a push for every project, or
// only b.Project. deleted pushes tear the branch's envs down. The error is
// what a redelivery could fix.
func (d *Dispatcher) onBranchPush(ctx context.Context, b *branchPush, deleted bool) error {
	projects, err := d.listProjects(ctx)
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}
	var failed []error
	for i := range projects {
		proj := &projects[i]
		if b.Project != "" && proj.Name != b.Project {
			continue
		}
		if deleted {
			failed = append(failed, d.teardownBranchEnvs(ctx, proj, b.RepoID, b.Branch))
			continue
		}
		if !proj.Spec.Previews.BranchEnvsOn() {
			continue
		}
		svcItems, err := d.listProjectServices(ctx, proj.Name)
		if err != nil {
			failed = append(failed, fmt.Errorf("list services of %s: %w", proj.Name, err))
			continue
		}
		tracked, err := d.envBranchesByService(ctx, proj.Name)
		if err != nil {
			failed = append(failed, fmt.Errorf("branches %s deploys: %w", proj.Name, err))
			continue
		}
		_, err = d.deployBranchEnvs(ctx, proj, svcItems, b, tracked)
		failed = append(failed, err)
	}
	return errors.Join(failed...)
}

// hookBranchTimeout bounds one hook-delivered branch push, like a GitHub
// delivery.
const hookBranchTimeout = 5 * time.Minute

// hookAnswerWait is how long a deploy hook's sender waits for the outcome.
// Gitea gives up after 5 seconds, GitLab and GitHub after 10.
const hookAnswerWait = 4 * time.Second

// DispatchHookBranchPush runs the branch env side of a push the deploy hook
// of project/service received (GitLab, Gitea, Forgejo, or a GitHub repo
// webhook). The caller has checked the delivery's signature against the
// hook's webhook secret: the hook URL alone must not create or delete
// environments. The pushed SHA builds only if the clone finds it on the
// branch. It only touches project; the work is ordered per ref like GitHub
// deliveries. newForge builds the host client
// for the commit status; nil = no status.
//
// A failure within hookAnswerWait is returned, so the host marks the delivery
// failed and it can be sent again. Every failure is reported to the bell.
func (d *Dispatcher) DispatchHookBranchPush(parent context.Context, project, service, branch, sha, pusher, message string, changes PushChanges, deleted bool,
	newForge func(repoURL, token string) (HookForge, error)) error {
	ns := d.nsFor(parent, project)
	svc, err := d.Kube.GetKusoService(parent, ns, project+"-"+service)
	if err != nil {
		return fmt.Errorf("get service %s/%s: %w", project, service, err)
	}
	proj, err := d.Kube.GetKusoProject(parent, d.Namespace, project)
	if err != nil {
		return fmt.Errorf("get project %s: %w", project, err)
	}
	repoURL, tokenSecret := "", ""
	if svc.Spec.Repo != nil {
		repoURL, tokenSecret = svc.Spec.Repo.URL, svc.Spec.Repo.TokenSecret
	}
	if repoURL == "" && proj.Spec.DefaultRepo != nil {
		repoURL = proj.Spec.DefaultRepo.URL
	}
	if repoURL == "" {
		return fmt.Errorf("%w: %s/%s has no repository", ErrHookSkipped, project, service)
	}
	if deleted {
		found := false
		for _, scope := range branchEnvScopes(branch) {
			envs, err := d.Kube.ListKusoEnvironmentsByLabels(parent, ns, map[string]string{kube.LabelProject: project, kube.LabelEnv: scope})
			if err != nil {
				return fmt.Errorf("list branch envs: %w", err)
			}
			found = found || slices.ContainsFunc(envs, func(e kube.KusoEnvironment) bool { return e.Spec.Branch == branch })
		}
		if !found {
			return fmt.Errorf("%w: branch %s has no environment", ErrHookSkipped, branch)
		}
	} else if !proj.Spec.Previews.BranchEnvsOn() || !kube.BranchEnvMatches(proj.Spec.Previews.BranchEnvs.Pattern, branch) {
		return fmt.Errorf("%w: branch %s gets no branch environment in %s", ErrHookSkipped, branch, project)
	}
	repoID := kube.RepoIdentity(repoURL)
	b := &branchPush{Repo: repoID, RepoID: repoID, Branch: branch, SHA: sha, Pusher: pusher, Message: message, Changes: changes, Project: project, shaOnBranch: true}
	key := "push:" + strings.ToLower(repoID) + "@refs/heads/" + branch
	push := notify.PushEvent{Source: "Deploy hook", Key: "hook:" + project + ":" + key}
	done := make(chan error, 1)
	run := func() {
		ctx, cancel := context.WithTimeout(parent, hookBranchTimeout)
		defer cancel()
		if !deleted && newForge != nil {
			token := ""
			if tokenSecret != "" {
				if sec, err := d.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, tokenSecret, metav1.GetOptions{}); err == nil {
					token = string(sec.Data[kube.RepoTokenSecretKey])
				}
			}
			if f, err := newForge(repoURL, token); err == nil {
				b.Forge = f
			}
		}
		err := d.onBranchPush(ctx, b, deleted)
		if err != nil {
			d.Logger.Error("hook branch push", "project", project, "repo", repoID, "branch", branch, "err", err)
			d.notifyDispatchFailed(push, hookRedeliverFrom, "the push to "+branch+" of "+repoID, err)
		} else {
			d.pushHandled(ctx, push)
		}
		done <- err
	}
	d.serial.submit(key, run)
	select {
	case err := <-done:
		return err
	case <-time.After(hookAnswerWait):
		return nil
	}
}
