// GitHub commit statuses for builds.
//
// Rather than calling out from every transition site (markSucceeded,
// markFailed, cancelBuild, stampHeldSuperseded, stampHoldExpired,
// markReleaseFailed, buildcontroller.giveUp, …) the poller reconciles:
// each tick it derives the status a build SHOULD have from its phase
// annotations and posts only when that differs from what was last
// posted (annCommitStatus). New terminal paths are covered for free, a
// post that fails is retried, and a server restart mid-transition
// resumes where it left off.
//
// The builds package doesn't import github: CommitStatusReporter is
// implemented by an adapter in cmd/kuso-server (same pattern as
// EventEmitter).
package builds

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/db"
	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
	"kuso/server/internal/verdict"
)

const (
	// annCommitStatus is the key (see desiredCommitStatus) of the last
	// status successfully posted to GitHub for this build.
	annCommitStatus = "kuso.sislelabs.com/commit-status"
	// annCommitStatusContext pins the status context chosen on the first
	// post, so later transitions update the same GitHub status row even
	// if the service's envs change mid-build.
	annCommitStatusContext = "kuso.sislelabs.com/commit-status-context"
	// annBumpMajor marks a build check of a major bump PR.
	annBumpMajor = "kuso.sislelabs.com/bump-major"
	// annDeployCheckPending marks a bump build whose pending deploy check
	// was posted ("posted"), found already decided or missed by the
	// watcher ("decided"), failed because the preview never became ready
	// ("timed-out"), or has no forge to post to ("no-target").
	annDeployCheckPending = "kuso.sislelabs.com/deploy-check-pending"
	// annDeployCheckPendingAt is when the pending deploy check was posted.
	annDeployCheckPendingAt = "kuso.sislelabs.com/deploy-check-pending-at"
	// deployCheckReadyTimeout is how long a bump preview may take to serve
	// before its pending deploy check turns red. A preview that crash-loops
	// never starts a verdict, so nothing else would end the wait.
	deployCheckReadyTimeout = 30 * time.Minute

	// CommitStatusContextPrefix prefixes every context kuso posts. The CI
	// gate ignores statuses under it so kuso never waits on itself.
	CommitStatusContextPrefix = "kuso/"

	// BuildCheckContextSuffix ends the context of a bump PR's dry-run build
	// for a service that gets no preview (BuildCheckContext).
	BuildCheckContextSuffix = " build check"
	// BuildCheckPendingDescription is a bump build check's pending status.
	BuildCheckPendingDescription = "Building the bump"
	buildCheckSuccessDescription = "Builds with the bump"

	commitStatusDescMax = 140
	// A build with no posted status that finished longer ago than this is
	// history, not a transition — don't backfill it on first rollout.
	commitStatusBackfillWindow = time.Hour
	commitStatusRetryMin       = 30 * time.Second
	commitStatusRetryMax       = 10 * time.Minute
)

// CommitStatus is one commit status to post. TargetPath is the
// dashboard path; the adapter makes it absolute. A GitHub status names the
// App installation and owner/repo; a GitLab one (Provider gitlab) the
// repo URL and the service's stored token.
type CommitStatus struct {
	Provider       kube.RepoProvider
	InstallationID int64
	Owner          string
	Repo           string
	RepoURL        string
	Token          string
	SHA            string
	Context        string
	State          string // pending | success | failure | error
	Description    string
	TargetPath     string
}

// CommitStatusReporter posts commit statuses. Errors are logged and
// retried with backoff; they never affect the build.
type CommitStatusReporter interface {
	PostCommitStatus(ctx context.Context, s CommitStatus) error
}

// BuildCheckResult is a bump build check's final status, as posted.
type BuildCheckResult struct {
	Project string
	Service string // short name
	Branch  string
	Build   string
	Status  CommitStatus
	// Major is a major bump, which a build-checked repo never automerges.
	Major bool
}

// isBuildCheck reports whether b is a bump build check: a dry run pinned
// to its service's build check context.
func isBuildCheck(b *kube.KusoBuild) bool {
	return b.Spec.DryRun && strings.HasSuffix(b.Annotations[annCommitStatusContext], BuildCheckContextSuffix)
}

