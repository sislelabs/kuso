package deps

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/serverstate"
)

const (
	TickInterval = time.Minute
	// repoDebounce absorbs a burst of pushes to one repo into one run.
	repoDebounce = 5 * time.Minute
	// launchRetry spaces out retries of a failed daily launch (token mint,
	// apiserver) instead of retrying every tick.
	launchRetry = 15 * time.Minute

	annotationStartedAt = "kuso.sislelabs.com/deps-started-at"
	// annotationPending lists the owner/repo names a chunked run still has
	// to do after this Job; annotationContinues names the Job a chunk
	// carries on from.
	annotationPending   = "kuso.sislelabs.com/deps-pending"
	annotationContinues = "kuso.sislelabs.com/deps-continues"
	// defaultChunkRepos keeps a Job's repos inside its token's hour:
	// lockfile updates take minutes per repo.
	defaultChunkRepos = 4
)

var ErrDisabled = errors.New("dependency updates are turned off")

// ErrMissingPermissions means the App installation lacks a permission a
// run needs: GitHub would refuse the token, or (statuses:write) kuso's
// deploy check would never reach the PRs and Renovate would merge on CI
// alone. Such installations don't run.
var ErrMissingPermissions = errors.New("GitHub App installation lacks permissions")

// ErrInaccessibleRepos means the installation reaches none of a run's repos.
var ErrInaccessibleRepos = errors.New("the GitHub App can't access the repos (deleted, renamed, or not in the App's repository list)")

// PermissionError says what installation inst lacks and how to fix it.
func PermissionError(inst int64, missing []string) error {
	return fmt.Errorf("%w for dependency updates: installation %d needs %s (add them in the App's settings on GitHub, then accept the new permissions on the account)",
		ErrMissingPermissions, inst, strings.Join(missing, ", "))
}

// ImageFromEnv is the Renovate image: KUSO_DEPS_IMAGE or the pinned one.
func ImageFromEnv() string {
	if v := os.Getenv("KUSO_DEPS_IMAGE"); v != "" {
		return v
	}
	return RenovateImage
}