// DeployVerdictReader reads deploy check verdicts (*db.DB).
type DeployVerdictReader interface {
	DeployVerdictsByBuild(ctx context.Context, project, service string, builds []string) (map[string][]db.DeployVerdict, error)
}

type statusRetryState struct {
	next    time.Time
	backoff time.Duration
}

// githubCommitTarget reports whether b can carry a commit status: a real
// SHA on a github.com repo the App is installed on.
func githubCommitTarget(b *kube.KusoBuild) (installationID int64, owner, repo, sha string, ok bool) {
	if b == nil || b.Spec.Repo == nil || b.Spec.GithubInstallationID <= 0 || !shaRE.MatchString(b.Spec.Ref) {
		return 0, "", "", "", false
	}
	owner, repo = splitGithubURL(b.Spec.Repo.URL)
	if owner == "" || repo == "" {
		return 0, "", "", "", false
	}
	return b.Spec.GithubInstallationID, owner, repo, b.Spec.Ref, true
}

// gitlabCommitTarget reports whether b can carry a GitLab commit status: a
// real SHA on a GitLab repo the service stores an API token for.
func gitlabCommitTarget(b *kube.KusoBuild) (repoURL, tokenSecret, sha string, ok bool) {
	if b == nil || b.Spec.Repo == nil || b.Spec.Repo.TokenSecret == "" || !shaRE.MatchString(b.Spec.Ref) ||
		kube.RepoProviderForRef(b.Spec.Repo) != kube.ProviderGitLab {
		return "", "", "", false
	}
	return b.Spec.Repo.URL, b.Spec.Repo.TokenSecret, b.Spec.Ref, true
}

// desiredCommitStatus maps a build's phase annotations to the GitHub
// status it should show. key identifies the state for change detection
// (description-only changes don't re-post).
func desiredCommitStatus(b *kube.KusoBuild) (key, state, desc string) {
	a := b.Annotations
	msg := a[annMessage]
	switch buildPhase(b) {
	case "succeeded":
		if isBuildCheck(b) {
			return "success", "success", buildCheckSuccessDescription
		}
		if b.Spec.DryRun {
			return "success", "success", "Build succeeded (dry run, not deployed)"
		}
		if a[annNotDeployed] == "true" {
			return "success", "success", "Built, not deployed (a newer build is live)"
		}
		return "success", "success", "Deployed"
	case "failed":
		return "failure", "failure", statusDesc("Build failed", failureSummary(a, msg))
	case "release-failed":
		if a[AnnCheckFailed] == "true" {
			return "failure", "failure", statusDesc("", msg)
		}
		return "failure", "failure", statusDesc("Release hook failed", failureSummary(a, lastLine(msg)))
	case "cancelled":
		switch a[annCIGate] {
		case ciGateFailed, ciGateTimedOut:
			return "failure", "failure", statusDesc("", msg)
		}
		if a[annSupersededBy] != "" {
			return "error", "error", "Superseded by a newer build"
		}
		return "error", "error", statusDesc("Cancelled", msg)
	case "queued":
		if ciGateHolds(b) {
			return "pending:ci", "pending", "Waiting for CI checks to pass"
		}
		return "pending:queued", "pending", "Queued"
	}
	if a[annPromoteHold] == VulnScanHoldMessage {
		return "pending:scanning", "pending", "Built; scanning image for vulnerabilities"
	}
	if a[annPromoteHold] != "" {
		return "pending:held", "pending", "Built; waiting for sibling builds before deploying"
	}
	if isBuildCheck(b) {
		return "pending:building", "pending", BuildCheckPendingDescription
	}
	return "pending:building", "pending", "Building"
}