// Worker launches Renovate Jobs, one per GitHub App installation. It keeps
// no state of its own beyond debounce timers: "ran today" and "still
// running" are read from the Jobs, so a new leader carries on.
type Worker struct {
	Kube      *kube.Client
	Namespace string
	Image     string
	// Author is the commit author when Identity is nil or fails.
	Author   string
	Settings func() Settings
	// Mint makes the run's token. inaccessible names the repos it leaves
	// out because the installation can't reach them; the token is empty
	// when that is all of them.
	Mint func(ctx context.Context, inst int64, repos []string) (token string, inaccessible []string, err error)
	// Identity returns the App's bot login and git author.
	Identity func(ctx context.Context) (username, gitAuthor string, err error)
	// Installation resolves the installation of a repo whose services pin
	// none; nil = those services are left out.
	Installation InstallationResolver
	// MissingPermissions lists what an installation lacks for a run; one
	// that lacks anything isn't launched. nil = not checked.
	MissingPermissions func(ctx context.Context, inst int64) ([]string, error)
	// ChunkRepos is the most repos one Job runs; 0 = defaultChunkRepos.
	ChunkRepos int
	Now        func() time.Time
	Logger     *slog.Logger
	// Beat stamps liveness; nil = the LoopDeps heartbeat.
	Beat func()

	mu sync.Mutex
	// repoTriggered is when TriggerRepo last launched each owner/repo.
	repoTriggered map[string]time.Time
	// retryAt holds back the daily launch of an installation after a failure.
	retryAt map[int64]time.Time
	// repoQueued holds TriggerRepo calls and run requests that found their
	// installation busy, keyed to when they were queued; tick runs them
	// once it's free. Mirrored to the Kuso CR for the next leader.
	repoQueued map[string]time.Time
	// repoRetryAt holds back a queued repo after its launch failed. Per
	// repo, so one that never launches can't hold back the others.
	repoRetryAt map[string]time.Time
	// queueLoaded: the persisted queue (annotationQueued) was merged in;
	// savedQueue is what was last written there.
	queueLoaded bool
	savedQueue  string
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

func (w *Worker) log() *slog.Logger {
	if w.Logger != nil {
		return w.Logger
	}
	return slog.Default()
}

func (w *Worker) beat() {
	if w.Beat != nil {
		w.Beat()
		return
	}
	serverstate.LoopHeartbeat(serverstate.LoopDeps)
}

func (w *Worker) settings() Settings {
	if w.Settings == nil {
		return Settings{Hour: defaultHourUTC}
	}
	return w.Settings()
}

// Run ticks every minute until ctx ends, beating on every tick.
func (w *Worker) Run(ctx context.Context) {
	t := time.NewTicker(TickInterval)
	defer t.Stop()
	for {
		w.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// tick serves a pending manual run request, then starts the day's full
// run for every installation that hasn't had one since today's hour and
// has nothing running.
func (w *Worker) tick(ctx context.Context) {
	defer w.beat()
	s := w.settings()
	w.consumeRunRequest(ctx, s.Enabled)
	if !s.Enabled {
		return
	}
	now := w.now()

	w.mu.Lock()
	defer w.mu.Unlock()
	w.loadQueueLocked(ctx)
	defer w.saveQueueLocked(ctx)
	jobs, err := w.jobStates(ctx)
	if err != nil {
		w.log().Warn("deps: list jobs", "err", err)
		return
	}
	for inst, st := range jobs {
		if st.active {
			continue
		}
		for _, chunk := range st.next {
			if w.continueChain(ctx, inst, chunk) {
				st.active = true
				jobs[inst] = st
				break
			}
		}
	}
	// Oldest first: green checks keep re-queueing repos, and map order
	// would let them starve an earlier request.
	for _, key := range w.queuedOldestFirst() {
		w.triggerRepoLocked(ctx, key, jobs)
	}
	due := time.Date(now.Year(), now.Month(), now.Day(), s.Hour, 0, 0, 0, time.UTC)
	if now.Before(due) {
		return
	}
	runs, err := w.plan(ctx, "")
	if err != nil {
		w.log().Warn("deps: plan", "err", err)
		return
	}
	for _, r := range runs {
		st := jobs[r.InstallationID]
		if st.active || !st.lastScheduled.Before(due) || now.Before(w.retryAt[r.InstallationID]) {
			continue
		}
		if err := w.launch(ctx, r, runScheduled, ""); err != nil {
			w.log().Warn("deps: daily run", "installation", r.InstallationID, "err", err)
			if w.retryAt == nil {
				w.retryAt = map[int64]time.Time{}
			}
			w.retryAt[r.InstallationID] = now.Add(launchRetry)
		}
	}
}

// RunNow launches a full run for every installation that has no run in
// progress, queues the repos of those that do, and returns how many Jobs
// it started. project narrows it to
// that project's repos; service (short or CR name) narrows it further to
// the repo that service builds from, still under the repo's full policy.
func (w *Worker) RunNow(ctx context.Context, project, service string) (int, error) {
	if !w.settings().Enabled {
		return 0, ErrDisabled
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.loadQueueLocked(ctx)
	defer w.saveQueueLocked(ctx)
	jobs, err := w.jobStates(ctx)
	if err != nil {
		return 0, err
	}
	runs, err := w.planScoped(ctx, project, service)
	if err != nil {
		return 0, err
	}
	kind := runManual
	if project != "" {
		kind = runScoped
	}
	launched := 0
	var errs []error
	for _, r := range runs {
		if jobs[r.InstallationID].active {
			// The tick drains these one repo per Job once the installation is free.
			for _, p := range r.Repos {
				w.queueRepo(repoName(p))
			}
			continue
		}
		if err := w.launch(ctx, r, kind, ""); err != nil {
			errs = append(errs, err)
			continue
		}
		launched++
	}
	return launched, errors.Join(errs...)
}

// TriggerRepo runs Renovate on one repo, at most once per 5 minutes per
// repo and never alongside another run of its installation. It blocks on
// the token mint and Job creation; call it off the request path.
func (w *Worker) TriggerRepo(ctx context.Context, owner, repo string) {
	if !w.settings().Enabled {
		return
	}
	key := strings.ToLower(owner + "/" + repo)
	w.mu.Lock()
	defer w.mu.Unlock()
	if last, ok := w.repoTriggered[key]; ok && w.now().Sub(last) < repoDebounce {
		return
	}
	w.loadQueueLocked(ctx)
	defer w.saveQueueLocked(ctx)
	jobs, err := w.jobStates(ctx)
	if err != nil {
		w.log().Warn("deps: list jobs", "err", err)
		return
	}
	w.triggerRepoLocked(ctx, key, jobs)
}

// triggerRepoLocked launches the run for key (lowercase owner/repo), or
// queues it while its installation has a Job going. Holds w.mu.
func (w *Worker) triggerRepoLocked(ctx context.Context, key string, jobs map[int64]installationJobs) {
	now := w.now()
	runs, err := w.plan(ctx, "")
	if err != nil {
		w.log().Warn("deps: plan", "repo", key, "err", err)
		return
	}
	var target *Run
	for _, r := range runs {
		for _, p := range r.Repos {
			if strings.ToLower(p.Owner+"/"+p.Repo) == key {
				target = &Run{InstallationID: r.InstallationID, Repos: []RepoPolicy{p}}
			}
		}
	}
	if target == nil {
		w.dequeueRepo(key)
		return
	}
	if st := jobs[target.InstallationID]; st.active {
		w.queueRepo(key)
		return
	}
	if now.Before(w.repoRetryAt[key]) {
		w.queueRepo(key)
		return
	}
	if err := w.launch(ctx, *target, runRepo, ""); err != nil {
		w.log().Warn("deps: repo run", "repo", key, "err", err)
		if errors.Is(err, ErrMissingPermissions) || errors.Is(err, ErrInaccessibleRepos) {
			w.dequeueRepo(key) // no retry helps until someone fixes it
			return
		}
		w.queueRepo(key)
		if w.repoRetryAt == nil {
			w.repoRetryAt = map[string]time.Time{}
		}
		w.repoRetryAt[key] = now.Add(launchRetry)
		return
	}
	w.dequeueRepo(key)
	st := jobs[target.InstallationID]
	st.active = true
	jobs[target.InstallationID] = st
	if w.repoTriggered == nil {
		w.repoTriggered = map[string]time.Time{}
	}
	w.repoTriggered[key] = now
}

// planScoped is plan(project) narrowed to the repo service builds from.
// The service's repo keeps the policy of every service on it: only which
// repos run changes, not how.
func (w *Worker) planScoped(ctx context.Context, project, service string) ([]Run, error) {
	if service == "" {
		return w.plan(ctx, project)
	}
	projects, services, err := listCRs(ctx, w.Kube)
	if err != nil {
		return nil, err
	}
	projects, services = onlyProject(projects, services, project)
	fqn := kube.ServiceFQN(project, service)
	var target []kube.KusoService
	for _, s := range services {
		if s.Name == fqn {
			target = append(target, s)
		}
	}
	if len(target) == 0 {
		return nil, fmt.Errorf("%w: %s/%s", ErrNoSuchService, project, service)
	}
	resolve := w.Installation.bind(ctx, w.log())
	keep := map[string]bool{}
	for _, r := range Plan(projects, target, resolve) {
		for _, p := range r.Repos {
			keep[p.Owner+"/"+p.Repo] = true
		}
	}
	var out []Run
	for _, r := range Plan(projects, services, resolve) {
		var repos []RepoPolicy
		for _, p := range r.Repos {
			if keep[p.Owner+"/"+p.Repo] {
				repos = append(repos, p)
			}
		}
		if len(repos) > 0 {
			out = append(out, Run{InstallationID: r.InstallationID, Repos: repos})
		}
	}
	return out, nil
}

func (w *Worker) plan(ctx context.Context, project string) ([]Run, error) {
	projects, services, err := listCRs(ctx, w.Kube)
	if err != nil {
		return nil, err
	}
	if project != "" {
		projects, services = onlyProject(projects, services, project)
	}
	return Plan(projects, services, w.Installation.bind(ctx, w.log())), nil
}

// InstallationResolver finds the GitHub App installation that can read
// owner/repo; 0 = none.
type InstallationResolver func(ctx context.Context, owner, repo string) (int64, error)

// bind memoises r for one plan and logs lookup errors as "none".
func (r InstallationResolver) bind(ctx context.Context, log *slog.Logger) func(owner, repo string) int64 {
	if r == nil {
		return nil
	}
	seen := map[string]int64{}
	return func(owner, repo string) int64 {
		key := strings.ToLower(owner + "/" + repo)
		if id, ok := seen[key]; ok {
			return id
		}
		id, err := r(ctx, owner, repo)
		if err != nil {
			log.Warn("deps: resolve installation", "repo", key, "err", err)
			id = 0
		}
		seen[key] = id
		return id
	}
}

// PlanByProject is the plan of each named project on its own, keyed by
// project. It lists only those projects' services: it runs on a request.
func PlanByProject(ctx context.Context, kc *kube.Client, names []string, resolve InstallationResolver, log *slog.Logger) (map[string][]Run, error) {
	projects, err := kc.ListKusoProjects(ctx, "")
	if err != nil {
		return nil, err
	}
	bound := resolve.bind(ctx, log)
	out := make(map[string][]Run, len(names))
	for _, name := range names {
		ps, _ := onlyProject(projects, nil, name)
		if len(ps) == 0 {
			continue
		}
		ss, err := kc.ListProjectServices(ctx, "", name)
		if err != nil {
			return nil, err
		}
		out[name] = Plan(ps, ss, bound)
	}
	return out, nil
}

// listCRs reads every project and service for the leader's worker.
func listCRs(ctx context.Context, kc *kube.Client) ([]kube.KusoProject, []kube.KusoService, error) {
	projects, err := kc.ListKusoProjects(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	services, err := kc.ListKusoServices(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	return projects, services, nil
}

func onlyProject(projects []kube.KusoProject, services []kube.KusoService, project string) ([]kube.KusoProject, []kube.KusoService) {
	var ps []kube.KusoProject
	for _, p := range projects {
		if p.Name == project {
			ps = append(ps, p)
		}
	}
	var ss []kube.KusoService
	for _, s := range services {
		if s.Spec.Project == project {
			ss = append(ss, s)
		}
	}
	return ps, ss
}

type installationJobs struct {
	active        bool
	lastScheduled time.Time
	// next holds the finished chunks whose run has repos left and no
	// continuation yet, oldest first.
	next []*batchv1.Job
}

func (w *Worker) jobStates(ctx context.Context) (map[int64]installationJobs, error) {
	list, err := w.Kube.Clientset.BatchV1().Jobs(w.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/name=" + appName,
	})
	if err != nil {
		return nil, fmt.Errorf("list deps jobs: %w", err)
	}
	out := map[int64]installationJobs{}
	tails := map[int64]*batchv1.Job{}
	continued := map[string]bool{}
	var unfinished []*batchv1.Job
	for i := range list.Items {
		j := &list.Items[i]
		inst, err := strconv.ParseInt(j.Labels[labelInstallation], 10, 64)
		if err != nil {
			continue
		}
		st := out[inst]
		if !jobFinished(j) {
			st.active = true
		}
		kind := j.Labels[labelRunKind]
		if kind == runScheduled {
			if started := jobStartedAt(j); started.After(st.lastScheduled) {
				st.lastScheduled = started
			}
		}
		if jobFinished(j) && j.Annotations[annotationPending] != "" {
			unfinished = append(unfinished, j)
		}
		// Only the newest full run's chain continues: a newer full run
		// replans every repo itself.
		if kind == runScheduled || kind == runManual {
			if t := tails[inst]; t == nil || jobStartedAt(j).After(jobStartedAt(t)) {
				tails[inst] = j
			}
		}
		if c := j.Annotations[annotationContinues]; c != "" {
			continued[c] = true
		}
		out[inst] = st
	}
	slices.SortFunc(unfinished, func(a, b *batchv1.Job) int { return jobStartedAt(a).Compare(jobStartedAt(b)) })
	for _, j := range unfinished {
		inst, _ := strconv.ParseInt(j.Labels[labelInstallation], 10, 64)
		tail := tails[inst]
		if continued[j.Name] || tail != nil && tail != j && jobStartedAt(j).Before(jobStartedAt(tail)) {
			continue
		}
		st := out[inst]
		st.next = append(st.next, j)
		out[inst] = st
	}
	return out, nil
}

// continueChain launches the next chunk of prev's run from a fresh plan,
// so a repo dropped from kuso since is skipped. Reports whether a Job
// started.
func (w *Worker) continueChain(ctx context.Context, inst int64, prev *batchv1.Job) bool {
	pending := map[string]bool{}
	for _, name := range strings.Split(prev.Annotations[annotationPending], ",") {
		pending[name] = true
	}
	runs, err := w.plan(ctx, "")
	if err != nil {
		w.log().Warn("deps: plan", "err", err)
		return false
	}
	var repos []RepoPolicy
	for _, r := range runs {
		if r.InstallationID != inst {
			continue
		}
		for _, p := range r.Repos {
			if pending[repoName(p)] {
				repos = append(repos, p)
			}
		}
	}
	if len(repos) == 0 {
		return false
	}
	if err := w.launch(ctx, Run{InstallationID: inst, Repos: repos}, prev.Labels[labelRunKind], prev.Name); err != nil {
		w.log().Warn("deps: continue run", "installation", inst, "after", prev.Name, "err", err)
		return false
	}
	return true
}

func repoName(p RepoPolicy) string {
	return strings.ToLower(p.Owner + "/" + p.Repo)
}

func jobFinished(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func jobStartedAt(j *batchv1.Job) time.Time {
	if t, err := time.Parse(time.RFC3339, j.Annotations[annotationStartedAt]); err == nil {
		return t
	}
	return j.CreationTimestamp.Time
}

// launch mints the token, stores it in a Secret, creates the Job, then
// hands the Secret to the Job so garbage collection removes both. The Job
// runs the first ChunkRepos repos and records the rest for continueChain;
// continues names the chunk it follows ("" starts a run).
func (w *Worker) launch(ctx context.Context, r Run, kind, continues string) error {
	limit := w.ChunkRepos
	if limit <= 0 {
		limit = defaultChunkRepos
	}
	var later []RepoPolicy
	if len(r.Repos) > limit {
		r.Repos, later = r.Repos[:limit], r.Repos[limit:]
	}
	var rest []string
	for _, p := range later {
		rest = append(rest, repoName(p))
	}
	if w.MissingPermissions != nil {
		missing, err := w.MissingPermissions(ctx, r.InstallationID)
		if err != nil {
			return fmt.Errorf("check installation permissions: %w", err)
		}
		if len(missing) > 0 {
			return PermissionError(r.InstallationID, missing)
		}
	}
	repos := make([]string, len(r.Repos))
	for i, p := range r.Repos {
		repos[i] = p.Repo
	}
	token, inaccessible, err := w.Mint(ctx, r.InstallationID, repos)
	if err != nil {
		return fmt.Errorf("mint token: %w", err)
	}
	if len(inaccessible) > 0 {
		w.log().Warn("deps: repos left out, the GitHub App can't access them; point the services at a repo that exists or add it to the App's repository list",
			"installation", r.InstallationID, "repos", inaccessible)
		r.Repos = slices.DeleteFunc(slices.Clone(r.Repos), func(p RepoPolicy) bool { return slices.Contains(inaccessible, p.Repo) })
		repos = slices.DeleteFunc(repos, func(name string) bool { return slices.Contains(inaccessible, name) })
	}
	if len(r.Repos) == 0 {
		if len(later) > 0 {
			return w.launch(ctx, Run{InstallationID: r.InstallationID, Repos: later}, kind, continues)
		}
		return fmt.Errorf("%w: %s", ErrInaccessibleRepos, strings.Join(inaccessible, ", "))
	}
	author := w.Author
	if author == "" {
		author = DefaultAuthor
	}
	cfg, err := RenovateConfig(r, author)
	if err != nil {
		return fmt.Errorf("render config: %w", err)
	}
	var username, gitAuthor string
	if w.Identity != nil {
		if username, gitAuthor, err = w.Identity(ctx); err != nil {
			w.log().Warn("deps: app bot identity unavailable, committing as the fallback author", "author", author, "err", err)
			username, gitAuthor = "", ""
		}
	}

	now := w.now()
	name := jobName(r.InstallationID, now)
	secrets := w.Kube.Clientset.CoreV1().Secrets(w.Namespace)
	jobsAPI := w.Kube.Clientset.BatchV1().Jobs(w.Namespace)
	secret, err := secrets.Create(ctx, buildTokenSecret(name, w.Namespace, r.InstallationID, kind, token), metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create token secret: %w", err)
	}
	spec := buildJob(jobSpec{
		Name: name, Namespace: w.Namespace, Image: w.Image,
		InstallationID: r.InstallationID, Kind: kind, Config: cfg,
		Username: username, GitAuthor: gitAuthor,
	})
	spec.Annotations = map[string]string{annotationStartedAt: now.Format(time.RFC3339)}
	if len(rest) > 0 {
		spec.Annotations[annotationPending] = strings.Join(rest, ",")
	}
	if continues != "" {
		spec.Annotations[annotationContinues] = continues
	}
	job, err := jobsAPI.Create(ctx, spec, metav1.CreateOptions{})
	if err != nil {
		w.deleteSecret(name)
		return fmt.Errorf("create job: %w", err)
	}
	ctrl := false
	secret.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: job.UID, Controller: &ctrl,
	}}
	if _, err := secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		// An unowned token Secret would outlive the Job forever.
		bg := metav1.DeletePropagationBackground
		_ = jobsAPI.Delete(context.WithoutCancel(ctx), name, metav1.DeleteOptions{PropagationPolicy: &bg})
		w.deleteSecret(name)
		return fmt.Errorf("own token secret: %w", err)
	}
	w.log().Info("deps: renovate run started", "job", name, "installation", r.InstallationID, "kind", kind, "repos", len(repos), "pending", len(rest))
	return nil
}

func (w *Worker) deleteSecret(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := w.Kube.Clientset.CoreV1().Secrets(w.Namespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil {
		w.log().Warn("deps: delete token secret", "secret", name, "err", err)
	}
}