func failureSummary(a map[string]string, fallback string) string {
	if raw := a[annClassification]; raw != "" {
		var c failures.Classification
		if json.Unmarshal([]byte(raw), &c) == nil && strings.TrimSpace(c.Summary) != "" {
			return c.Summary
		}
	}
	return fallback
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

// statusDesc joins prefix + detail onto one line and caps it at GitHub's
// 140-character description limit.
func statusDesc(prefix, detail string) string {
	detail = strings.Join(strings.Fields(detail), " ")
	s := prefix
	switch {
	case prefix == "":
		s = detail
	case detail != "":
		s = prefix + ": " + detail
	}
	if utf8.RuneCountInString(s) <= commitStatusDescMax {
		return s
	}
	r := []rune(s)
	return string(r[:commitStatusDescMax-1]) + "…"
}

// BuildCheckContext is the commit status context of service short's bump
// build check.
func BuildCheckContext(short string) string {
	return CommitStatusContextPrefix + short + BuildCheckContextSuffix
}

// commitStatusContext returns the context for b plus the env it names
// ("" = production or ambiguous).
func (p *Poller) commitStatusContext(ctx context.Context, ns string, b *kube.KusoBuild) (string, string) {
	short := strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-")
	if pinned := b.Annotations[annCommitStatusContext]; pinned != "" {
		env := ""
		if i := strings.LastIndex(pinned, " ("); i > 0 && strings.HasSuffix(pinned, ")") {
			env = pinned[i+2 : len(pinned)-1]
		}
		return pinned, env
	}
	var kc *kube.Client
	var homeNS string
	if p.Svc != nil {
		kc, homeNS = p.Svc.Kube, p.Svc.Namespace
	}
	env := singleTargetEnv(lookupBuildTargets(ctx, kc, ns, homeNS, b))
	if env == "" || env == "production" {
		return CommitStatusContextPrefix + short, ""
	}
	return fmt.Sprintf("%s%s (%s)", CommitStatusContextPrefix, short, env), env
}

// syncCommitStatuses posts a status for every build in builds whose
// desired status differs from the last one posted. Posting runs off the
// tick goroutine (one in flight per build) so a slow GitHub can't stall
// the poller heartbeat.
func (p *Poller) syncCommitStatuses(ctx context.Context, ns string, builds []kube.KusoBuild) {
	if p.CommitStatuses == nil {
		return
	}
	now := time.Now()
	p.statusMu.Lock()
	if p.statusPosted == nil {
		p.statusPosted = map[string]string{}
		p.statusRetry = map[string]statusRetryState{}
	}
	p.statusMu.Unlock()
	for i := range builds {
		b := &builds[i]
		target := CommitStatus{Provider: kube.ProviderGitHub}
		var ok bool
		var tokenSecret string
		target.InstallationID, target.Owner, target.Repo, target.SHA, ok = githubCommitTarget(b)
		if !ok {
			target.Provider = kube.ProviderGitLab
			target.RepoURL, tokenSecret, target.SHA, ok = gitlabCommitTarget(b)
		}
		if !ok {
			continue
		}
		key, state, desc := desiredCommitStatus(b)
		id := ns + "/" + b.Name
		posted := b.Annotations[annCommitStatus]
		p.statusMu.Lock()
		if mem, ok := p.statusPosted[id]; ok {
			if mem == posted {
				// The informer caught up with our stamp; the annotation is
				// authoritative again.
				delete(p.statusPosted, id)
			} else {
				posted = mem
			}
		}
		retry, backingOff := p.statusRetry[id]
		p.statusMu.Unlock()
		if posted == key {
			continue
		}
		if backingOff && now.Before(retry.next) {
			continue
		}
		if posted == "" && b.Labels[LabelBuildState] == BuildStateDone && finishedBefore(b, now.Add(-commitStatusBackfillWindow)) {
			continue
		}
		build := copyBuild(b)
		p.goDetached(ctx, "status/"+id, func(ctx context.Context) {
			sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			statusCtx, env := p.commitStatusContext(sctx, ns, build)
			short := strings.TrimPrefix(build.Spec.Service, build.Spec.Project+"-")
			path := buildEventURL(build.Spec.Project, short) + "?tab=deployments"
			if env != "" {
				path = withEnvParam(path, []buildTarget{{Env: env}})
			}
			st := target
			st.Context, st.State, st.Description, st.TargetPath = statusCtx, state, desc, path
			var err error
			if tokenSecret != "" {
				st.Token, err = p.Svc.readRepoToken(sctx, ns, tokenSecret)
			}
			if err == nil {
				err = p.CommitStatuses.PostCommitStatus(sctx, st)
			}
			p.statusMu.Lock()
			if err != nil {
				r := p.statusRetry[id]
				r.backoff = min(max(r.backoff*2, commitStatusRetryMin), commitStatusRetryMax)
				r.next = time.Now().Add(r.backoff)
				p.statusRetry[id] = r
				p.statusMu.Unlock()
				p.logger().Warn("commit status post failed; will retry",
					"build", build.Name, "context", statusCtx, "state", state, "retryIn", r.backoff, "err", err)
				return
			}
			delete(p.statusRetry, id)
			p.statusPosted[id] = key
			p.statusMu.Unlock()
			if p.OnBuildCheck != nil && isBuildCheck(build) && (state == "success" || state == "failure") {
				p.OnBuildCheck(BuildCheckResult{
					Project: build.Spec.Project, Service: short, Branch: build.Spec.Branch, Build: build.Name, Status: st,
					Major: build.Annotations[annBumpMajor] == "true",
				})
			}
			patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q,%q:%q}}}`,
				annCommitStatus, key, annCommitStatusContext, statusCtx)
			if _, perr := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
				Patch(sctx, build.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); perr != nil {
				// The in-memory statusPosted entry still dedupes until restart.
				p.logger().Warn("stamp commit-status annotation", "build", build.Name, "err", perr)
			}
		})
	}
	p.syncDeployCheckPending(ctx, ns, builds)
}

// syncDeployCheckPending posts a pending deploy check for a deployed bump
// build whose verdict isn't in yet. The build's own status turns green at
// promotion, before the preview has served long enough to be judged;
// without this, automerge could read every status as green in that gap.
// The verdict reporter overwrites it when the check decides.
func (p *Poller) syncDeployCheckPending(ctx context.Context, ns string, builds []kube.KusoBuild) {
	if p.DeployVerdicts == nil {
		return
	}
	now := time.Now()
	for i := range builds {
		b := &builds[i]
		a := b.Annotations
		if buildPhase(b) != "succeeded" || b.Spec.DryRun || a[annNotDeployed] == "true" ||
			!kube.IsBumpBranch(b.Spec.Branch) {
			continue
		}
		switch a[annDeployCheckPending] {
		case "":
			if finishedBefore(b, now.Add(-commitStatusBackfillWindow)) {
				continue
			}
		case "posted":
			if at, err := time.Parse(time.RFC3339, a[annDeployCheckPendingAt]); err == nil && now.Sub(at) > deployCheckReadyTimeout {
				p.timeOutDeployCheck(ctx, ns, copyBuild(b))
			}
			continue
		default:
			continue
		}
		build := copyBuild(b)
		p.goDetached(ctx, "deploy-check/"+ns+"/"+b.Name, func(ctx context.Context) {
			sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			short := strings.TrimPrefix(build.Spec.Service, build.Spec.Project+"-")
			verdicts, err := p.DeployVerdicts.DeployVerdictsByBuild(sctx, build.Spec.Project, short, []string{build.Name})
			if err != nil {
				p.logger().Warn("deploy check pending: read verdicts", "build", build.Name, "err", err)
				return
			}
			mark, state, desc := "posted", "pending", "Waiting for the deploy check"
			post, judged := true, false
			for _, v := range verdicts[build.Name] {
				switch v.State {
				case verdict.StateHealthy, verdict.StateInconclusive, verdict.StateRegressed:
					judged = true
				case verdict.StateBaseline:
					// Never judged. The watcher reports it as failure; post
					// the same so a pending here can't land over it.
					mark, state, desc = "decided", "failure", verdict.MissedRolloutSummary
				}
			}
			if judged {
				mark, post = "decided", false
			}
			if post {
				facts, err := p.Svc.BuildFacts(sctx, ns, build.Name)
				if err != nil || !facts.HasTarget {
					return
				}
				st := facts.Target
				st.State, st.Description = state, desc
				st.TargetPath = buildEventURL(build.Spec.Project, short) + "?tab=deployments"
				if err := p.CommitStatuses.PostCommitStatus(sctx, st); err != nil {
					p.logger().Warn("deploy check pending: post", "build", build.Name, "err", err)
					return
				}
			}
			annos := map[string]string{annDeployCheckPending: mark}
			if mark == "posted" {
				annos[annDeployCheckPendingAt] = time.Now().UTC().Format(time.RFC3339)
			}
			p.stampDeployCheck(sctx, ns, build.Name, annos)
		})
	}
}

// timeOutDeployCheck turns a bump's pending deploy check red once when no
// verdict started within deployCheckReadyTimeout. A verdict that lands
// later still overwrites it through the reporter.
func (p *Poller) timeOutDeployCheck(ctx context.Context, ns string, build *kube.KusoBuild) {
	p.goDetached(ctx, "deploy-check-timeout/"+ns+"/"+build.Name, func(ctx context.Context) {
		sctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		short := strings.TrimPrefix(build.Spec.Service, build.Spec.Project+"-")
		verdicts, err := p.DeployVerdicts.DeployVerdictsByBuild(sctx, build.Spec.Project, short, []string{build.Name})
		if err != nil {
			p.logger().Warn("deploy check timeout: read verdicts", "build", build.Name, "err", err)
			return
		}
		desc, mark := "Preview never became ready", "timed-out"
		for _, v := range verdicts[build.Name] {
			switch v.State {
			case verdict.StateWatching:
				return
			case verdict.StateHealthy, verdict.StateInconclusive, verdict.StateRegressed:
				p.stampDeployCheck(sctx, ns, build.Name, map[string]string{annDeployCheckPending: "decided"})
				return
			case verdict.StateBaseline:
				desc, mark = verdict.MissedRolloutSummary, "decided"
			}
		}
		facts, err := p.Svc.BuildFacts(sctx, ns, build.Name)
		if err != nil {
			return
		}
		if !facts.HasTarget {
			// Nothing to post to; stop polling it.
			p.stampDeployCheck(sctx, ns, build.Name, map[string]string{annDeployCheckPending: "no-target"})
			return
		}
		st := facts.Target
		st.State, st.Description = "failure", desc
		st.TargetPath = buildEventURL(build.Spec.Project, short) + "?tab=deployments"
		if err := p.CommitStatuses.PostCommitStatus(sctx, st); err != nil {
			p.logger().Warn("deploy check timeout: post", "build", build.Name, "err", err)
			return
		}
		p.stampDeployCheck(sctx, ns, build.Name, map[string]string{annDeployCheckPending: mark})
	})
}

func (p *Poller) stampDeployCheck(ctx context.Context, ns, build string, annos map[string]string) {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": annos}})
	if err != nil {
		return
	}
	if _, err := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
		Patch(ctx, build, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		p.logger().Warn("stamp deploy-check-pending annotation", "build", build, "err", err)
	}
}

// copyBuild detaches b from the caller's list (the next tick's List
// reuses the backing array) for a detached goroutine that may mutate
// its annotation map.
func copyBuild(b *kube.KusoBuild) *kube.KusoBuild {
	c := *b
	c.Annotations = maps.Clone(b.Annotations)
	c.Labels = maps.Clone(b.Labels)
	return &c
}

// finishedBefore reports whether b completed before cutoff. Builds with no
// parseable completion time fall back to their creation time.
func finishedBefore(b *kube.KusoBuild, cutoff time.Time) bool {
	if t, err := time.Parse(time.RFC3339, b.Annotations[annCompletedAt]); err == nil {
		return t.Before(cutoff)
	}
	return !b.CreationTimestamp.IsZero() && b.CreationTimestamp.Time.Before(cutoff)
}

// detachedRunner runs per-build side work (status posts, CI gate checks)
// off the tick goroutine: at most one job per key, bounded concurrency.
type detachedRunner struct {
	once sync.Once
	sem  chan struct{}
	mu   sync.Mutex
	busy map[string]struct{}
	wg   sync.WaitGroup
}

const detachedConcurrency = 4

func (p *Poller) goDetached(ctx context.Context, key string, fn func(context.Context)) {
	d := &p.detached
	d.once.Do(func() {
		d.sem = make(chan struct{}, detachedConcurrency)
		d.busy = map[string]struct{}{}
	})
	d.mu.Lock()
	if _, ok := d.busy[key]; ok {
		d.mu.Unlock()
		return
	}
	d.busy[key] = struct{}{}
	d.mu.Unlock()
	d.wg.Add(1)
	go func() {
		defer func() {
			d.mu.Lock()
			delete(d.busy, key)
			d.mu.Unlock()
			d.wg.Done()
		}()
		select {
		case d.sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		defer func() { <-d.sem }()
		fn(ctx)
	}()
}

// waitDetached blocks until every detached job has finished. Tests use it
// to observe the outcome of a sync pass.
func (p *Poller) waitDetached() { p.detached.wg.Wait() }
