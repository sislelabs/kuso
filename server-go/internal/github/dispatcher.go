package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	gogithub "github.com/google/go-github/v66/github"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/metrics"
	"kuso/server/internal/notify"
	"kuso/server/internal/projects"
	"kuso/server/internal/secrets"
	"kuso/server/internal/spec"
	"kuso/server/internal/version"
)

// Dispatcher routes verified webhook events to their handlers. Wired
// with the projects + builds services so push/PR events can reach into
// the cluster, and (optionally) the github cache so installation +
// installation_repositories events invalidate it.
type Dispatcher struct {
	Kube       *kube.Client
	Builds     *builds.Service
	Secrets    *secrets.Service // optional, for per-env secret cleanup on PR close
	Client     *Client          // optional, for cache refresh
	Cache      CacheStore       // optional, for cache writes
	Namespace  string
	NSResolver *kube.ProjectNamespaceResolver
	Logger     *slog.Logger
	// AddonConnSecrets returns the project's addon connection-secret
	// names so previews start with envFromSecrets pre-populated for
	// every existing project addon. Without this, preview pods boot
	// without DATABASE_URL etc. and crashloop. Wired in main.go from
	// the addons service. nil = no addon attach (older behaviour).
	AddonConnSecrets func(ctx context.Context, project string) ([]string, error)
	// AutoMountConnSecrets narrows it for services that mount everything
	// (see projects.Service). nil = AddonConnSecrets.
	AutoMountConnSecrets func(ctx context.Context, project string) ([]string, error)
	// PreviewDB clones every postgres addon per-PR so reviewers don't
	// share production data. When wired, the clone's conn secrets
	// replace the source's in envFromSecrets. nil = previews share
	// production addons (riskier; prefer wiring this).
	PreviewDB PreviewDB
	// WriteAccess reports whether login may push to owner/repo. nil asks
	// GitHub through Client.
	WriteAccess func(ctx context.Context, installationID int64, owner, repo, login string) (bool, error)
	// Notifier receives a failure event when a preview is refused (for
	// example its database clone failed). nil = log only.
	Notifier builds.EventEmitter
	// PreviewRemoved and PushHandled end the open problems of a preview that
	// is gone, and of a delivery that a later one made up for
	// (notify.Dispatcher). nil = they stay until they age out.
	PreviewRemoved func(ctx context.Context, project, env string, services []string) error
	PushHandled    func(ctx context.Context, p notify.PushEvent) error
	// Reconciler applies config-as-code: on a push to the default
	// branch it fetches kuso.yaml via the GitHub Contents API and
	// applies it before builds run. nil on kube-less installs — the
	// config-apply step is skipped entirely.
	Reconciler *spec.Reconciler
	// Audit records every push-driven kuso.yaml apply. nil = not audited.
	Audit *audit.Service
	// DB is the kuso server's postgres handle. Used to create
	// PreviewReview rows on PR open (v0.17.0 Phase 2). nil = reviewer
	// page integration is disabled; previews still spawn, just without
	// the public review URL.
	DB *db.DB
	// DeleteEnvironment removes an env with everything it owns
	// (projects.Service.DeleteEnvironment): the branch-delete path uses it
	// so branch envs get the same data reclaim as a TTL expiry. nil = left
	// to the TTL sweep.
	DeleteEnvironment func(ctx context.Context, project, env string) error
	// ReviewBaseURL is the prefix kuso prepends to /<token> when
	// rendering the reviewer URL in PR comments + emails. Typically
	// "https://kuso.sislelabs.com/r" (note: not /api — the page is
	// a Next.js route, the API is /api/reviews/<token>). Empty = no
	// review comment is posted.
	ReviewBaseURL string

	// serial orders async deliveries per PR / per ref (DispatchAsync).
	serial keyedSerializer
	// closedPRs tombstones closed PRs ("owner/repo#N" -> closedAt) so a
	// synchronize delivered after the close can't resurrect the preview.
	closedMu  sync.Mutex
	closedPRs map[string]time.Time
	// droppedNotifiedAt rate-limits NotifyDroppedDelivery per installation.
	// Guarded by closedMu.
	droppedNotifiedAt map[int64]time.Time
	// skipReported dedupes the notification + PR comment for a preview
	// refused for lack of a staging env, per project/repo#PR. Guarded by
	// closedMu.
	skipReported map[string]bool
	// foreignReported dedupes reportForeignRepo, repoUnknownAt spaces out
	// lookupHeldRepo's questions. Guarded by closedMu.
	foreignReported map[string]bool
	repoUnknownAt   map[string]time.Time
}

// PreviewDB is the surface dispatcher needs from previewdb.Cloner.
// Kept as an interface so the github package doesn't import
// previewdb directly (and so tests can stub it).
type PreviewDB interface {
	EnsurePRAddons(ctx context.Context, project string, prNumber int, seedFrom string) ([]string, map[string]string, error)
	EnsureBranchAddons(ctx context.Context, project, slug, seedFrom string) ([]string, map[string]string, error)
	DeletePRAddons(ctx context.Context, project string, prNumber int, closed func(context.Context) bool) error
}

// nsFor returns the execution namespace for project, defaulting to home.
func (d *Dispatcher) nsFor(ctx context.Context, project string) string {
	if d.NSResolver == nil || project == "" {
		return d.Namespace
	}
	return d.NSResolver.NamespaceFor(ctx, project)
}

// listProjectServices returns the project's KusoServices, from the informer
// cache when it is warm. Every push and PR event walks every project, so a
// live LIST here cost one apiserver round-trip per project per webhook, even
// for repos no project deploys. The cached objects are shared: read only.
func (d *Dispatcher) listProjectServices(ctx context.Context, project string) ([]unstructured.Unstructured, error) {
	ns := d.nsFor(ctx, project)
	sel := map[string]string{kube.LabelProject: project}
	if d.Kube.Cache != nil {
		if items, ok := d.Kube.Cache.ListFromCacheShared(kube.GVRServices, ns, labels.SelectorFromSet(sel)); ok {
			out := make([]unstructured.Unstructured, 0, len(items))
			for _, u := range items {
				out = append(out, *u)
			}
			return withMovedRepos(ctx, out), nil
		}
	}
	raw, err := d.Kube.Dynamic.Resource(kube.GVRServices).Namespace(ns).
		List(ctx, metav1.ListOptions{LabelSelector: kube.LabelSelector(sel)})
	if err != nil {
		return nil, err
	}
	return withMovedRepos(ctx, raw.Items), nil
}

// NewDispatcher constructs a Dispatcher. namespace falls back to "kuso".
func NewDispatcher(k *kube.Client, b *builds.Service, namespace string, logger *slog.Logger) *Dispatcher {
	if namespace == "" {
		namespace = "kuso"
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Dispatcher{Kube: k, Builds: b, Namespace: namespace, Logger: logger}
}

// WithGithubCache attaches the github API client + cache so the
// installation/installation_repositories webhook handlers can refresh
// the cached list on change.
func (d *Dispatcher) WithGithubCache(c *Client, cache CacheStore) *Dispatcher {
	d.Client = c
	d.Cache = cache
	return d
}

// Dispatch parses the GitHub webhook payload and routes it to the right
// handler. Unknown events log at debug and return nil.
func (d *Dispatcher) Dispatch(ctx context.Context, event string, body []byte) (err error) {
	// Only the handled events carry meaningful work — don't pollute the
	// histogram with the no-op default branch (its near-zero samples
	// would skew p50 toward zero and hide the real dispatch latency).
	switch event {
	case "push", "pull_request", "installation", "installation_repositories", "repository":
		start := time.Now()
		defer func() { metrics.ObserveWebhookDispatch(event, start, err) }()
	}
	switch event {
	case "push", "pull_request", "repository":
		tracked, terr := d.trackRepo(ctx, parseEventRepo(body))
		if tracked == nil {
			return terr
		}
		ctx = tracked
		defer func() {
			if terr != nil {
				err = errors.Join(terr, err)
			}
		}()
	}
	switch event {
	case "repository":
		return nil // renamed, transferred: trackRepo did it
	case "push":
		return d.onPush(ctx, body)
	case "pull_request":
		return d.onPullRequest(ctx, body)
	case "installation":
		return d.onInstallation(ctx, body)
	case "installation_repositories":
		return d.onInstallationRepos(ctx, body)
	default:
		d.Logger.Debug("ignoring webhook event", "event", event)
		return nil
	}
}

// pushEvent / prEvent are the slim subset of the GitHub payload we
// actually consume. Defining typed structs (rather than navigating via
// map[string]any) keeps misuse errors out at compile time.
type pushEvent struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`   // head SHA of the push (40-char hex); all-zeros on a branch delete
	Deleted    bool   `json:"deleted"` // true when this push deleted the ref
	Created    bool   `json:"created"`
	Forced     bool   `json:"forced"`
	Repository struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
	HeadCommit struct {
		ID      string `json:"id"`
		Message string `json:"message"`
		// Author identity is git-config text — a contributor can put
		// any string here. Do NOT use this for authorization or
		// audit; only the Pusher block below carries an authenticated
		// GitHub identity.
		Author struct {
			Username string `json:"username"`
			Name     string `json:"name"`
		} `json:"author"`
	} `json:"head_commit"`
	// Pusher is the GitHub user who pushed the ref. GitHub vouches
	// for this — it's the OAuth identity behind the push. Use this
	// for "triggered by" attribution, never head_commit.author.
	Pusher struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	} `json:"pusher"`
}

type prEvent struct {
	Action      string `json:"action"`
	Number      int    `json:"number"`
	PullRequest struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		// GitHub's own timestamps order a late delivery against the close
		// (null closed_at decodes to the zero time).
		CreatedAt time.Time `json:"created_at"`
		UpdatedAt time.Time `json:"updated_at"`
		ClosedAt  time.Time `json:"closed_at"`

		Title string `json:"title"`
		Body  string `json:"body"`
		Draft bool   `json:"draft"`
		User  struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
		Base struct {
			Ref  string `json:"ref"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"base"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		// AuthorAssociation is GitHub's relationship of the PR author to
		// the base repo: OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, NONE, …
		// Only OWNER implies write access; MEMBER and COLLABORATOR may
		// (authorMayWrite asks GitHub); the rest are untrusted outsiders
		// for the purpose of running code with prod secrets.
		AuthorAssociation string `json:"author_association"`
	} `json:"pull_request"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	// Label is the label a labeled/unlabeled action added or removed.
	Label struct {
		Name string `json:"name"`
	} `json:"label"`
}

// isForkPR reports whether the PR's head branch may live in a different
// repo than the base — i.e. it comes from a fork. A same-repo PR has
// head.repo.full_name == base.repo.full_name == the webhook's
// repository.full_name. GitHub nulls head.repo when the fork was deleted,
// and that can't be told from a fork, so it counts as one: a trusted
// author's PR still deploys.
func isForkPR(pr *prEvent) bool {
	head := pr.PullRequest.Head.Repo.FullName
	if head == "" {
		return true
	}
	base := pr.PullRequest.Base.Repo.FullName
	if base == "" {
		base = pr.Repository.FullName
	}
	return !strings.EqualFold(head, base)
}

// authorMayWrite reports whether the PR author may push to the base repo,
// and so may run build + seed code against production secrets anyway.
// OWNER may. MEMBER and COLLABORATOR also cover org members and
// collaborators with read access only, so GitHub is asked; a failed
// lookup counts as no. Every other association is an outsider.
// installationID is the project's, for an event that doesn't carry one.
func (d *Dispatcher) authorMayWrite(ctx context.Context, pr *PullRequestEvent, installationID int64) bool {
	if pr.AuthorTrusted {
		return true
	}
	switch strings.ToUpper(pr.AuthorAssociation) {
	case "MEMBER", "COLLABORATOR":
	default:
		return false
	}
	check := d.WriteAccess
	if check == nil && d.Client != nil {
		check = d.Client.HasWriteAccess
	}
	owner, repo, ok := strings.Cut(pr.Repo, "/")
	if check == nil || !ok || pr.Author == "" {
		return false
	}
	if pr.InstallationID != 0 {
		installationID = pr.InstallationID
	}
	can, err := check(ctx, installationID, owner, repo, pr.Author)
	if err != nil {
		d.Logger.Warn("preview: author permission lookup failed; treating the author as an outsider", "repo", pr.Repo, "author", pr.Author, "err", err)
		return false
	}
	return can
}

type installationEvent struct {
	Action       string `json:"action"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

func (d *Dispatcher) onPush(ctx context.Context, body []byte) error {
	var p pushEvent
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("decode push: %w", err)
	}
	branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
	if !ok {
		return nil // a tag: nothing deploys from one
	}
	repoFullName := p.Repository.FullName

	projects, err := d.listProjects(ctx)
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}

	// Branch deletion: GitHub sends deleted=true and an all-zeros "after"
	// SHA. There is nothing to build — the ref is gone — so cancel any
	// in-flight builds for this branch (they'd otherwise clone a vanished
	// ref, fail, and page @here) and return before the build fan-out.
	if p.Deleted || isZeroSHA(p.After) {
		if d.Builds != nil { // guard matches the rest of this file's convention
			for _, proj := range projects {
				if !projectTracksRepo(ctx, d, &proj, repoFullName) {
					continue
				}
				if n, cerr := d.Builds.CancelBuildsForRepoRef(ctx, proj.Name, repoFullName, branch, "ref deleted (branch deleted)"); cerr != nil {
					d.Logger.Warn("cancel builds on branch delete", "project", proj.Name, "branch", branch, "err", cerr)
				} else if n > 0 {
					d.Logger.Info("branch deleted → cancelled in-flight builds", "project", proj.Name, "branch", branch, "cancelled", n)
				}
			}
		}
		return d.onBranchPush(ctx, &branchPush{Repo: repoFullName, RepoID: "github.com/" + strings.ToLower(repoFullName), Branch: branch}, true)
	}
	// [skip ci] / [ci skip] / [skip kuso] in the HEAD commit: kuso ignores
	// the push entirely (no builds, no config-as-code apply).
	if directive, ok := SkipCIDirective(p.HeadCommit.Message); ok {
		d.Logger.Info("push skipped by commit directive", "repo", repoFullName, "branch", branch, "directive", directive)
		return nil
	}
	changes := ParsePushChanges(body)
	var failed []error
	for _, proj := range projects {
		// Repo matching is now PER-SERVICE (multi-repo projects): a
		// service's effective repo is its spec.repo.url, falling back to
		// the project defaultRepo. We list services first, then build
		// only those whose effective repo+branch matches this push.
		// Services live in the project's execution namespace, which may
		// differ from the home ns when KusoProject.spec.namespace is set.
		svcItems, err := d.listProjectServices(ctx, proj.Name)
		if err != nil {
			d.Logger.Error("list services for push", "project", proj.Name, "err", err)
			failed = append(failed, fmt.Errorf("list services of %s: %w", proj.Name, err))
			continue
		}
		// Skip the whole project unless at least one of its services
		// tracks this repo (cheap pre-filter so we don't fetch
		// config-as-code or log for irrelevant projects). The
		// project-default-repo match is implied because services fall
		// back to it in serviceRepoMatches.
		anyMatch := false
		for i := range svcItems {
			if serviceRepoMatches(&svcItems[i], &proj, repoFullName) {
				anyMatch = true
				break
			}
		}
		if !anyMatch {
			continue
		}
		// Persistent-env branch tracking: an env may declare a non-default
		// spec.branch (e.g. a "staging" env tracking the `staging` branch).
		// A push to that branch must build the service so promoteImage can
		// route the image onto the matching env — but the default-branch
		// gate below drops it. Collect, per service, the set of non-empty
		// branches its persistent envs track, so we can widen the gate.
		// One env List per project (reused across the service loop), keyed
		// by SHORT service name to match the env labels. Preview envs are
		// excluded — they're driven by the separate onPullRequest path, and
		// their synthetic pr-N refs must not be matched against real
		// branch pushes.
		envBranches, err := d.envBranchesByService(ctx, proj.Name)
		if err != nil {
			// The default branch still builds below.
			d.Logger.Error("list envs for branch tracking", "project", proj.Name, "err", err)
			failed = append(failed, err)
		}
		// Detect PR-merge pushes so the build name reads as
		// "pr-42-<sha>" instead of the opaque "main-<unix-ms>". GH
		// puts either "Merge pull request #N" (merge commit) or
		// "Title (#N)" (squash) in head_commit.message.
		prNumber := extractMergedPR(p.HeadCommit.Message)
		// Prefer the head_commit SHA; fall back to "after" (the
		// post-push HEAD, present on every push event).
		headSHA := p.HeadCommit.ID
		if headSHA == "" {
			headSHA = p.After
		}
		d.Logger.Info("push → trigger builds", "project", proj.Name, "branch", branch, "services", len(svcItems), "pr", prNumber)

		// Config-as-code: fetch kuso.yaml from the repo at the pushed
		// ref and apply it before builds run. A failure doesn't stop them
		// (see applyConfigOnPush). Guarded by d.Reconciler != nil (nil on
		// kube-less installs) and the per-project configAsCode toggle.
		//
		// DEFAULT BRANCH ONLY: a non-default branch (e.g. `staging`) that a
		// persistent env tracks builds + promotes its IMAGE, but must not
		// apply that branch's kuso.yaml — doing so would let the staging
		// branch rewrite production-shared project/service settings. Config
		// stays sourced from the project's default branch.
		if branch == projectDefaultBranch(&proj) &&
			d.Reconciler != nil && d.Client != nil && configAsCodeEnabled(&proj) && headSHA != "" {
			installationID := int64(0)
			if proj.Spec.GitHub != nil {
				installationID = proj.Spec.GitHub.InstallationID
			}
			d.applyConfigOnPush(ctx, &proj, projects, svcItems, configPush{
				installationID: installationID,
				repoFullName:   repoFullName,
				branch:         branch,
				sha:            headSHA,
				pusher:         p.Pusher.Name,
			})
		}

		// Without the tracked branches a staging push would look like a
		// branch that wants its own env.
		if err == nil && proj.Spec.Previews.BranchEnvsOn() {
			_, berr := d.deployBranchEnvs(ctx, &proj, svcItems, &branchPush{
				Repo:    repoFullName,
				RepoID:  "github.com/" + strings.ToLower(repoFullName),
				Branch:  branch,
				SHA:     headSHA,
				Pusher:  p.Pusher.Name,
				Message: p.HeadCommit.Message,
				Changes: changes,
			}, envBranches)
			failed = append(failed, berr)
		}

		for i := range svcItems {
			fqn := svcItems[i].GetName()
			short := strings.TrimPrefix(fqn, proj.Name+"-")
			if short == "" {
				short = fqn
			}
			if d.Builds == nil {
				continue
			}
			// Per-service gate: build only services that track THIS repo
			// and whose default branch is the pushed branch. In a single-
			// repo project every service's effective repo is the project
			// default, so this preserves the old "build all on default-
			// branch push" behaviour; in a multi-repo project a push to
			// repo X builds only X's services (and skips services on
			// other repos or other branches).
			svcRepo, svcBranch := serviceEffectiveRepo(&svcItems[i], &proj)
			if !repoMatches(svcRepo, repoFullName) {
				continue
			}
			// Build if the pushed branch is the service default OR a branch
			// one of the service's persistent envs tracks. The latter is
			// what lets a `staging` env (spec.branch=staging) auto-deploy on
			// a push to `staging`; promoteImage then routes the image to
			// that env by branch. A push to a branch no env tracks (and
			// that isn't the default) is dropped — we don't build every
			// random branch push.
			if branch != svcBranch && !envBranches[short][branch] {
				continue
			}
			if serviceAutoDeployPaused(&svcItems[i]) {
				d.Logger.Info("push build skipped", "project", proj.Name, "service", short, "reason", "auto-deploy paused")
				continue
			}
			// Monorepo watch paths (see watchpaths.go).
			if ok, reason := pushTouchesService(serviceWatchPaths(&svcItems[i]), changes); !ok {
				d.Logger.Info("push build skipped", "project", proj.Name, "service", short, "reason", reason)
				continue
			}
			// For a PR-merge push, prefer the head SHA (so the build
			// CR carries a real ref instead of the synthetic
			// "<branch>-<unix-ms>"). For a regular push, also prefer
			// it. The Ref field on the request becomes the build's
			// image tag; keeping it tied to the real SHA makes
			// rollbacks pinpoint-able.
			req := builds.CreateBuildRequest{
				Branch:      branch,
				Forced:      p.Forced,
				TriggeredBy: "webhook",
				// pusher.name is the authenticated GitHub user who
				// pushed; head_commit.author.username is git-config
				// text and can be spoofed by a contributor on a
				// public repo. Never use the author field for
				// attribution.
				TriggeredByUser: p.Pusher.Name,
				CommitMessage:   firstLine(p.HeadCommit.Message),
			}
			if headSHA != "" && len(headSHA) >= 7 {
				req.Ref = headSHA
			}
			_ = prNumber // currently informational; future: stash on build label
			if _, err := d.Builds.Create(ctx, proj.Name, short, req); err != nil {
				// Dedup conflict on retried deliveries is the expected
				// path, not an error: GitHub re-fired the webhook while
				// the previous attempt was still creating the build.
				// Log at Debug so the operator's logs don't fill with
				// noise on every monorepo push.
				if errors.Is(err, builds.ErrConflict) {
					d.Logger.Debug("build trigger deduped (already in flight)",
						"project", proj.Name, "service", short, "ref", req.Ref)
				} else {
					d.Logger.Warn("build trigger", "project", proj.Name, "service", short, "err", err)
					// Invalid/not-found are permanent (a fromService
					// worker, a deleted service); anything else may pass
					// on a redelivery, so the delivery must not be
					// recorded as handled.
					if permanentBuildError(err) {
						d.notifyBuildRefused(proj.Name, short, fmt.Sprintf("the push of %s to %s", headSHA[:min(len(headSHA), 7)], branch), err)
					} else {
						failed = append(failed, fmt.Errorf("build %s/%s: %w", proj.Name, short, err))
					}
				}
			}
		}
	}
	return errors.Join(failed...)
}

// permanentBuildError: a redelivery would be refused the same way.
func permanentBuildError(err error) bool {
	return errors.Is(err, builds.ErrInvalid) || errors.Is(err, builds.ErrNotFound)
}

// notifyBuildRefused reports a build a webhook asked for and that will never
// start: the delivery counts as handled, so nothing else would say so.
func (d *Dispatcher) notifyBuildRefused(project, service, what string, cause error) {
	if d.Notifier == nil || errors.Is(cause, builds.ErrBuildsNothing) || errors.Is(cause, builds.ErrNotFound) {
		return
	}
	d.Notifier.Emit(builds.EventEnvelope{
		Type:     "build.failed",
		Title:    fmt.Sprintf("Not built: %s/%s", project, service),
		Body:     fmt.Sprintf("kuso did not build %s: %s", what, strings.TrimPrefix(cause.Error(), builds.ErrInvalid.Error()+": ")),
		Project:  project,
		Service:  service,
		Severity: "error",
	})
}

func (d *Dispatcher) onPullRequest(ctx context.Context, body []byte) error {
	var wire prEvent
	if err := json.Unmarshal(body, &wire); err != nil {
		return fmt.Errorf("decode pr: %w", err)
	}
	return d.handlePullRequest(ctx, wire.neutral())
}

// handlePullRequest runs a pull request event from any git host.
func (d *Dispatcher) handlePullRequest(ctx context.Context, pr *PullRequestEvent) error {
	repoFullName := pr.Repo

	switch pr.Action {
	case PRActionClosed:
		closedAt := pr.ClosedAt
		if closedAt.IsZero() {
			closedAt = pr.UpdatedAt
		}
		// A close stamped in the future would skip every later delivery
		// for the PR until that time, so it counts as closed now.
		if now := time.Now(); closedAt.IsZero() || closedAt.After(now) {
			closedAt = now
		}
		d.markPRClosed(ctx, repoFullName, pr.Number, closedAt)
	case PRActionReopened:
		d.clearPRClosed(ctx, repoFullName, pr.Number)
	case PRActionOpened, PRActionSynchronize, PRActionReadyForReview, PRActionLabeled:
		if d.prClosedSince(ctx, pr) {
			d.Logger.Info("preview skipped: PR already closed", "repo", repoFullName, "pr", pr.Number, "action", pr.Action)
			return nil
		}
		if pr.Action == PRActionOpened {
			d.clearPRClosed(ctx, repoFullName, pr.Number)
		}
	default:
		return nil
	}

	projects, err := d.listProjects(ctx)
	if err != nil {
		return fmt.Errorf("list projects: %w", err)
	}
	var failed []error
	headChecked := false
	for _, proj := range projects {
		if pr.Project != "" && proj.Name != pr.Project {
			continue
		}
		previewsOn := proj.Spec.Previews != nil && proj.Spec.Previews.Enabled
		if !previewsOn && pr.Action != PRActionClosed && !bumpBuildCheckEvent(pr) {
			continue
		}
		// List services up front so repo matching can be PER-SERVICE
		// (multi-repo projects): a PR on repo X previews only the
		// services that track repo X, not every service in the project.
		svcItems, err := d.listProjectServices(ctx, proj.Name)
		if err != nil {
			d.Logger.Error("list services for pr", "project", proj.Name, "err", err)
			failed = append(failed, fmt.Errorf("list services of %s: %w", proj.Name, err))
			continue
		}
		// Skip the project unless at least one service tracks this repo
		// (the project-default-repo match is implied via fallback).
		anyMatch := false
		for i := range svcItems {
			if serviceRepoIDMatches(&svcItems[i], &proj, pr.RepoID) {
				anyMatch = true
				break
			}
		}
		if !anyMatch {
			continue
		}
		// Teardown runs ahead of the previews/triggers gates: a PR
		// retargeted off a trigger branch, or closed after previews were
		// switched off, still has a preview to remove.
		if pr.Action == PRActionClosed {
			if pr.Merged && kube.IsBumpBranch(pr.HeadRef) {
				d.notifyBumpMerged(ctx, proj.Name, pr)
			}
			failed = append(failed, d.teardownPreview(ctx, &proj, svcItems, pr, previewsOn))
			continue
		}
		if !headChecked {
			headChecked = true
			d.adoptPRHead(ctx, &proj, pr)
		}
		failed = append(failed, d.runBumpBuildChecks(ctx, &proj, svcItems, pr))
		if !previewsOn || !previewActionDeploys(proj.Spec.Previews, pr) {
			continue
		}
		// Trigger gating (v0.17.0). When the project declares
		// previews.triggers[] the PR's base ref MUST match one of the
		// entries; the matched baseEnv tells us which existing env to
		// clone vars + addon subscriptions from.
		//
		// The base is always a non-production env: "staging" unless a
		// trigger names another one (a trigger naming production falls
		// back to staging). A service without one gets no preview — see
		// resolvePreviewBase.
		requestedBase, matched := PreviewTrigger(proj.Spec.Previews, pr.BaseRef)
		if !matched {
			d.Logger.Info("preview skipped: PR base branch not in triggers",
				"project", proj.Name, "pr", pr.Number,
				"base", pr.BaseRef)
			continue
		}
		// SECURITY GATE (fork-PR RCE): a preview env builds the PR's
		// head SHA and mounts the project's production addon + shared
		// secrets into the pod (see ensurePreviewEnv), then runs a
		// user-defined seed Job against them. For a PR from a fork
		// opened by an untrusted author that is arbitrary code
		// execution in-cluster with production credentials. Only
		// auto-deploy when the PR is same-repo OR the author has
		// write-level association, unless the project has explicitly
		// opted into fork previews. Skipping is per-project so a
		// multi-repo project's trusted PRs are unaffected.
		var projInstallation int64
		if proj.Spec.GitHub != nil {
			projInstallation = proj.Spec.GitHub.InstallationID
		}
		if pr.Fork && !proj.Spec.Previews.AllowForkPreviews && !d.authorMayWrite(ctx, pr, projInstallation) {
			d.Logger.Warn("preview skipped: untrusted fork PR (set previews.allowForkPreviews to override)",
				"project", proj.Name, "pr", pr.Number, "headRepo", pr.HeadRepo, "author", pr.Author)
			continue
		}
		// Opt-in gates (skipDrafts, requireLabel). A preview that already
		// exists is left running; closing the PR still tears it down.
		if reason := previewGateReason(proj.Spec.Previews, pr); reason != "" {
			d.Logger.Info("preview skipped: "+reason, "project", proj.Name, "pr", pr.Number)
			continue
		}
		failed = append(failed, d.deployPreviews(ctx, &proj, svcItems, pr, requestedBase, previewsOn))
	}
	return errors.Join(failed...)
}

// adoptPRHead points a GitHub delivery at the pull request's current head: a
// late or redelivered one names an older commit, which would replace the
// newer one in the preview.
func (d *Dispatcher) adoptPRHead(ctx context.Context, proj *kube.KusoProject, pr *PullRequestEvent) {
	owner, name, ok := strings.Cut(pr.Repo, "/")
	inst := pr.InstallationID
	if inst == 0 && proj.Spec.GitHub != nil {
		inst = proj.Spec.GitHub.InstallationID
	}
	if pr.Forge != nil || d.Client == nil || inst == 0 || !ok || pr.Number <= 0 {
		return
	}
	cli, err := d.Client.Installation(inst)
	if err == nil {
		var cur *gogithub.PullRequest
		cur, _, err = cli.PullRequests.Get(ctx, owner, name, pr.Number)
		// The API can lag behind the delivery.
		if head := cur.GetHead().GetSHA(); err == nil && head != "" && head != pr.HeadSHA && !cur.GetUpdatedAt().Before(pr.UpdatedAt) {
			d.Logger.Info("pull request delivery names an older commit; using the current head", "repo", pr.Repo, "pr", pr.Number, "delivered", pr.HeadSHA, "head", head)
			pr.HeadSHA = head
		}
	}
	if err != nil {
		d.Logger.Warn("current head of the pull request unavailable; using the delivery's", "repo", pr.Repo, "pr", pr.Number, "err", err)
	}
}

// previewCandidate is a service a PR event deploys a preview for.
type previewCandidate struct {
	fqn  string
	base *previewBase
}

// deployPreviews brings up or refreshes PR pr's previews for the services
// of proj that track its repo. The error is what a redelivery could fix.
func (d *Dispatcher) deployPreviews(ctx context.Context, proj *kube.KusoProject, svcItems []unstructured.Unstructured, pr *PullRequestEvent, requestedBase string, previewsOn bool) error {
	ns := d.nsFor(ctx, proj.Name)
	forge := d.forgeFor(proj, pr)
	var changes *PRChanges
	var noBase []string
	var candidates []previewCandidate
	// previewed holds the short names of the services that have, or are
	// about to get, a preview for this PR. Only their hosts are rewritten
	// to preview hosts; every other service keeps its staging address.
	previewed := map[string]bool{}
	var failed []error
	for i := range svcItems {
		fqn := svcItems[i].GetName()
		short := strings.TrimPrefix(fqn, proj.Name+"-")
		// Per-service repo gate: only preview services that track
		// the PR's repo. A multi-repo project's PR on repo X
		// shouldn't spin up preview envs for services on repo Y.
		if !serviceRepoIDMatches(&svcItems[i], proj, pr.RepoID) {
			continue
		}
		// Per-service opt-out: a service can set
		// spec.previews.disabled to skip PR previews even when
		// the project toggle is on. Useful for internal
		// services (workers, cron) that have no public URL.
		if svcPreviewsDisabled(&svcItems[i]) {
			continue
		}
		// Env-group clones (api-qa, …) are the app for a named env
		// and mount that env's addons; a PR previews the production
		// service only.
		if isEnvGroupCloneService(&svcItems[i]) {
			continue
		}
		existing := false
		if e, err := d.Kube.GetKusoEnvironment(ctx, ns, fmt.Sprintf("%s-pr-%d", fqn, pr.Number)); err == nil && e != nil && e.DeletionTimestamp == nil {
			existing = true
			previewed[short] = true
		}
		// Monorepo watch paths, against everything the PR changes (not
		// just the last push), so a preview follows the whole PR. When
		// the host can't list the files in full, every service builds.
		if paths := serviceWatchPaths(&svcItems[i]); len(paths) > 0 {
			if changes == nil {
				c := forge.ChangedFiles(ctx)
				changes = &c
			}
			if ok, reason := pushTouchesService(paths, PushChanges{Known: changes.Known, Files: changes.Files}); !ok {
				d.Logger.Info("preview skipped", "project", proj.Name, "service", short, "pr", pr.Number, "existing", existing, "reason", reason)
				continue
			}
		}
		base, err := d.resolvePreviewBase(ctx, ns, proj.Name, fqn, pr.BaseRef, requestedBase)
		if errors.Is(err, errNoStagingEnv) {
			// An existing preview is left running untouched; only
			// new spawns and resyncs are refused.
			noBase = append(noBase, short)
			continue
		}
		if err != nil {
			d.Logger.Warn("resolve preview base env", "service", fqn, "pr", pr.Number, "err", err)
			failed = append(failed, fmt.Errorf("preview of %s: %w", fqn, err))
			continue
		}
		previewed[short] = true
		candidates = append(candidates, previewCandidate{fqn: fqn, base: base})
	}
	previewDeployed := 0
	for _, c := range candidates {
		if err := d.ensurePreviewEnv(ctx, proj, c.fqn, pr, c.base, previewed); err != nil {
			d.Logger.Warn("ensure preview env", "service", c.fqn, "pr", pr.Number, "err", err)
			if !refused(err) {
				failed = append(failed, fmt.Errorf("preview of %s: %w", c.fqn, err))
			}
			continue
		}
		previewDeployed++
	}
	// A close handled by another replica meanwhile may have run its
	// teardown before the preview existed.
	if d.prClosedSince(ctx, pr) {
		d.Logger.Info("PR closed while its preview was being set up; tearing down", "project", proj.Name, "pr", pr.Number)
		return d.teardownPreview(ctx, proj, svcItems, pr, previewsOn)
	}
	if len(noBase) > 0 {
		d.reportPreviewSkipped(ctx, proj, pr, previewBaseName(requestedBase), noBase, previewDeployed == 0)
	}
	// Reviewer page (v0.17.0 Phase 2). Only fires on the event that
	// first brings the preview up — we don't re-post the URL on every
	// push to the same PR (would spam the conversation), and on a reopen,
	// which opens the closed row again.
	//
	// Gate on previewDeployed > 0: if no service matched the PR's
	// repo (or all had previews disabled / failed to deploy), there
	// is NO preview env, so posting a "Preview ready for review"
	// comment with a reviewer URL is a lie — the link would open a
	// review page for a preview that doesn't exist. Only advertise
	// a reviewer surface when at least one preview actually came up.
	if (previewFirstDeploy(pr.Action) || pr.Action == PRActionReopened) && previewDeployed > 0 {
		d.ensureReviewerSurface(ctx, proj, pr)
	}
	return errors.Join(failed...)
}

// teardownPreview removes PR #N's preview for the services in proj that
// track the PR's repo. PR numbers are per repo, so in a multi-repo project
// another repo's PR #N may have its own preview; that one is left alone,
// and so are the per-PR clone DBs both PRs share (they are
// keyed by project + N) until the last preview for #N is gone.
func (d *Dispatcher) teardownPreview(ctx context.Context, proj *kube.KusoProject, svcItems []unstructured.Unstructured, pr *PullRequestEvent, previewsOn bool) error {
	ns := d.nsFor(ctx, proj.Name)
	var envNames, svcFQNs []string
	var failed []error
	existed := false
	for i := range svcItems {
		// No previews-disabled / env-group gate here: a service opted out
		// after its preview was created still needs the cleanup.
		if !serviceRepoIDMatches(&svcItems[i], proj, pr.RepoID) {
			continue
		}
		fqn := svcItems[i].GetName()
		envName := fmt.Sprintf("%s-pr-%d", fqn, pr.Number)
		svcFQNs = append(svcFQNs, fqn)
		envNames = append(envNames, envName)
		if e, err := d.Kube.GetKusoEnvironment(ctx, ns, envName); err != nil && !apierrors.IsNotFound(err) {
			failed = append(failed, fmt.Errorf("get preview env %s: %w", envName, err))
		} else if err == nil && e != nil {
			existed = true
		}
	}
	if !existed && !previewsOn {
		return errors.Join(failed...) // previews off and nothing was ever deployed for this PR
	}
	// Cancel the PR's in-flight preview builds first, so a build queued
	// behind the concurrency limit doesn't clone a branch that is about to
	// be deleted and page @here. Only builds made for these preview envs
	// are touched: matching on the head branch name cancelled production
	// builds whenever a PR's head was named like a deployed branch.
	if d.Builds != nil {
		if n, cerr := d.Builds.CancelPreviewBuilds(ctx, proj.Name, envNames, "ref deleted (PR closed)"); cerr != nil {
			d.Logger.Warn("cancel builds on PR close", "project", proj.Name, "pr", pr.Number, "err", cerr)
		} else if n > 0 {
			d.Logger.Info("PR closed → cancelled in-flight preview builds", "project", proj.Name, "pr", pr.Number, "cancelled", n)
		}
	}
	var removed []string
	for _, fqn := range svcFQNs {
		if err := d.deletePreviewEnv(ctx, proj.Name, fqn, pr.Number); err != nil {
			d.Logger.Warn("delete preview env", "service", fqn, "pr", pr.Number, "err", err)
			failed = append(failed, err)
			continue
		}
		removed = append(removed, strings.TrimPrefix(fqn, proj.Name+"-"))
	}
	d.previewRemoved(ctx, proj.Name, targetOf(pr), removed)
	// The reviewer row is this repo's PR alone (audit history stays).
	if _, closed := d.prClosedAt(ctx, pr.Repo, pr.Number); closed {
		d.closeReviewerSurface(ctx, proj.Name, pr.RepoID, pr.Number)
	}
	others, err := d.otherPreviewEnvsForPR(ctx, ns, proj.Name, pr.Number, envNames)
	if err != nil {
		// Unknown: keep the shared clones rather than drop a DB another
		// preview may be using.
		d.Logger.Warn("list envs for PR close", "project", proj.Name, "pr", pr.Number, "err", err)
		return errors.Join(append(failed, err)...)
	}
	if len(others) > 0 {
		d.Logger.Info("PR closed: per-PR clones kept, another repo's PR with the same number still has a preview",
			"project", proj.Name, "pr", pr.Number, "repo", pr.Repo, "remaining", others)
		return errors.Join(failed...)
	}
	// Reopened while this ran (on another replica): the clones are the new
	// preview's now.
	closed := func(ctx context.Context) bool {
		_, closed := d.prClosedAt(ctx, pr.Repo, pr.Number)
		return closed
	}
	if !closed(ctx) {
		d.Logger.Info("PR reopened during its teardown: per-PR clones kept", "project", proj.Name, "pr", pr.Number)
		return errors.Join(failed...)
	}
	// Drop the per-PR addon clones after the envs, so the preview pod
	// terminates before the clone's conn secret vanishes.
	if d.PreviewDB != nil {
		if err := d.PreviewDB.DeletePRAddons(ctx, proj.Name, pr.Number, closed); err != nil {
			d.Logger.Warn("delete pr addons", "project", proj.Name, "pr", pr.Number, "err", err)
			failed = append(failed, fmt.Errorf("delete the database copies of PR #%d in %s: %w", pr.Number, proj.Name, err))
		}
	}
	if !closed(ctx) {
		return errors.Join(failed...)
	}
	// A row from before rows named their repo.
	d.closeReviewerSurface(ctx, proj.Name, "", pr.Number)
	return errors.Join(failed...)
}

// previewRemoved also covers a preview that never came up: its failures are
// what is left of it.
func (d *Dispatcher) previewRemoved(ctx context.Context, project string, t previewTarget, services []string) {
	if d.PreviewRemoved == nil || len(services) == 0 {
		return
	}
	if err := d.PreviewRemoved(ctx, project, t.scope(), services); err != nil {
		d.Logger.Warn("close the removed preview's problems", "project", project, "preview", t.String(), "err", err)
	}
}

// otherPreviewEnvsForPR lists the project's live preview envs for PR #N
// other than exclude: previews of the same PR number on another repo.
func (d *Dispatcher) otherPreviewEnvsForPR(ctx context.Context, ns, project string, prNumber int, exclude []string) ([]string, error) {
	envs, err := d.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list preview envs of %s: %w", project, err)
	}
	var out []string
	for i := range envs {
		e := &envs[i]
		if e.Spec.Kind != "preview" || e.Spec.PullRequest == nil || e.Spec.PullRequest.Number != prNumber {
			continue
		}
		if e.DeletionTimestamp != nil || slices.Contains(exclude, e.Name) {
			continue
		}
		out = append(out, e.Name)
	}
	return out, nil
}

func (d *Dispatcher) onInstallation(ctx context.Context, body []byte) error {
	var ev installationEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return fmt.Errorf("decode installation: %w", err)
	}
	d.Logger.Info("installation event", "action", ev.Action, "id", ev.Installation.ID)
	if d.Cache == nil {
		return nil
	}
	if ev.Action == "deleted" {
		if err := d.Cache.Delete(ctx, ev.Installation.ID); err != nil {
			d.Logger.Warn("installation cache delete", "id", ev.Installation.ID, "err", err)
		}
		return nil
	}
	if d.Client == nil {
		return nil
	}
	if err := d.Client.RefreshInstallations(ctx, d.Cache); err != nil {
		d.Logger.Warn("installation cache refresh", "err", err)
	}
	return nil
}

func (d *Dispatcher) onInstallationRepos(ctx context.Context, body []byte) error {
	var ev installationEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return fmt.Errorf("decode installation_repositories: %w", err)
	}
	if d.Client == nil || d.Cache == nil {
		return nil
	}
	if err := d.Client.RefreshInstallationRepos(ctx, d.Cache, ev.Installation.ID); err != nil {
		d.Logger.Warn("installation repos refresh", "id", ev.Installation.ID, "err", err)
	}
	return nil
}

// svcPreviewsDisabled reads spec.previews.disabled off the unstructured
// service. We pull straight from the unstructured map rather than
// decoding the full KusoService — both are O(1) lookups but staying on
// the unstructured side keeps this file from importing the projects
// package (and the import cycle that would create). A service in the
// recycle bin gets no preview or branch env either: it would run a deleted
// service outside the bin.
func svcPreviewsDisabled(u *unstructured.Unstructured) bool {
	if u == nil {
		return false
	}
	if kube.InBin(u.GetAnnotations()) {
		return true
	}
	disabled, found, err := unstructured.NestedBool(u.Object, "spec", "previews", "disabled")
	if err != nil || !found {
		return false
	}
	return disabled
}

// isEnvGroupCloneService reports whether u is a KusoService cloned into a
// non-production env group (`kuso env-group create`). CreateEnvGroup stamps
// kuso.sislelabs.com/env=<group> on those; production services carry no env
// label or env=production.
func isEnvGroupCloneService(u *unstructured.Unstructured) bool {
	env := u.GetLabels()[kube.LabelEnv]
	return env != "" && env != "production"
}

// serviceEffectiveRepo returns a service's effective repo URL + default
// branch: its own spec.repo.{url,defaultBranch}, each falling back to the
// project's defaultRepo when unset. Mirrors the build layer's resolution
// (builds.go) and reads off the unstructured service to avoid importing
// the projects package (like svcPreviewsDisabled).
func serviceEffectiveRepo(u *unstructured.Unstructured, proj *kube.KusoProject) (repoURL, branch string) {
	if u != nil {
		if v, found, err := unstructured.NestedString(u.Object, "spec", "repo", "url"); err == nil && found {
			repoURL = v
		}
		if v, found, err := unstructured.NestedString(u.Object, "spec", "repo", "defaultBranch"); err == nil && found {
			branch = v
		}
	}
	if proj.Spec.DefaultRepo != nil {
		if repoURL == "" {
			repoURL = proj.Spec.DefaultRepo.URL
		}
		if branch == "" {
			branch = proj.Spec.DefaultRepo.DefaultBranch
		}
	}
	if branch == "" {
		branch = "main"
	}
	return repoURL, branch
}

// serviceRepoIDMatches is serviceRepoMatches for a repo identity
// (kube.RepoIdentity form), which every git host's events carry.
func serviceRepoIDMatches(u *unstructured.Unstructured, proj *kube.KusoProject, repoID string) bool {
	repoURL, _ := serviceEffectiveRepo(u, proj)
	return repoURL != "" && repoID != "" && kube.RepoIdentity(repoURL) == repoID
}

// serviceRepoMatches reports whether the service's EFFECTIVE repo matches
// the incoming webhook repo (owner/name). This is what makes multi-repo
// projects work: a push/PR on repo X builds/previews only the services
// that actually track repo X, not every service in the project.
func serviceRepoMatches(u *unstructured.Unstructured, proj *kube.KusoProject, repoFullName string) bool {
	repoURL, _ := serviceEffectiveRepo(u, proj)
	return repoMatches(repoURL, repoFullName)
}

// isZeroSHA reports whether s is git's all-zeros object id, which GitHub
// sends as the push "after" SHA when a branch is DELETED (and as "before"
// when a branch is created). Accepts both the 40-char SHA-1 and 64-char
// SHA-256 forms.
func isZeroSHA(s string) bool {
	if s == "" {
		return false
	}
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(s, "0") == ""
}

// projectTracksRepo reports whether any service in the project builds from
// repoFullName (service spec.repo.url, falling back to the project
// defaultRepo). Used by the branch-delete path to skip projects that have
// nothing to cancel. Best-effort: a list error returns false (nothing to
// cancel there) rather than blocking the whole delete handler.
func projectTracksRepo(ctx context.Context, d *Dispatcher, proj *kube.KusoProject, repoFullName string) bool {
	items, err := d.listProjectServices(ctx, proj.Name)
	if err != nil {
		d.Logger.Error("list services for repo-tracks check", "project", proj.Name, "err", err)
		return false
	}
	for i := range items {
		if serviceRepoMatches(&items[i], proj, repoFullName) {
			return true
		}
	}
	return false
}

// projectDefaultBranch returns the branch config-as-code is sourced from —
// the project's defaultRepo.defaultBranch, defaulting to "main". Mirrors
// the fallback in serviceEffectiveRepo.
func projectDefaultBranch(proj *kube.KusoProject) string {
	if proj.Spec.DefaultRepo != nil && proj.Spec.DefaultRepo.DefaultBranch != "" {
		return proj.Spec.DefaultRepo.DefaultBranch
	}
	return "main"
}

// envBranchesByService maps a project's SHORT service name → the set of
// non-empty branches its PERSISTENT (non-preview) environments track. Used
// to widen the push-build gate so a push to a branch a persistent env
// declares (e.g. a `staging` env's spec.branch=staging) triggers a build,
// which promoteImage then routes onto that env by branch.
//
// Preview envs (spec.pullRequest set) are excluded: their branch is a PR
// head ref, driven by onPullRequest, and must never be matched against a
// plain branch push here. Envs with an empty spec.branch are excluded too
// (they'd otherwise widen the gate to every push).
//
// Reads fields off the unstructured env directly (like serviceEffectiveRepo
// / svcPreviewsDisabled) to avoid a full typed conversion. env.spec.service
// is the FQN ("<project>-<service>"); the gate keys on the SHORT name, so we
// strip the project prefix to match.
func (d *Dispatcher) envBranchesByService(ctx context.Context, project string) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	raw, err := d.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(d.nsFor(ctx, project)).
		List(ctx, metav1.ListOptions{LabelSelector: kube.LabelSelector(map[string]string{kube.LabelProject: project})})
	if err != nil {
		return nil, fmt.Errorf("list envs of %s: %w", project, err)
	}
	for i := range raw.Items {
		obj := raw.Items[i].Object
		// Preview env (spec.pullRequest set, or a branch env) — skip.
		if _, found, _ := unstructured.NestedMap(obj, "spec", "pullRequest"); found {
			continue
		}
		if kind, _, _ := unstructured.NestedString(obj, "spec", "kind"); kind == "preview" {
			continue
		}
		envBranch, _, _ := unstructured.NestedString(obj, "spec", "branch")
		svcFQN, _, _ := unstructured.NestedString(obj, "spec", "service")
		if envBranch == "" || svcFQN == "" {
			continue
		}
		short := strings.TrimPrefix(svcFQN, project+"-")
		if short == "" {
			short = svcFQN
		}
		if out[short] == nil {
			out[short] = map[string]bool{}
		}
		out[short][envBranch] = true
	}
	return out, nil
}

// ensurePreviewEnv creates (or recreates) the preview KusoEnvironment
// for service+PR and triggers a build off the PR head ref. Env vars,
// per-env secrets, addon subscriptions and the DB seed come from base (the
// service's staging env), never from production.
func (d *Dispatcher) ensurePreviewEnv(ctx context.Context, proj *kube.KusoProject, serviceFQN string, pr *PullRequestEvent, base *previewBase, previewed map[string]bool) error {
	t := targetOf(pr)
	envName := serviceFQN + "-" + t.suffix()
	short := strings.TrimPrefix(serviceFQN, proj.Name+"-")
	if short == "" {
		short = serviceFQN
	}
	// Preview hosts default to the project's baseDomain (the kuso-managed
	// *.sislelabs.com base), but a project can pin previews under its own
	// custom domain via previews.baseDomain (e.g. frontend-pr-35.tickero.bg
	// instead of …tickero.sislelabs.com). This flows through to both the
	// env's Host and buildPreviewHostRewrite below, which are parameterized
	// on baseDomain.
	baseDomain := previewBaseDomain(proj)
	pushedAt := time.Now().UTC()
	expiresAt := pushedAt.Add(previewTTL(proj, t)).Format(time.RFC3339)

	ns := d.nsFor(ctx, proj.Name)
	// A close→reopen inside the helm-uninstall finalizer window finds the
	// env and its clones still present but terminating; updating/reusing
	// them leaves nothing once the finalizers finish. Wait them out.
	if err := d.awaitPreviewTeardown(ctx, ns, proj.Name, envName, t); err != nil {
		return err
	}
	host := t.host(short, baseDomain)
	existing, err := d.claimPreviewEnv(ctx, ns, proj, serviceFQN, short, envName, baseDomain, host, t, pr)
	if err != nil {
		return err
	}
	// Attach addon connection secrets + project shared secret so the
	// preview pod has the same DATABASE_URL / REDIS_URL / RESEND_API_KEY
	// the production env has. Previously previews booted with no envs
	// and crashlooped on missing DATABASE_URL.
	var envFromSecrets []string
	if d.AddonConnSecrets != nil {
		if secs, err := d.AddonConnSecrets(ctx, proj.Name); err == nil {
			envFromSecrets = secs
		}
	}
	// Snapshot the canonical (pre-clone-swap) project addon-conn list so
	// the subscription filter below sees "<project>-<addon>-conn" names.
	projectAddonConns := append([]string(nil), envFromSecrets...)
	// Filter the addon-conn list by the PARENT service's subscribedAddons
	// BEFORE cloning + the swap, exactly like the production env path
	// (services_ops/propagate apply filterEnvFromForSubscription). Without
	// this, preview envs blanket-mount every addon's conn regardless of
	// subscription — leaking db/redis/nats creds into a public frontend
	// preview pod (frontend subscribes to none; backoffice to storage
	// only). nil subscription = legacy mount-all (unchanged). The staging
	// base's subscription wins; the service's is the fallback.
	baseSubs := base.Env.Spec.SubscribedAddons
	if baseSubs == nil {
		baseSubs = previewSubscribedAddons(ctx, d, ns, serviceFQN)
	}
	if baseSubs == nil && d.AutoMountConnSecrets != nil {
		if secs, err := d.AutoMountConnSecrets(ctx, proj.Name); err == nil {
			envFromSecrets = secs
		}
	}
	if baseSubs != nil {
		envFromSecrets = filterConnsBySubscription(envFromSecrets, baseSubs, projectAddonConns, proj.Name)
	}
	pgCloneMap, unclonedProd, err := d.previewConnSwaps(ctx, ns, proj, short, t, pr, base)
	if err != nil {
		return err
	}
	envFromSecrets = swapPGCloneSecrets(envFromSecrets, pgCloneMap)
	// The project- and instance-shared Secrets are never mounted whole on a
	// preview (ISO-2); keys it needs arrive through the base env's own
	// Secret or the service's previewEnvVars.
	port := int32(8080)
	var parentSvc *kube.KusoService
	var svcPreviewEnvVars []kube.KusoEnvVar
	var svcSharedEnvKeys []string
	var svcSubscribedAddons []string
	var svcRelease *kube.KusoReleaseSpec
	var svcVolumes []kube.KusoVolume
	// Fail closed: building the preview from zero values would publish an
	// internal service, skip its release hook and mount every addon, and
	// the update path below would overwrite a correct preview with that.
	// Leave the env untouched; the next push retries.
	svc, err := d.Kube.GetKusoService(ctx, ns, serviceFQN)
	if err != nil {
		return fmt.Errorf("get service %s for the preview of %s: %w", serviceFQN, t, err)
	}
	if svc != nil {
		if svc.Spec.Port > 0 {
			port = svc.Spec.Port
		}
		parentSvc = svc
		// Carry the service's release hook (e.g. `migrate up`) onto the
		// preview env so the build poller runs the SAME release Job for
		// the preview against the per-PR clone DB before promote. Without
		// this, a PR that adds a migration boots its preview against the
		// cloned-but-un-migrated schema and 500s. The release Job uses the
		// PR's image, so the PR's own migrations run.
		svcRelease = svc.Spec.Release
		// Capture subscription state for inheritance into the preview
		// env. nil = inherit-all (legacy mount-everything); non-nil
		// passes through verbatim so the preview pod sees exactly the
		// same shared-secret keys + addon-conn secrets the production
		// pod sees.
		svcSharedEnvKeys = svc.Spec.SharedEnvKeys
		svcSubscribedAddons = svc.Spec.SubscribedAddons
		svcVolumes = kube.VolumesForEnv(svc.Spec.Volumes, false)
		if svc.Spec.Previews != nil {
			svcPreviewEnvVars = svc.Spec.Previews.PreviewEnvVars
		}
	}
	// Inherit env vars from the matched baseEnv (post-v0.17.0). The
	// previous behaviour stamped no inline EnvVars on the preview,
	// which meant per-env URL overrides like NEXT_PUBLIC_API_URL never
	// reached the reviewer's browser. Now: clone the baseEnv's EnvVars
	// outright as the foundation. Per-service previewEnvVars overlay
	// on top so "DEMO_MODE=true" survives every resync.
	var baseEnvVars []kube.KusoEnvVar
	var baseEnvFromSecrets []string
	var baseEnvOverrides []string
	{
		baseEnv := base.Env
		baseEnvVars = append(baseEnvVars, baseEnv.Spec.EnvVars...)
		// Carry the base env's deliberate per-env overrides forward
		// so the preview inherits the same pinned set.
		baseEnvOverrides = append([]string(nil), baseEnv.Spec.EnvOverrides...)
		// Also clone EnvFromSecrets so per-env secret mounts come
		// across. The base env's own Secrets get swapped to the per-PR
		// name by clonePerEnvSecretsForPreview below; its addon clones
		// were mapped by stagingConnSwaps.
		baseEnvFromSecrets = append([]string(nil), baseEnv.Spec.EnvFromSecrets...)
		// The base env's subscriptions win; the service's are the
		// fallback for a legacy (nil) base.
		if baseEnv.Spec.SharedEnvKeys != nil {
			svcSharedEnvKeys = baseEnv.Spec.SharedEnvKeys
		}
		if baseEnv.Spec.SubscribedAddons != nil {
			svcSubscribedAddons = baseEnv.Spec.SubscribedAddons
		}
		// Fall back to the baseEnv's release hook when the service
		// itself carries none.
		if svcRelease == nil && baseEnv.Spec.Release != nil {
			svcRelease = baseEnv.Spec.Release
		}
	}
	// Union the cloned baseEnv envFromSecrets with the addon-conn +
	// shared list we built up earlier. The clone goes first so the
	// per-env secret (which will be swapped to its pr-N name) is
	// mounted before the broader shared secrets — kube's envFrom
	// merge semantics make later entries win on key collision, which
	// is wrong for our case (we want per-env values to override
	// shared defaults). dedupe handles the project-shared name
	// appearing in both lists.
	envFromSecrets = dedupePreserveOrder(append(baseEnvFromSecrets, envFromSecrets...))
	// baseEnvFromSecrets is the base env's list verbatim, so it still names
	// the base's addon conns and may carry blanket shared mounts; the scrub
	// swaps the first and drops the second.
	envFromSecrets = scrubPreviewEnvFrom(envFromSecrets, proj.Name, short, projectAddonConns, svcSubscribedAddons, pgCloneMap)
	var withheldConns []string
	envFromSecrets = slices.DeleteFunc(envFromSecrets, func(n string) bool {
		if unclonedProd[n] {
			withheldConns = append(withheldConns, n)
			return true
		}
		return false
	})
	// Merge in previewEnvVars: by name, preview overrides win over
	// the baseEnv copy. Empty list = no overrides (most common).
	mergedEnvVars := mergePreviewEnvVars(baseEnvVars, svcPreviewEnvVars)
	// Same rule as the envFrom scrub: no per-key path into the production
	// service or env secret, nor into the shared Secrets beyond what
	// previewEnvVars opts in.
	mergedEnvVars = dropSecretKeyRefsTo(mergedEnvVars, kube.ServiceSecretName(proj.Name, short))
	mergedEnvVars = dropSecretKeyRefsTo(mergedEnvVars, kube.EnvSecretName(proj.Name, short, "production"))
	mergedEnvVars = addons.DropPreviewSharedRefs(mergedEnvVars, proj.Name, svcPreviewEnvVars)

	// Per-preview URL rewrite (v0.17.4). The cloned envVars carry
	// production URLs (NEXT_PUBLIC_API_URL=https://api.tickero.bg) —
	// reviewing PR-35 the browser CSP allows only the preview's own
	// connect-src, and the API on api.tickero.bg won't accept the
	// preview's auth cookies anyway. Build a {prodHost → prHost}
	// map from every service in the project, then rewrite literal
	// envVar values + per-env Secret contents.
	//
	// The map is built per call so it can't be stale across PR sync
	// events; project + service list is already cached by the
	// kube informer so this is a slice walk, not new API calls.
	hostRewrite := d.buildPreviewHostRewrite(ctx, proj, t, baseDomain, previewed)
	mergedEnvVars = rewriteEnvVarValues(mergedEnvVars, hostRewrite)
	// Repoint any envVar secretKeyRef that targets a source addon-conn
	// Secret (e.g. DATABASE_READ_URL → tickero-db-conn) to the per-PR
	// clone, so a preview reads from its OWN database, not prod.
	mergedEnvVars = swapPGCloneSecretRefsInEnvVars(mergedEnvVars, pgCloneMap)
	var withheldVars []string
	mergedEnvVars = slices.DeleteFunc(slices.Clone(mergedEnvVars), func(v kube.KusoEnvVar) bool {
		ref, _ := v.ValueFrom["secretKeyRef"].(map[string]any)
		name, _ := ref["name"].(string)
		if unclonedProd[name] && !previewEnvVarOptIn(svcPreviewEnvVars, v.Name, name) {
			withheldVars = append(withheldVars, v.Name+"->"+name)
			return true
		}
		return false
	})
	// A preview env-var still pointing at a project addon-conn AFTER the
	// swap means the pod will read the PRODUCTION datastore. That is a
	// data-integrity risk, not a cosmetic one: previews run seed and
	// release (migration) Jobs against whatever DATABASE_URL resolves to.
	// It happens whenever a source addon is renamed/replaced/deleted while
	// a PR is open, or when the addon is external (never cloneable). The
	// swap used to fail SILENTLY here; warn loudly with the exact keys so
	// the leak is greppable instead of showing up as a crashloop days later.
	if leaked := unclonedAddonConnRefs(mergedEnvVars, projectAddonConns, pgCloneMap); len(leaked) > 0 {
		d.Logger.Warn("preview env-var still points at a project addon conn — preview will use PRODUCTION data",
			"project", proj.Name, "service", short, "pr", pr.Number, "vars", leaked)
	}

	// Clone any per-env-scoped Secret values from the baseEnv into a
	// per-PR Secret, with URL rewrites applied. This is the only way
	// preview pods get correct NEXT_PUBLIC_* values — they're set
	// per-env via the Secret, not via shared. Also swaps every
	// reference to the source Secret name (in envFromSecrets and in
	// envVars[].valueFrom.secretKeyRef.name) to point at the new
	// per-PR Secret.
	var withheldValues []string
	var notifyValues bool
	{
		swapped, err := d.clonePerEnvSecretsForPreview(
			ctx, ns, proj.Name, short, base, t,
			envFromSecrets, mergedEnvVars, hostRewrite, svcPreviewEnvVars,
		)
		if err != nil {
			// Never mount the base's Secrets directly: they skip the host
			// rewrite and are staging's live config.
			d.Logger.Warn("preview per-env secret clone",
				"service", short, "pr", pr.Number, "err", err)
			for _, n := range base.Secrets {
				envFromSecrets = slices.DeleteFunc(envFromSecrets, func(s string) bool { return s == n })
				mergedEnvVars = dropSecretKeyRefsTo(mergedEnvVars, n)
			}
		} else {
			envFromSecrets = swapped.envFromSecrets
			mergedEnvVars = swapped.envVars
			withheldValues = swapped.withheld
			notifyValues = swapped.newlyWithheld
		}
	}

	previewOverrides := previewEnvOverrides(baseEnvOverrides, mergedEnvVars)

	objMeta := metav1.ObjectMeta{
		Name: envName,
		Labels: map[string]string{
			"kuso.sislelabs.com/project": proj.Name,
			"kuso.sislelabs.com/service": short,
			"kuso.sislelabs.com/env":     t.scope(),
		},
		Annotations: map[string]string{kube.AnnLastPushAt: pushedAt.Format(time.RFC3339)},
	}
	if parentSvc != nil {
		objMeta.OwnerReferences = []metav1.OwnerReference{kube.OwnerRefForService(parentSvc)}
	}
	var svcFiles []kube.KusoFile
	if svc != nil {
		svcFiles = svc.Spec.Files
	}
	previewFiles := func(mounted []string) ([]kube.KusoEnvFile, error) {
		return d.Kube.EnvFiles(ctx, ns, proj.Name, short, t.scope(), svcFiles, mounted)
	}
	files, err := previewFiles(envFromSecrets)
	if err != nil {
		return fmt.Errorf("preview files: %w", err)
	}
	env := &kube.KusoEnvironment{
		ObjectMeta: objMeta,
		Spec: kube.KusoEnvironmentSpec{
			Project:     proj.Name,
			Service:     serviceFQN,
			Kind:        "preview",
			Branch:      pr.HeadRef,
			PullRequest: t.pullRequest(pr.HeadRef),
			TTL:         &kube.KusoTTL{ExpiresAt: expiresAt},
			Port:        port,
			// Previews are always a single replica with NO autoscaling —
			// they're throwaway review envs, not production. Pin both
			// explicitly so a baseEnv clone or a future scale propagation
			// can't give a preview production's HPA (min 2+). The
			// propagate.go scale block also skips Kind=="preview".
			ReplicaCount:     func() *int { v := 1; return &v }(),
			Autoscaling:      nil,
			Host:             host,
			TLSEnabled:       true,
			ClusterIssuer:    "letsencrypt-prod",
			IngressClassName: "traefik",
			EnvFromSecrets:   envFromSecrets,
			// Cloned from baseEnv + per-service previewEnvVars overlay.
			// nil when no baseEnv was matched (triggers list empty) and
			// no previewEnvVars are defined — preserves legacy zero-
			// vars behavior for projects that haven't opted into the
			// new model.
			EnvVars: mergedEnvVars,
			// Per-PR literals are deliberate overrides — see the
			// previewOverrides computation above (Bug 5 fix).
			EnvOverrides: previewOverrides,
			// Inherit subscription state so the preview pod sees the
			// same shared-secret keys + addon-conn secrets the base
			// pod does. nil means legacy mount-all (pre-v0.16.10).
			SharedEnvKeys:    svcSharedEnvKeys,
			SubscribedAddons: svcSubscribedAddons,
			// DisableServiceLinks and EphemeralStorageLimit are set here as
			// well as on create because the resync below replaces the spec
			// wholesale.
			DisableServiceLinks:   true,
			EphemeralStorageLimit: kube.DefaultEphemeralStorageLimit,
			Volumes:               svcVolumes,
			Files:                 files,
		},
	}

	if svc != nil {
		env.Spec.InheritService(&proj.Spec, &svc.Spec)
	}
	env.Spec.Release = svcRelease // the base env's when the service has none
	projects.InheritOverrides(&env.Spec, &base.Env.Spec)
	// Not inherited: a stopped service must not boot every new preview dead,
	// and previews have their own scale-down and scheduling (Sleep, Placement).

	var written *kube.KusoEnvironment
	if existing != nil {
		// Update in place rather than delete + recreate. The previous
		// flow (delete, then Create) was racing with helm-operator's
		// uninstall finalizer (§6.5): delete sets deletionTimestamp,
		// helm-operator can't uninstall a non-existent helm release so
		// the finalizer stays, the next Create returns "already exists,
		// object is being deleted", and the env CR is permanently
		// stuck — preview pod terminated, no replacement spawned.
		//
		// Spec-level Update keeps the same CR alive; the operator
		// reconciles the helm release against the new values, no
		// finalizer drama. We carry over EnvFromSecrets so per-env
		// secrets the reviewer set on the preview survive a resync
		// (the shared <project>-<service>-secrets is no longer
		// auto-attached to previews; see attachToAllEnvs).
		//
		// The carried list is scrubbed like a fresh one: a preview created
		// before a mount fix (or before a new addon clone) would otherwise
		// keep mounting production conns on every resync.
		// The fresh list is unioned in so a mount the base gained since
		// (its per-env Secret, a staging bucket) reaches the preview too.
		fresh := envFromSecrets
		scrub := func(in []string) []string {
			out := scrubPreviewEnvFrom(dedupePreserveOrder(append(slices.Clone(in), fresh...)), proj.Name, short, projectAddonConns, svcSubscribedAddons, pgCloneMap)
			return slices.DeleteFunc(out, func(n string) bool { return unclonedProd[n] })
		}
		envFromSecrets = scrub(existing.Spec.EnvFromSecrets)
		env.Spec.EnvFromSecrets = envFromSecrets
		// RMW under optimistic concurrency: replace the spec wholesale on
		// the freshly-fetched CR so a concurrent write (operator status
		// patch, or a second replica handling a rapid re-sync of the same
		// PR) can't be lost. We carry EnvFromSecrets from the object we
		// read at the top; re-read it inside the closure so a change that
		// landed in between survives.
		desiredSpec := env.Spec
		if written, err = d.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, env.Name, func(cur *kube.KusoEnvironment) error {
			spec := desiredSpec
			spec.EnvFromSecrets = scrub(cur.Spec.EnvFromSecrets)
			// The last build keeps serving until the new one is promoted.
			spec.Image = cur.Spec.Image
			if spec.Files, err = previewFiles(spec.EnvFromSecrets); err != nil {
				return err
			}
			secret, err := d.livePreviewAuth(ctx, proj.Name)
			if err != nil {
				return err
			}
			if err := setPreviewAuth(&spec, secret, cur.Spec.BasicAuthMarker); err != nil {
				return err
			}
			cur.Spec = spec
			stampPush(cur, pushedAt)
			return nil
		}); err != nil {
			return fmt.Errorf("update preview env: %w", err)
		}
	} else {
		if !t.branch() && d.prClosedSince(ctx, pr) {
			return fmt.Errorf("PR #%d was closed meanwhile", pr.Number)
		}
		secret, err := d.livePreviewAuth(ctx, proj.Name)
		if err == nil {
			err = setPreviewAuth(&env.Spec, secret, env.Spec.BasicAuthMarker)
		}
		if err != nil {
			return err
		}
		if written, err = d.Kube.CreateKusoEnvironment(ctx, ns, env); err != nil {
			return fmt.Errorf("create preview env: %w", err)
		}
	}
	if err := d.settlePreviewAuth(ctx, ns, proj.Name, env.Name); err != nil {
		return err
	}
	seedBuild, buildErr := d.startPreviewBuild(ctx, ns, proj, serviceFQN, short, envName, parentSvc, t, pr)
	// User-defined seed command (v0.17.0 Phase 2). Runs as a one-shot
	// kube Job in a clone of the build image so it has access to the
	// app's package scripts / vendored deps. Uses the same envFromSecrets
	// + envVars the runtime pod will, so DATABASE_URL etc. resolve
	// correctly. Best-effort: a seed-job submission failure logs but
	// doesn't fail the dispatch — the preview pod still comes up;
	// reviewer sees "seed failed" on the reviewer page.
	if buildErr == nil && parentSvc != nil && parentSvc.Spec.Previews != nil && parentSvc.Spec.Previews.Seed != "" {
		buildImage := previewSeedImage(seedBuild, proj.Name, short, pr.HeadSHA)
		podVars, podSecrets := kube.PodMounts(&kube.KusoEnvironment{ObjectMeta: written.ObjectMeta, Spec: kube.KusoEnvironmentSpec{EnvVars: mergedEnvVars, EnvFromSecrets: envFromSecrets}})
		seedEnvVars := envVarsForSeed(podVars)
		if err := d.runPreviewSeedJob(ctx, proj.Name, envName, t.scope(), buildImage, parentSvc.Spec.Previews.Seed, podSecrets, seedEnvVars, parentSvc.Spec.PrivateEgress, parentSvc.Spec.PlatformAPIEgress, parentSvc.Spec.SecurityContext); err != nil {
			d.Logger.Warn("preview seed job", "env", envName, "err", err)
		}
	}
	// Tell the user once: when the preview is first created, or when an
	// existing preview still mounted one of these (the first push after
	// this policy shipped). Every push re-applies it silently otherwise.
	var notifyConns []string
	if len(withheldConns) > 0 || len(withheldVars) > 0 {
		d.Logger.Warn("preview: production addon conns withheld (no per-PR clone)",
			"project", proj.Name, "service", short, "pr", pr.Number, "conns", withheldConns, "vars", withheldVars)
		if existing == nil || slices.ContainsFunc(existing.Spec.EnvFromSecrets, func(n string) bool { return unclonedProd[n] }) {
			notifyConns = append(withheldConns, withheldVars...)
		}
	}
	if len(withheldValues) > 0 {
		d.Logger.Warn("preview: keys holding production's value withheld",
			"project", proj.Name, "service", short, "pr", pr.Number, "keys", withheldValues)
	}
	if !notifyValues {
		withheldValues = nil
	}
	if len(notifyConns) > 0 || len(withheldValues) > 0 {
		d.notifyPreviewWithheld(proj.Name, short, t, notifyConns, withheldValues)
	}
	if buildErr != nil {
		return buildErr
	}
	d.Logger.Info("preview env ready", "env", envName, "preview", t.String())
	return nil
}

func previewTTL(proj *kube.KusoProject, t previewTarget) time.Duration {
	ttl := 7 * 24 * time.Hour
	if t.branch() {
		ttl = proj.Spec.Previews.BranchEnvs.BranchEnvTTL()
	} else if proj.Spec.Previews != nil && proj.Spec.Previews.TTLDays > 0 {
		ttl = time.Duration(proj.Spec.Previews.TTLDays) * 24 * time.Hour
	}
	return ttl
}

// claimPreviewEnv returns the preview's existing environment, or nil once its
// name and host are known to be free.
func (d *Dispatcher) claimPreviewEnv(ctx context.Context, ns string, proj *kube.KusoProject, serviceFQN, short, envName, baseDomain, host string, t previewTarget, pr *PullRequestEvent) (*kube.KusoEnvironment, error) {
	existing, err := d.Kube.GetKusoEnvironment(ctx, ns, envName)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("get existing env: %w", err)
	}
	if existing != nil && existing.DeletionTimestamp != nil {
		return nil, fmt.Errorf("preview env %s is being deleted; the next push recreates it", envName)
	}
	// Service "web" env "x-pr-1" has the CR name of service "web-x"'s PR 1.
	if existing != nil && !isPreviewOf(existing, proj.Name, serviceFQN) {
		cerr := fmt.Errorf("environment %s is not a preview of %s; rename one of them", envName, short)
		d.notifyPreviewRefused(proj.Name, short, t, cerr)
		return nil, refusedError{cerr}
	}
	// Two branches can share a slug ("agent/x" and "agent-x"); the second
	// must not take over the first one's environment.
	if t.branch() && existing != nil && existing.Spec.Branch != pr.HeadRef {
		cerr := fmt.Errorf("branch %q has the same environment name as branch %q (%s); rename one of them", pr.HeadRef, existing.Spec.Branch, envName)
		d.notifyPreviewRefused(proj.Name, short, t, cerr)
		return nil, refusedError{cerr}
	}
	// Before anything is cloned: a new preview claims its host, and an
	// existing one does when previews.baseDomain moved it.
	if existing == nil {
		if cerr := projects.CheckReleaseNameFree(ctx, d.Kube, ns, d.Namespace, envName); cerr != nil {
			d.notifyPreviewRefused(proj.Name, short, t, cerr)
			return nil, reportedError{cerr}
		}
	}
	if existing == nil || !strings.EqualFold(existing.Spec.Host, host) {
		all, err := projects.EnvsOverlapping(ctx, d.Kube, host)
		if err != nil {
			return nil, fmt.Errorf("list envs for preview host check: %w", err)
		}
		if cerr := projects.CheckPreviewHost(all, host, proj.Name, envName, baseDomain == proj.Spec.BaseDomain); cerr != nil {
			cerr = fmt.Errorf("preview host: %w", cerr)
			d.notifyPreviewRefused(proj.Name, short, t, cerr)
			return nil, reportedError{cerr}
		}
	}
	return existing, nil
}

// previewConnSwaps clones the addons a preview gets its own copy of. It
// returns the conn that replaces each source conn, and the conns to withhold.
func (d *Dispatcher) previewConnSwaps(ctx context.Context, ns string, proj *kube.KusoProject, short string, t previewTarget, pr *PullRequestEvent, base *previewBase) (map[string]string, map[string]bool, error) {
	// Per-PR clones of every postgres and redis addon (see
	// previewdb.EnsurePRAddons). The clone's conn secrets REPLACE the
	// source's so the preview pod talks to its own datastores instead of
	// production. A clone failure refuses the preview (see below) rather
	// than falling back to the source. Other kinds are handled below: s3
	// goes read-only or to the base's own clone, the rest is withheld. The
	// clone only survives the swap when the source conn survived the
	// subscription filter above, so a frontend preview (no db subscription)
	// correctly gets no clone conn.
	// pgCloneByOrigin maps source addon-conn → per-PR clone-conn; captured
	// here so the SAME swap applies to envVars' secretKeyRefs below
	// (DATABASE_READ_URL etc.), not just the envFromSecrets list.
	var pgCloneMap map[string]string
	if d.PreviewDB != nil {
		// cloneByOrigin comes from the cloner, which held the source addon
		// while creating the clone. Do NOT re-derive it from the clone's
		// name — see EnsureEnvAddonsMapped for why that fails open.
		var cloneByOrigin map[string]string
		var err error
		if t.branch() {
			_, cloneByOrigin, err = d.PreviewDB.EnsureBranchAddons(ctx, proj.Name, t.slug, base.Scope)
		} else {
			_, cloneByOrigin, err = d.PreviewDB.EnsurePRAddons(ctx, proj.Name, pr.Number, base.Scope)
		}
		if err != nil {
			// Fail closed. Without its clone the preview would mount the
			// production conn, and its seed command and release hook would
			// write to the production database on every push. Leave any
			// existing preview env untouched; the next push retries.
			d.notifyPreviewRefused(proj.Name, short, t, err)
			return nil, nil, reportedError{fmt.Errorf("preview db clone for %s: %w", t, err)}
		}
		pgCloneMap = cloneByOrigin
	}
	// The base env's own clones: its databases map onto the per-PR clones,
	// its other datastores (s3) replace the production conns they shadow.
	// Fail closed when they can't be read.
	baseClones, err := d.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{kube.LabelProject: proj.Name, kube.LabelEnv: base.Scope})
	if err != nil {
		d.notifyPreviewRefused(proj.Name, short, t, err)
		return nil, nil, reportedError{fmt.Errorf("preview base addons for %s: %w", t, err)}
	}
	baseSwap, baseWithheld := stagingConnSwaps(baseClones, proj.Name, pgCloneMap)
	connSwap := make(map[string]string, len(pgCloneMap)+len(baseSwap))
	for k, v := range pgCloneMap {
		connSwap[k] = v
	}
	for k, v := range baseSwap {
		connSwap[k] = v
	}
	// Production conns the preview has no clone of (external DBs, mongodb,
	// brokers, external s3, …) are withheld, not shared: the preview app
	// runs PR code, including boot-time migrators, against whatever it
	// mounts. A native production bucket the base doesn't shadow with its
	// own clone is mounted through its read-only user (BLOB-2). Fail closed
	// when the addon set can't be read.
	unclonedProd, readOnly, err := d.unclonedProductionConns(ctx, ns, proj.Name, connSwap)
	if err != nil {
		d.notifyPreviewRefused(proj.Name, short, t, err)
		return nil, nil, reportedError{fmt.Errorf("preview addon isolation for %s: %w", t, err)}
	}
	for k, v := range readOnly {
		if _, ok := connSwap[k]; !ok {
			connSwap[k] = v
		}
	}
	for _, c := range baseWithheld {
		unclonedProd[c] = true
	}
	return connSwap, unclonedProd, nil
}

func previewEnvOverrides(baseEnvOverrides []string, mergedEnvVars []kube.KusoEnvVar) []string {
	// Mark every literal envVar on the preview as a deliberate per-env
	// override. A preview env's literals are per-PR snapshot values:
	// host-rewritten URLs (rewriteEnvVarValues above), PG-clone secret
	// swaps, and per-service previewEnvVars. They differ from the parent
	// service on purpose and MUST survive a later service-level
	// propagation — extractEnvOnlyOverrides only preserves names listed
	// in spec.EnvOverrides. Without this, the next `kuso env set` on the
	// service would re-stamp production values onto the preview (Bug 5:
	// preview page would call the production API). secretKeyRef entries
	// are skipped — those resolve via envFromSecrets, not the literal
	// override path. Union with the base env's overrides so an inherited
	// pin isn't lost.
	previewOverrides := append([]string(nil), baseEnvOverrides...)
	for _, e := range mergedEnvVars {
		if e.Value == "" || e.ValueFrom != nil { // secretKeyRef — not a literal override
			continue
		}
		if !slices.Contains(previewOverrides, e.Name) {
			previewOverrides = append(previewOverrides, e.Name)
		}
	}
	return previewOverrides
}

// startPreviewBuild builds the head commit unless it is already built or
// building, and returns the build whose image the preview runs.
func (d *Dispatcher) startPreviewBuild(ctx context.Context, ns string, proj *kube.KusoProject, serviceFQN, short, envName string, parentSvc *kube.KusoService, t previewTarget, pr *PullRequestEvent) (*kube.KusoBuild, error) {
	// A runtime=worker service with FromService has no build of its own; it
	// runs the source service's image.
	buildService := short
	if parentSvc != nil && parentSvc.Spec.FromService != "" {
		buildService = parentSvc.Spec.FromService
	}
	prior, buildErr := d.priorBuildsForSHA(ctx, ns, proj.Name, buildService, pr.HeadSHA, envName, buildService != short, pr.Number)
	var seedBuild *kube.KusoBuild
	if d.Builds != nil && buildErr == nil && prior.succeeded == nil && !prior.inFlight {
		if b, err := d.Builds.Create(ctx, proj.Name, short, builds.CreateBuildRequest{
			// The SHA-keyed build ended without an image (cancelled by a
			// close, or failed): a reopen or redelivery rebuilds the commit
			// under its own name instead of colliding with the dead one.
			Retry:           prior.endedWithoutImage,
			Branch:          pr.HeadRef,
			Ref:             pr.HeadSHA,
			TriggeredBy:     "webhook",
			TriggeredByUser: pr.Author,
			CommitMessage:   t.commitMessage(pr.Title),
			// SECURITY (HIGH-2): mark this as a preview build so builds.Create
			// resolves build-time env from THIS preview env's isolated vars
			// (per-PR clone DB creds, subscription-filtered) instead of the
			// parent service's production secrets. envName == the preview
			// KusoEnvironment CR created/updated above.
			PreviewEnv: envName,
			// A deploy-hook branch push names its SHA in the payload; the
			// clone step refuses one that isn't on the branch.
			TrackedBranchOnly: pr.shaOnBranch,
		}); err == nil {
			seedBuild = b
		} else {
			if errors.Is(err, builds.ErrConflict) {
				d.Logger.Debug("preview build trigger deduped (already in flight)",
					"service", serviceFQN, "pr", pr.Number)
			} else {
				d.Logger.Warn("preview build trigger", "service", serviceFQN, "pr", pr.Number, "err", err)
				if permanentBuildError(err) {
					d.notifyBuildRefused(proj.Name, short, "the preview for "+t.String(), err)
				} else {
					buildErr = fmt.Errorf("build: %w", err)
				}
			}
		}
	}
	// Self-heal the close→reopen case: the env CR was recreated empty, but
	// the build is terminal (done=true) so the poller never re-promotes its
	// image to the new env → InvalidImageName. If a succeeded build for
	// this service+SHA already exists, stamp its image straight onto the
	// freshly-created env. No-op on a genuine first open (no prior build) —
	// the trigger above builds + promotes normally.
	if prior.succeeded != nil {
		buildErr = d.stampExistingBuildImage(ctx, ns, prior.succeeded, envName)
		seedBuild = prior.succeeded
	}
	return seedBuild, buildErr
}

// notifyBumpMerged reports a merged dependency bump PR, once per project
// that has a service on the repo however often the close is delivered.
func (d *Dispatcher) notifyBumpMerged(ctx context.Context, project string, pr *PullRequestEvent) {
	if d.Notifier == nil {
		return
	}
	if d.DB != nil {
		seen, err := d.DB.SeenGithubDelivery(ctx, "bump-merged:"+project+":"+prKey(pr.RepoID, pr.Number), string(notify.EventDepsMerged), 0)
		if err != nil {
			d.Logger.Warn("dedup merged bump card", "project", project, "pr", pr.Number, "err", err)
		} else if seen {
			return
		}
	}
	link, links := targetOf(pr).cardLinks(project, "")
	d.Notifier.Emit(builds.EventEnvelope{
		URL:      link,
		Links:    links,
		Type:     string(notify.EventDepsMerged),
		Title:    fmt.Sprintf("Dependency bump merged: %s#%d", pr.Repo, pr.Number),
		Body:     pr.Title,
		Project:  project,
		Severity: "info",
	})
}

// notifyPreviewRefused reports a preview that was not deployed so the
// failure is visible outside the server log.
func (d *Dispatcher) notifyPreviewRefused(project, service string, t previewTarget, cause error) {
	if d.Notifier == nil {
		return
	}
	scope := project
	if service != "" {
		scope += "/" + service
	}
	link, links := t.cardLinks(project, service)
	d.Notifier.Emit(builds.EventEnvelope{
		URL:      link,
		Links:    links,
		Type:     "build.failed",
		Title:    fmt.Sprintf("Preview for %s not deployed: %s", t, scope),
		Body:     fmt.Sprintf("The preview was not started (it never falls back to production's data): %v", cause),
		Project:  project,
		Service:  service,
		Env:      t.scope(),
		Severity: "error",
	})
}

// notifyPreviewWithheld reports a preview that was deployed without some of
// production's addon conns (no per-PR clone of them exists) or without keys
// whose staging value is production's value.
func (d *Dispatcher) notifyPreviewWithheld(project, service string, t previewTarget, conns, keys []string) {
	if d.Notifier == nil {
		return
	}
	var parts []string
	if len(conns) > 0 {
		parts = append(parts, fmt.Sprintf("These production addon connections were not mounted because previews only get per-PR clones "+
			"(postgres/redis), staging's own addons, read-only native s3 or mailpit: %s.", strings.Join(conns, ", ")))
	}
	if len(keys) > 0 {
		parts = append(parts, fmt.Sprintf("These keys were not copied because the staging value is identical to production's: %s. "+
			"Give staging its own value (kuso env set on the staging env) or list the key in the service's previewEnvVars.", strings.Join(keys, ", ")))
	}
	link, links := t.cardLinks(project, service)
	d.Notifier.Emit(builds.EventEnvelope{
		URL:      link,
		Links:    links,
		Type:     "build.failed",
		Title:    fmt.Sprintf("Preview for %s deployed without some production config: %s/%s", t, project, service),
		Body:     strings.Join(parts, " ") + " The preview may fail where it needs them.",
		Project:  project,
		Service:  service,
		Env:      t.scope(),
		Severity: "warn",
	})
}

// unclonedProductionConns returns the project-level addon conns that must
// not reach a preview (every addon kind not shared with previews by design,
// minus the ones the per-PR clone map redirects), and the read-only Secret
// each shared native bucket's conn is swapped to.
func (d *Dispatcher) unclonedProductionConns(ctx context.Context, ns, project string, cloneByOrigin map[string]string) (map[string]bool, map[string]string, error) {
	all, err := d.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, nil, fmt.Errorf("list addons: %w", err)
	}
	out := map[string]bool{}
	readOnly := map[string]string{}
	for i := range all {
		a := &all[i]
		if a.Labels[kube.LabelEnv] != "" {
			continue
		}
		conn := addons.ConnSecretName(a.Name)
		if ro := addons.PreviewReadOnlyConn(a); ro != "" {
			readOnly[conn] = ro
		}
		if addons.SharedWithPreviews(a) {
			continue
		}
		if _, cloned := cloneByOrigin[conn]; !cloned {
			out[conn] = true
		}
	}
	return out, readOnly, nil
}

// previewAuthSecret is the htpasswd Secret every preview of the project
// sits behind, "" when previews are public.
func previewAuthSecret(proj *kube.KusoProject) string {
	if proj.Spec.Previews == nil {
		return ""
	}
	return proj.Spec.Previews.BasicAuthSecret
}

// livePreviewAuth is previewAuthSecret as it is now. The project an event
// handler holds can be minutes old by the time it writes a preview.
func (d *Dispatcher) livePreviewAuth(ctx context.Context, project string) (string, error) {
	proj, err := d.Kube.GetKusoProject(ctx, d.Namespace, project)
	if err != nil {
		return "", fmt.Errorf("read the project's preview password: %w", err)
	}
	return previewAuthSecret(proj), nil
}

func setPreviewAuth(spec *kube.KusoEnvironmentSpec, secret, marker string) error {
	spec.BasicAuthSecret = secret
	if secret == "" {
		spec.BasicAuthMarker = ""
		return nil
	}
	if marker == "" {
		var err error
		if marker, err = kube.NewIngressAuthMarker(); err != nil {
			return fmt.Errorf("preview password: %w", err)
		}
	}
	spec.BasicAuthMarker = marker
	return nil
}

// settlePreviewAuth covers a password set or cleared between the read and the
// write above: its own pass over the previews may have run before this one
// existed.
func (d *Dispatcher) settlePreviewAuth(ctx context.Context, ns, project, envName string) error {
	_, err := d.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, envName, func(e *kube.KusoEnvironment) error {
		secret, err := d.livePreviewAuth(ctx, project)
		if err != nil || secret == e.Spec.BasicAuthSecret {
			return err
		}
		return setPreviewAuth(&e.Spec, secret, e.Spec.BasicAuthMarker)
	})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("preview password: %w", err)
	}
	return nil
}

// previewEnvVarOptIn reports whether the service's previews.previewEnvVars
// deliberately names this var as a secretKeyRef into secret: the only way
// an external addon's conn reaches a preview.
func previewEnvVarOptIn(optIn []kube.KusoEnvVar, name, secret string) bool {
	return slices.ContainsFunc(optIn, func(v kube.KusoEnvVar) bool {
		ref, _ := v.ValueFrom["secretKeyRef"].(map[string]any)
		n, _ := ref["name"].(string)
		return v.Name == name && n == secret
	})
}

// previewBuildImage returns the image tag the preview build will
// produce. Mirrors the convention in services_ops / builds:
//
//	kuso-registry.kuso.svc.cluster.local:5000/<project>/<service>:<sha12>
//
// The 12-char SHA prefix is what builds.ImageTag returns for a SHA-
// shaped ref. We can't call builds.ImageTag directly without an
// import cycle, so the function lives here as a one-liner mirror.
// previewSeedImage prefers the image the preview's own build records:
// preview builds carry an identity-qualified (and sometimes uniquified)
// tag, so the bare-SHA convention below only holds for legacy builds.
func previewSeedImage(b *kube.KusoBuild, project, service, sha string) string {
	if b != nil && b.Spec.Image.Repository != "" && b.Spec.Image.Tag != "" {
		return b.Spec.Image.Repository + ":" + b.Spec.Image.Tag
	}
	return previewBuildImage(project, service, sha)
}

func previewBuildImage(project, service, sha string) string {
	tag := sha
	if len(sha) >= 12 {
		tag = sha[:12]
	}
	return fmt.Sprintf("kuso-registry.kuso.svc.cluster.local:5000/%s/%s:%s", project, service, tag)
}

// envVarsForSeed converts the merged baseEnv + previewEnvVars list
// (kube.KusoEnvVar shape, with map[string]any ValueFrom) into the
// preview_seed.envVar shape used to render a corev1.Container env.
// Drops entries that have neither a literal Value nor a recognisable
// secretKeyRef — the seed Job can't use them anyway.
func envVarsForSeed(in []kube.KusoEnvVar) []envVar {
	out := make([]envVar, 0, len(in))
	for _, e := range in {
		if e.Value != "" {
			out = append(out, envVar{name: e.Name, value: e.Value})
			continue
		}
		if e.ValueFrom == nil {
			continue
		}
		ref, ok := e.ValueFrom["secretKeyRef"].(map[string]any)
		if !ok {
			continue
		}
		sn, _ := ref["name"].(string)
		k, _ := ref["key"].(string)
		if sn == "" || k == "" {
			continue
		}
		out = append(out, envVar{name: e.Name, secretRef: &envVarSecretRef{secretName: sn, key: k}})
	}
	return out
}

// isPreviewOf reports whether e, found under a preview's derived name, is
// that service's preview rather than a named env sharing the name.
func isPreviewOf(e *kube.KusoEnvironment, project, serviceFQN string) bool {
	short := strings.TrimPrefix(serviceFQN, project+"-")
	return e.Spec.Project == project && e.Spec.Kind == "preview" &&
		(e.Spec.Service == serviceFQN || e.Spec.Service == short)
}

func (d *Dispatcher) deletePreviewEnv(ctx context.Context, project, serviceFQN string, prNumber int) error {
	envName := fmt.Sprintf("%s-pr-%d", serviceFQN, prNumber)
	if e, err := d.Kube.GetKusoEnvironment(ctx, d.nsFor(ctx, project), envName); err == nil && !isPreviewOf(e, project, serviceFQN) {
		return nil
	} else if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("get preview env %s: %w", envName, err)
	}
	if err := d.Kube.DeleteKusoEnvironment(ctx, d.nsFor(ctx, project), envName); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete preview env %s: %w", envName, err)
	}
	// Clean up the per-env secret if the user set any vars on the
	// preview. The helm-operator finalizer tears down the helm release
	// (pods, deployment, ingress) but not the underlying Secret CR — so
	// without this, every closed PR leaves an orphan
	// <project>-<service>-pr-N-secrets behind. Best-effort: a missing
	// dep or a Kubernetes error here shouldn't block the dispatcher's
	// success path, since the env CR delete already succeeded.
	if d.Secrets != nil {
		short := strings.TrimPrefix(serviceFQN, project+"-")
		if short == "" {
			short = serviceFQN
		}
		envShort := fmt.Sprintf("pr-%d", prNumber)
		if err := d.Secrets.DeleteForEnv(ctx, project, short, envShort); err != nil {
			d.Logger.Warn("preview secret cleanup", "env", envName, "err", err)
		}
	}
	// Reclaim the cert-manager TLS Secrets for this preview. The Ingress
	// only carries the cluster-issuer annotation, so cert-manager (not
	// helm) mints the "<env>-tls" / "<env>-tls-extra-<host>" Secrets.
	// They aren't part of the helm release, and the populated Secret has
	// no ownerReference, so neither the uninstall nor the GC removes
	// them — every closed PR leaked one forever. projects.DeleteEnvironment
	// already does this for named envs; previews go through this path
	// instead, so the same reclaim has to happen here.
	if d.Kube != nil && d.Kube.Clientset != nil {
		ns := d.nsFor(ctx, project)
		// Service-volume PVCs carry helm.sh/resource-policy=keep, and the
		// preview env name is deterministic, so a leftover
		// <svc>-pr-N-<vol> would be mounted verbatim by the next PR #N.
		// Same selector projects.deleteEnvironment uses (the github
		// package can't import projects without a cycle).
		volSel := "app.kubernetes.io/instance=" + envName + ",kuso.sislelabs.com/volume"
		if pvcs, lerr := d.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{LabelSelector: volSel}); lerr != nil {
			d.Logger.Warn("preview volume PVC list failed; volumes may be orphaned", "env", envName, "err", lerr)
		} else {
			for i := range pvcs.Items {
				if derr := d.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Delete(ctx, pvcs.Items[i].Name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
					d.Logger.Warn("preview volume PVC delete failed", "env", envName, "pvc", pvcs.Items[i].Name, "err", derr)
				}
			}
		}
		_ = d.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, envName+"-tls", metav1.DeleteOptions{})
		prefix := envName + "-tls-extra-"
		if secs, lerr := d.Kube.SecretsMeta(ctx, ns); lerr == nil {
			for _, sec := range secs {
				if strings.HasPrefix(sec.Name, prefix) {
					_ = d.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, sec.Name, metav1.DeleteOptions{})
				}
			}
		}
	}
	d.Logger.Info("PR preview env deleted", "env", envName, "pr", prNumber)
	return nil
}

// previewTeardownWait bounds how long a PR reopen waits for the previous
// close's env + clone deletions to finish. Vars so tests can shrink them.
var (
	previewTeardownWait = 90 * time.Second
	previewTeardownPoll = 2 * time.Second
)

// awaitPreviewTeardown blocks until neither the preview env nor any of the
// PR's addon clones is terminating, or errors once previewTeardownWait
// passes.
func (d *Dispatcher) awaitPreviewTeardown(ctx context.Context, ns, project, envName string, t previewTarget) error {
	deadline := time.Now().Add(previewTeardownWait)
	for {
		what, err := d.previewTerminating(ctx, ns, project, envName, t)
		if err != nil {
			return err
		}
		if what == "" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s still terminating after %s; the next push recreates the preview", what, previewTeardownWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(previewTeardownPoll):
		}
	}
}

func (d *Dispatcher) previewTerminating(ctx context.Context, ns, project, envName string, t previewTarget) (string, error) {
	env, err := d.Kube.GetKusoEnvironment(ctx, ns, envName)
	if err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("get existing env: %w", err)
	}
	if err == nil && env.DeletionTimestamp != nil {
		return "preview env " + envName, nil
	}
	if d.PreviewDB == nil {
		return "", nil
	}
	clones, err := d.Kube.ListKusoAddonsByLabels(ctx, ns, t.cloneSelector(project))
	if err != nil {
		return "", fmt.Errorf("list preview addon clones: %w", err)
	}
	for i := range clones {
		if clones[i].DeletionTimestamp != nil {
			return "preview addon " + clones[i].Name, nil
		}
	}
	return "", nil
}

// repoMatches checks if the configured repo URL points at the same
// owner/name on github.com as the GitHub event's full_name. We tolerate
// ".git" suffixes and case differences, but not another host:
// https://attacker.example/acme/web is not acme/web (SEC-1).
func repoMatches(configuredURL, fullName string) bool {
	if configuredURL == "" || fullName == "" {
		return false
	}
	return kube.RepoIdentity(configuredURL) == "github.com/"+strings.ToLower(fullName)
}

// extractMergedPR digs the PR number out of a merge commit message.
// GitHub uses two formats:
//
//	"Merge pull request #42 from owner/branch\n\n…"     (merge commit)
//	"Title of the PR (#42)\n\n…"                         (squash)
//
// Returns 0 when no PR number is found (e.g. a direct push to main).
// firstLine returns just the first newline-delimited line of a commit
// message. The deployments tab UI surfaces this in a single row so a
// multi-paragraph body would push the layout. The full message lives
// on the build CR annotation if a future drill-down wants it.
func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

func extractMergedPR(message string) int {
	if message == "" {
		return 0
	}
	// First line only — bodies can include #-references that aren't
	// the PR number.
	first := message
	if i := strings.IndexByte(message, '\n'); i >= 0 {
		first = message[:i]
	}
	if m := mergeCommitRE.FindStringSubmatch(first); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	if m := squashCommitRE.FindStringSubmatch(first); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

var (
	mergeCommitRE  = regexp.MustCompile(`^Merge pull request #(\d+)\b`)
	squashCommitRE = regexp.MustCompile(`\(#(\d+)\)\s*$`)
)

// priorBuilds summarises the builds that already exist for one service+SHA
// that could serve a given preview env.
type priorBuilds struct {
	succeeded         *kube.KusoBuild // newest succeeded build with an image
	inFlight          bool            // a build is still queued or running
	endedWithoutImage bool            // a build reached failed/cancelled
}

// priorBuildsForSHA looks up the builds of service at sha that were made
// for envName. Only builds marked for this preview count: an unmarked push
// build of the same commit baked a persistent env's build-time vars and
// never promotes into a preview env, so treating it as in-flight or
// reusable leaves the preview on a stale or wrong image. For a fromService
// worker (viaSource) the source service's preview build for the same PR is
// the one that promotes into the worker's preview.
func (d *Dispatcher) priorBuildsForSHA(ctx context.Context, ns, project, service, sha, envName string, viaSource bool, prNumber int) (priorBuilds, error) {
	var out priorBuilds
	if sha == "" {
		return out, nil
	}
	list, err := d.Kube.ListKusoBuildsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return out, fmt.Errorf("list builds: %w", err)
	}
	fqn := project + "-" + service
	pr := strconv.Itoa(prNumber)
	for i := range list {
		b := &list[i]
		if b.Spec.Service != fqn || b.Spec.Ref != sha || b.Spec.DryRun {
			continue
		}
		target := b.Annotations[builds.AnnPreviewEnv]
		if target == "" || (target != envName && !(viaSource && b.Annotations[builds.AnnPreviewPR] == pr)) {
			continue
		}
		if b.Labels[builds.LabelBuildState] != "done" && !b.Spec.Done {
			out.inFlight = true
			continue
		}
		if b.Annotations[builds.AnnBuildPhase] != "succeeded" || b.Spec.Image == nil {
			out.endedWithoutImage = true
			continue
		}
		if out.succeeded == nil || b.CreationTimestamp.After(out.succeeded.CreationTimestamp.Time) {
			out.succeeded = b
		}
	}
	return out, nil
}

// stampExistingBuildImage patches a succeeded build's image onto a
// (possibly recreated) preview env. Covers PR close→reopen: the env CR is
// recreated with an empty image, but the build is terminal (done=true) and
// the poller never re-promotes a finished build to an env that appeared
// after it completed. For a runtime=worker service (FromService set) the
// caller passes the source service's build, mirroring what
// promoteToFromServiceConsumers would have done.
func (d *Dispatcher) stampExistingBuildImage(ctx context.Context, ns string, b *kube.KusoBuild, envName string) error {
	buildName := b.Name
	patch := fmt.Sprintf(
		`{"spec":{"image":{"repository":%q,"tag":%q,"pullPolicy":"IfNotPresent"}}}`,
		b.Spec.Image.Repository, b.Spec.Image.Tag,
	)
	if _, err := d.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
		Patch(ctx, envName, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("put build %s on %s: %w", buildName, envName, err)
		}
		return nil
	}
	d.Logger.Info("preview env image stamped from existing succeeded build",
		"env", envName, "build", buildName, "tag", b.Spec.Image.Tag)
	return nil
}

// previewSubscribedAddons returns the parent service's SubscribedAddons
// (nil = legacy mount-all). Read from the service CR so the preview env
// inherits the same addon-subscription gate the production env applies.
func previewSubscribedAddons(ctx context.Context, d *Dispatcher, ns, serviceFQN string) []string {
	svc, err := d.Kube.GetKusoService(ctx, ns, serviceFQN)
	if err != nil || svc == nil {
		return nil
	}
	return svc.Spec.SubscribedAddons
}

// filterConnsBySubscription mirrors projects.filterEnvFromForSubscription
// (and addons.filterAddonConnsBySubscription) — duplicated here because the
// github package can't import internal/projects without a cycle (see the
// comment on this file's package). Keeps preview envFromSecrets gated by
// the parent service's addon subscription so a frontend preview (subscribes
// to no addons) doesn't blanket-mount db/redis/nats conns. Non-addon names
// (per-env / shared secrets) pass through unchanged. Keep in sync with the
// other two copies.
func filterConnsBySubscription(envFromSecrets, subscribedAddons, projectAddonConns []string, project string) []string {
	allow := make(map[string]bool, len(subscribedAddons))
	for _, name := range subscribedAddons {
		allow[name+"-conn"] = true
		if project != "" {
			allow[project+"-"+name+"-conn"] = true
		}
	}
	projectAddonSet := make(map[string]bool, len(projectAddonConns))
	for _, name := range projectAddonConns {
		projectAddonSet[name] = true
	}
	out := make([]string, 0, len(envFromSecrets))
	for _, sec := range envFromSecrets {
		if !projectAddonSet[sec] {
			out = append(out, sec) // non-addon secret — always keep
			continue
		}
		if allow[sec] {
			out = append(out, sec)
		}
	}
	return out
}

// scrubPreviewEnvFrom enforces a preview env's mount isolation on an
// envFromSecrets list from any source: a fresh build, the base env's copy,
// or the existing preview CR carried across a resync.
//   - Project addon conns the service doesn't subscribe to are dropped, and
//     so are clones of them.
//   - A source addon conn that has a per-PR clone is REPLACED by the clone,
//     never mounted next to it. envFrom is last-wins per key, so a key only
//     the source carries (POOLER_URL, DIRECT_URL) would reach the preview.
//   - The project- and instance-shared Secrets are never mounted whole
//     (ISO-2).
//   - The service secret (<project>-<service>-secrets, the `kuso env set`
//     values production mounts) and production's per-env Secret never
//     reach a preview: they hold live payment keys, admin tokens and
//     external DSNs. A base env can carry the first, so it arrives through
//     the copied list unless removed here.
func scrubPreviewEnvFrom(in []string, project, service string, projectAddonConns, subscribedAddons []string, cloneByOrigin map[string]string) []string {
	prodOnly := []string{kube.ServiceSecretName(project, service), kube.EnvSecretName(project, service, "production")}
	out := slices.DeleteFunc(append([]string(nil), in...), func(s string) bool { return slices.Contains(prodOnly, s) })
	if subscribedAddons != nil {
		kept := filterConnsBySubscription(projectAddonConns, subscribedAddons, projectAddonConns, project)
		unsubscribedClone := map[string]bool{}
		for origin, clone := range cloneByOrigin {
			if slices.Contains(projectAddonConns, origin) && !slices.Contains(kept, origin) {
				unsubscribedClone[clone] = true
			}
		}
		out = filterConnsBySubscription(out, subscribedAddons, projectAddonConns, project)
		out = slices.DeleteFunc(out, func(s string) bool { return unsubscribedClone[s] })
	}
	out = swapPGCloneSecrets(out, cloneByOrigin)
	out = addons.ScrubPreviewSharedMounts(out, project)
	return dedupePreserveOrder(out)
}

// dropSecretKeyRefsTo removes every env var whose secretKeyRef reads from
// secretName.
func dropSecretKeyRefsTo(vars []kube.KusoEnvVar, secretName string) []kube.KusoEnvVar {
	return slices.DeleteFunc(slices.Clone(vars), func(v kube.KusoEnvVar) bool {
		ref, ok := v.ValueFrom["secretKeyRef"].(map[string]any)
		if !ok {
			return false
		}
		name, _ := ref["name"].(string)
		return name == secretName
	})
}

// swapPGCloneSecrets replaces every "<source>-conn" entry whose
// matching "<source>-pr-<N>-conn" exists in cloneSecrets. Source
// secrets without a clone (Redis etc.) are kept verbatim. The
// result preserves the source ordering of envFromSecrets.
func swapPGCloneSecrets(source []string, m map[string]string) []string {
	if len(m) == 0 {
		return source
	}
	out := make([]string, len(source))
	for i, s := range source {
		if clone, ok := m[s]; ok {
			out[i] = clone
		} else {
			out[i] = s
		}
	}
	return out
}

// unclonedAddonConnRefs returns "NAME->secret" for every envVar whose
// secretKeyRef still targets a PROJECT-level addon-conn Secret after the
// clone swap has run. Such a var resolves to the project's shared
// (production) datastore inside a preview pod.
//
// projectAddonConns is the set of project-level addon-conn Secret names;
// cloneByOrigin is the successful swap map. A ref into projectAddonConns
// that is not a swap KEY is one the swap could not redirect.
func unclonedAddonConnRefs(vars []kube.KusoEnvVar, projectAddonConns []string, cloneByOrigin map[string]string) []string {
	isProjectConn := make(map[string]bool, len(projectAddonConns))
	for _, n := range projectAddonConns {
		isProjectConn[n] = true
	}
	var out []string
	for _, v := range vars {
		ref, ok := v.ValueFrom["secretKeyRef"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := ref["name"].(string)
		if !isProjectConn[name] {
			continue
		}
		if _, swapped := cloneByOrigin[name]; swapped {
			continue // this one WAS redirected to the clone
		}
		out = append(out, v.Name+"->"+name)
	}
	return out
}

// swapPGCloneSecretRefsInEnvVars repoints any envVar whose
// valueFrom.secretKeyRef.name targets a source addon-conn Secret to the
// per-PR clone. This is the envVar analogue of swapPGCloneSecrets (which
// only handles the envFromSecrets list) — without it a preview's
// DATABASE_READ_URL (an explicit secretKeyRef to <db>-conn) kept reading
// from the SOURCE/prod DB while DATABASE_URL pointed at the clone.
func swapPGCloneSecretRefsInEnvVars(vars []kube.KusoEnvVar, cloneByOrigin map[string]string) []kube.KusoEnvVar {
	if len(cloneByOrigin) == 0 || len(vars) == 0 {
		return vars
	}
	out := make([]kube.KusoEnvVar, len(vars))
	for i, v := range vars {
		out[i] = v
		ref, ok := v.ValueFrom["secretKeyRef"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := ref["name"].(string)
		clone, hit := cloneByOrigin[name]
		if !hit {
			continue
		}
		// Deep-copy the valueFrom so we don't mutate the shared baseEnv
		// map; rewrite just the secret name.
		newRef := map[string]any{}
		for k, val := range ref {
			newRef[k] = val
		}
		newRef["name"] = clone
		newVF := map[string]any{}
		for k, val := range v.ValueFrom {
			newVF[k] = val
		}
		newVF["secretKeyRef"] = newRef
		out[i].ValueFrom = newVF
	}
	return out
}

// mergePreviewEnvVars overlays per-service preview overrides on top of
// the baseEnv-inherited envVars list. By name: an entry in overrides
// with the same Name as one in base replaces the base entry; net-new
// entries in overrides are appended. Empty overrides = base verbatim;
// nil base + non-empty overrides = overrides verbatim. Stable order
// matters for downstream propagation comparisons (extractEnvOnlyOverrides
// in projects.shared_env_keys does name-equality, so we preserve the
// base-then-overrides ordering instead of sorting).
func mergePreviewEnvVars(base, overrides []kube.KusoEnvVar) []kube.KusoEnvVar {
	if len(overrides) == 0 {
		return base
	}
	overrideByName := make(map[string]kube.KusoEnvVar, len(overrides))
	for _, e := range overrides {
		overrideByName[e.Name] = e
	}
	seen := make(map[string]bool, len(base)+len(overrides))
	out := make([]kube.KusoEnvVar, 0, len(base)+len(overrides))
	for _, e := range base {
		if rep, ok := overrideByName[e.Name]; ok {
			out = append(out, rep)
			seen[e.Name] = true
			continue
		}
		out = append(out, e)
		seen[e.Name] = true
	}
	for _, e := range overrides {
		if !seen[e.Name] {
			out = append(out, e)
		}
	}
	return out
}

// ensureReviewerSurface makes sure the PR has an open PreviewReview row, and
// posts the magic-link reviewer URL as a PR comment when the row is new. Best-effort: any failure logs but doesn't
// propagate — the preview env is already up and serving, the
// missing reviewer URL is a UX regression not a correctness one.
//
// reviewerEmail picking order: PR label `reviewer:<email>` → project
// defaultReviewerEmail → "" (no email sent; URL still posted as PR
// comment so authors with repo access can copy + send it manually).
func (d *Dispatcher) ensureReviewerSurface(ctx context.Context, proj *kube.KusoProject, pr *PullRequestEvent) {
	if d.DB == nil || d.ReviewBaseURL == "" {
		return
	}
	reviewerEmail := ""
	for _, lbl := range pr.Labels {
		if strings.HasPrefix(lbl, "reviewer:") {
			reviewerEmail = strings.TrimSpace(strings.TrimPrefix(lbl, "reviewer:"))
			break
		}
	}
	if reviewerEmail == "" && proj.Spec.Previews != nil {
		reviewerEmail = proj.Spec.Previews.DefaultReviewerEmail
	}
	row, created, err := d.DB.CreatePreviewReview(ctx, db.PreviewReview{
		Project:       proj.Name,
		Repo:          pr.RepoID,
		PRNumber:      pr.Number,
		PRTitle:       pr.Title,
		PRBody:        pr.Body,
		PRAuthor:      pr.Author,
		BaseRef:       pr.BaseRef,
		HeadRef:       pr.HeadRef,
		ReviewerEmail: reviewerEmail,
	})
	if err != nil {
		d.Logger.Warn("preview review row", "project", proj.Name, "pr", pr.Number, "err", err)
		return
	}
	if !created {
		return // its link is in the conversation already
	}
	// Hash-form URL (kuso/web ships under output:export which can't
	// pre-render dynamic [param] routes). The reviewer page reads the
	// hash client-side and fetches /api/reviews/<token>.
	reviewURL := strings.TrimRight(d.ReviewBaseURL, "/") + "#" + row.Token
	decisionGoesTo := "The decision goes to the project's notifications."
	if d.reviewForge(proj, pr.RepoID, pr.Number) != nil {
		decisionGoesTo = "The decision posts back to this PR."
	}
	body := fmt.Sprintf(`🔍 **Preview ready for review**

Reviewer URL (share with the client): %s

This link lets the reviewer open the preview, leave a comment, and approve / request changes / deny without a kuso account. %s

_Auto-generated by kuso %s preview reviewer._`, reviewURL, decisionGoesTo, version.Version())
	if err := d.forgeFor(proj, pr).PostComment(ctx, body); err != nil {
		d.Logger.Warn("preview review: PR comment",
			"project", proj.Name, "pr", pr.Number, "err", err)
	}
}

// closeReviewerSurface stamps closedAt on the PreviewReview row so
// it drops out of the active-reviews list. Called from the PR-close
// branch. Doesn't delete — the row stays as audit history.
func (d *Dispatcher) closeReviewerSurface(ctx context.Context, project, repo string, prNumber int) {
	if d.DB == nil {
		return
	}
	if err := d.DB.ClosePreviewReview(ctx, project, repo, prNumber); err != nil {
		d.Logger.Warn("preview review close", "project", project, "pr", prNumber, "err", err)
	}
}

// ---- preview URL rewriting (v0.17.4) ------------------------------------

// buildPreviewHostRewrite walks every service in the project and
// builds a {production-host → preview-host} substitution map.
// Production hosts come from two sources, both pulled off the
// KusoService spec — no service-name guessing:
//
//  1. spec.domains[].host — every user-configured custom domain
//     (apex like "tickero.bg" or subdomain like "api.tickero.bg")
//  2. The auto-domain "<short>.<baseDomain>" — the kuso-stamped
//     production host for services without a custom domain
//
// Each production host maps to the preview's own auto-domain
// "<short>-pr-<N>.<baseDomain>". The apex case (frontend using
// "tickero.bg" with no subdomain) is handled by the custom-domain
// branch — that service has the apex on spec.domains and its
// preview's host comes through naturally. No hardcoded "frontend"
// / "web" / "www" assumption needed.
func (d *Dispatcher) buildPreviewHostRewrite(ctx context.Context, proj *kube.KusoProject, t previewTarget, baseDomain string, previewed map[string]bool) map[string]string {
	out := map[string]string{}
	if d.Kube == nil {
		return out
	}
	ns := d.nsFor(ctx, proj.Name)
	services, err := d.listProjectServices(ctx, proj.Name)
	if err != nil {
		return out
	}
	prefix := proj.Name + "-"
	// Previews inherit from a staging env, so staging's hosts must map to
	// the preview too: an env-group clone's hosts and in-cluster names go
	// to its source service's preview, and so does every non-preview env's
	// public host.
	targetByFQN := map[string]string{}
	for i := range services {
		u := &services[i]
		fqn := u.GetName()
		short := strings.TrimPrefix(fqn, prefix)
		if short == "" {
			short = fqn
		}
		target := short
		if src := u.GetAnnotations()["kuso.sislelabs.com/env-group-source-service"]; isEnvGroupCloneService(u) && src != "" {
			target = strings.TrimPrefix(src, prefix)
			if previewed != nil && !previewed[target] {
				continue
			}
			previewSvc := prefix + target + "-" + t.suffix()
			for _, suf := range []string{fmt.Sprintf(".%s.svc.cluster.local", ns), fmt.Sprintf(".%s.svc", ns), ""} {
				out[fqn+"-production"+suf] = previewSvc + suf
				out[fqn+suf] = previewSvc + suf
			}
			targetByFQN[fqn] = target
			continue
		}
		if previewed != nil && !previewed[target] {
			continue
		}
		targetByFQN[fqn] = target
		var customDomains []string
		if domains, found, _ := unstructured.NestedSlice(u.Object, "spec", "domains"); found {
			for _, dRaw := range domains {
				if dm, ok := dRaw.(map[string]any); ok {
					if host, _ := dm["host"].(string); host != "" {
						customDomains = append(customDomains, host)
					}
				}
			}
		}
		for from, to := range previewRewriteEntries(proj.Name, short, t, ns, baseDomain, customDomains) {
			out[from] = to
		}
	}
	if envs, err := d.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: proj.Name}); err == nil {
		for i := range envs {
			e := &envs[i]
			target, ok := targetByFQN[e.Spec.Service]
			if !ok || e.Spec.Host == "" || addons.IsPreviewEnv(e) {
				continue
			}
			if _, set := out[e.Spec.Host]; !set {
				out[e.Spec.Host] = t.host(target, baseDomain)
			}
		}
	}
	return out
}

// previewRewriteEntries builds the prod-host → preview-host rewrite map for one
// service. Covers both the PUBLIC hosts (so the browser hits the preview) AND
// the IN-CLUSTER service DNS (so a server-side fetch — e.g. a Next.js SSR
// reading API_URL=http://<proj>-<svc>-production.<ns>.svc.cluster.local — hits
// the preview's OWN API instead of production). Without the in-cluster
// rewrite, a preview frontend SSRs production data while only its browser-side
// NEXT_PUBLIC_* points at the PR; that was the "preview shows no prices" bug.
//
// The boundary-aware matcher (rewriteHostInValue) requires each key to be a
// full host token, so we enumerate the concrete in-cluster DNS forms a
// service-to-service URL can take rather than matching a bare prefix.
func previewRewriteEntries(project, short string, t previewTarget, ns, baseDomain string, customDomains []string) map[string]string {
	out := map[string]string{}
	previewHost := t.host(short, baseDomain)
	out[fmt.Sprintf("%s.%s", short, baseDomain)] = previewHost
	for _, host := range customDomains {
		out[host] = previewHost
	}

	// In-cluster service DNS. The env Service name == the env CR name,
	// "<project>-<service>-<envname>" (e.g. tickero-api-production). A
	// preview that references any sibling env's in-cluster API should be
	// redirected to its own pr-N service. Enumerate the DNS suffixes kube
	// resolves (FQDN, .svc, bare) for the common non-preview env names plus
	// the bare service form, each mapped to this PR's service.
	fqn := project + "-" + short
	prevSvc := fqn + "-" + t.suffix()
	dnsSuffixes := []string{
		fmt.Sprintf(".%s.svc.cluster.local", ns),
		fmt.Sprintf(".%s.svc", ns),
		"", // bare in-namespace short name
	}
	// Sibling env names a service-to-service URL is likely to target.
	for _, envName := range []string{"production", "staging"} {
		src := fmt.Sprintf("%s-%s", fqn, envName)
		for _, suf := range dnsSuffixes {
			out[src+suf] = prevSvc + suf
		}
	}
	// Bare "<project>-<service>" (no env suffix) → preview too.
	for _, suf := range dnsSuffixes {
		out[fqn+suf] = prevSvc + suf
	}
	return out
}

// dedupePreserveOrder returns in with duplicate entries removed,
// preserving first-seen order. Used to merge per-env + project-shared
// secret name lists without changing the precedence semantics
// (later entries win on conflict in kube envFrom).
func dedupePreserveOrder(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// rewriteHostInValue replaces every prod host (key in rewrite) with
// its preview counterpart (value) inside s. Single-pass, longest-
// match wins, host-boundary aware so "alpha.example.com" doesn't
// match inside "api.alpha.example.com" (which has its own dedicated
// rewrite entry, applied separately).
//
// Boundary rule: a host match must be preceded by a non-host char
// (start-of-string, "://", "@", ",", space) and followed by a
// non-host char (end, ":", "/", "?", "#", ",", space, quote). This
// prevents the apex baseDomain rewrite from triggering inside
// subdomain hosts.
func rewriteHostInValue(s string, rewrite map[string]string) string {
	if s == "" || len(rewrite) == 0 {
		return s
	}
	type pair struct{ from, to string }
	pairs := make([]pair, 0, len(rewrite))
	for k, v := range rewrite {
		pairs = append(pairs, pair{k, v})
	}
	// Sort by descending length so longest-host-wins inside a single
	// scan position.
	for i := 0; i < len(pairs); i++ {
		for j := i + 1; j < len(pairs); j++ {
			if len(pairs[j].from) > len(pairs[i].from) {
				pairs[i], pairs[j] = pairs[j], pairs[i]
			}
		}
	}
	isHostChar := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == '-' || b == '.'
	}
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		matched := false
		for _, p := range pairs {
			if !strings.HasPrefix(s[i:], p.from) {
				continue
			}
			// Right boundary: char after the match must not be a host
			// char (otherwise we're matching a prefix of a longer
			// hostname like "alpha.example.com" inside
			// "api.alpha.example.com").
			end := i + len(p.from)
			if end < len(s) && isHostChar(s[end]) {
				continue
			}
			// Left boundary: char before the match must not be a host
			// char either (prevents matching a suffix inside
			// "myalpha.example.com").
			if i > 0 && isHostChar(s[i-1]) {
				continue
			}
			out.WriteString(p.to)
			i = end
			matched = true
			break
		}
		if !matched {
			out.WriteByte(s[i])
			i++
		}
	}
	return out.String()
}

// rewriteEnvVarValues walks envVars and rewrites every literal value
// (entries with `Value` set; valueFrom entries are untouched — the
// rewrite for those happens via clonePerEnvSecretsForPreview's
// Secret content rewrite).
func rewriteEnvVarValues(in []kube.KusoEnvVar, rewrite map[string]string) []kube.KusoEnvVar {
	if len(in) == 0 || len(rewrite) == 0 {
		return in
	}
	out := make([]kube.KusoEnvVar, len(in))
	for i, e := range in {
		if e.Value == "" || e.ValueFrom != nil {
			out[i] = e
			continue
		}
		rewritten := rewriteHostInValue(e.Value, rewrite)
		if rewritten == e.Value {
			out[i] = e
			continue
		}
		copy := e
		copy.Value = rewritten
		out[i] = copy
	}
	return out
}

// secretSwapResult carries the rewritten envFromSecrets list and the
// envVars list with valueFrom.secretKeyRef.name pointers updated to
// the new per-PR Secret names.
type secretSwapResult struct {
	envFromSecrets []string
	envVars        []kube.KusoEnvVar
	// withheld names the keys and vars dropped because their value is
	// production's (ISO-1); newlyWithheld is true when the preview had not
	// been told yet (a new per-PR Secret, or one that still held them).
	withheld      []string
	newlyWithheld bool
}

// clonePerEnvSecretsForPreview merges the base (staging) env's own Secrets
// (base.Secrets, later wins) into the per-PR Secret with URL rewrites
// applied, and swaps every reference to a base Secret (in envFromSecrets
// and in envVars[].valueFrom.secretKeyRef.name) to the per-PR Secret.
// Production's per-env Secret is never a source (ISO-1).
//
// No value identical to production's value for the same key reaches the
// preview, whichever base Secret carries it: an env-group clone starts as a
// verbatim copy of production's service Secret, and only a staging override
// makes a key safe to hand to PR code. Such keys are left out of the per-PR
// Secret, and env vars that read them (by secretKeyRef, or as a literal
// equal to production's value) are dropped unless previewEnvVars names
// them (optIn).
//
// When none of the base Secrets exists, nothing new is written: a new
// preview gets no per-PR Secret, and an existing one keeps the per-PR
// Secret it already has (minus production values) rather than being left
// with none.
func (d *Dispatcher) clonePerEnvSecretsForPreview(
	ctx context.Context,
	ns, project, serviceShort string,
	base *previewBase,
	t previewTarget,
	envFromSecrets []string,
	envVars []kube.KusoEnvVar,
	hostRewrite map[string]string,
	optIn []kube.KusoEnvVar,
) (*secretSwapResult, error) {
	if d.Kube == nil || d.Kube.Clientset == nil {
		return &secretSwapResult{envFromSecrets: envFromSecrets, envVars: envVars}, nil
	}
	prSecretName := kube.EnvSecretName(project, serviceShort, t.suffix())
	swapAll := func() *secretSwapResult {
		out := &secretSwapResult{envFromSecrets: envFromSecrets, envVars: envVars}
		for _, n := range base.Secrets {
			out.envFromSecrets = swapSecretNameInList(out.envFromSecrets, n, prSecretName)
			out.envVars = swapSecretNameInEnvVars(out.envVars, n, prSecretName)
		}
		out.envFromSecrets = dedupePreserveOrder(out.envFromSecrets)
		return out
	}

	prodVals, err := d.productionSecretValues(ctx, ns, project, serviceShort)
	if err != nil {
		return nil, err
	}
	// Iterating .Data gives decoded bytes already (k8s decodes on Get).
	var prData map[string][]byte
	withheld := map[string]bool{}
	for _, n := range base.Secrets {
		src, err := d.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, n, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("get source secret %s: %w", n, err)
		}
		if prData == nil {
			prData = map[string][]byte{}
		}
		for k, v := range src.Data {
			if base.Env.Unsets(n, k) {
				continue
			}
			if prodVals.has(k, v) {
				delete(prData, k)
				withheld[k] = true
				continue
			}
			delete(withheld, k)
			prData[k] = []byte(rewriteHostInValue(string(v), hostRewrite))
		}
	}
	finish := func(newly bool) *secretSwapResult {
		out := swapAll()
		out.envVars = slices.DeleteFunc(slices.Clone(out.envVars), func(v kube.KusoEnvVar) bool {
			if slices.ContainsFunc(optIn, func(o kube.KusoEnvVar) bool { return o.Name == v.Name }) {
				return false
			}
			ref, _ := v.ValueFrom["secretKeyRef"].(map[string]any)
			name, _ := ref["name"].(string)
			key, _ := ref["key"].(string)
			if (name == prSecretName && withheld[key]) || (v.ValueFrom == nil && prodVals.has(v.Name, []byte(v.Value))) {
				out.withheld = append(out.withheld, v.Name)
				return true
			}
			return false
		})
		for k := range withheld {
			if !slices.Contains(out.withheld, k) {
				out.withheld = append(out.withheld, k)
			}
		}
		slices.Sort(out.withheld)
		out.newlyWithheld = newly && len(out.withheld) > 0
		return out
	}
	existing, gerr := d.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, prSecretName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(gerr):
		existing = nil
	case gerr != nil:
		return nil, fmt.Errorf("get existing pr secret %s: %w", prSecretName, gerr)
	}
	if prData == nil {
		// Nothing to copy; a per-PR Secret written before production values
		// were withheld still loses them.
		if existing == nil {
			return finish(false), nil
		}
		held := false
		for k, v := range existing.Data {
			if prodVals.has(k, v) {
				delete(existing.Data, k)
				withheld[k] = true
				held = true
			}
		}
		if held {
			if _, err := d.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
				return nil, fmt.Errorf("update pr secret %s: %w", prSecretName, err)
			}
		}
		return finish(held), nil
	}
	newly := existing == nil
	if existing != nil {
		for k := range withheld {
			if _, had := existing.Data[k]; had {
				newly = true
			}
		}
	}
	prSec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      prSecretName,
			Namespace: ns,
			Labels: map[string]string{
				kube.LabelProject:               project,
				"kuso.sislelabs.com/service":    serviceShort,
				"kuso.sislelabs.com/env":        t.scope(),
				"kuso.sislelabs.com/source-env": base.Scope,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: prData,
	}
	// Upsert: create on first spawn, patch on subsequent syncs.
	switch {
	case existing == nil:
		if _, err := d.Kube.Clientset.CoreV1().Secrets(ns).Create(ctx, prSec, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("create pr secret %s: %w", prSecretName, err)
		}
	default:
		existing.Data = prData
		if existing.Labels == nil {
			existing.Labels = map[string]string{}
		}
		existing.Labels["kuso.sislelabs.com/source-env"] = base.Scope
		if _, err := d.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
			return nil, fmt.Errorf("update pr secret %s: %w", prSecretName, err)
		}
	}

	out := finish(newly)
	if !slices.Contains(out.envFromSecrets, prSecretName) {
		out.envFromSecrets = append(out.envFromSecrets, prSecretName)
	}
	return out, nil
}

// prodValues is every non-empty value production's own Secrets hold, per key.
type prodValues map[string]map[string]bool

func (p prodValues) has(key string, v []byte) bool {
	return len(v) > 0 && p[key][string(v)]
}

// productionSecretValues reads the Secrets a production pod of the service
// mounts for its own config: the service Secret (`kuso env set`) and the
// production per-env Secret. A read error fails the copy closed.
func (d *Dispatcher) productionSecretValues(ctx context.Context, ns, project, serviceShort string) (prodValues, error) {
	out := prodValues{}
	for _, n := range []string{kube.ServiceSecretName(project, serviceShort), kube.EnvSecretName(project, serviceShort, "production")} {
		sec, err := d.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, n, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("get production secret %s: %w", n, err)
		}
		for k, v := range sec.Data {
			if len(v) == 0 {
				continue
			}
			if out[k] == nil {
				out[k] = map[string]bool{}
			}
			out[k][string(v)] = true
		}
	}
	return out, nil
}

// swapSecretNameInList replaces every occurrence of from with to in
// a string slice. Idempotent: a list that doesn't contain from is
// returned unchanged.
func swapSecretNameInList(in []string, from, to string) []string {
	if from == to {
		return in
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == from {
			out = append(out, to)
		} else {
			out = append(out, s)
		}
	}
	return out
}

// swapSecretNameInEnvVars rewrites envVars[i].valueFrom.secretKeyRef.name
// from→to. Other valueFrom shapes (configMapKeyRef, fieldRef) pass
// through untouched.
func swapSecretNameInEnvVars(in []kube.KusoEnvVar, from, to string) []kube.KusoEnvVar {
	if from == to || len(in) == 0 {
		return in
	}
	out := make([]kube.KusoEnvVar, len(in))
	for i, e := range in {
		if e.ValueFrom == nil {
			out[i] = e
			continue
		}
		refRaw, ok := e.ValueFrom["secretKeyRef"]
		if !ok {
			out[i] = e
			continue
		}
		refMap, ok := refRaw.(map[string]any)
		if !ok {
			out[i] = e
			continue
		}
		if name, _ := refMap["name"].(string); name == from {
			// Deep-copy the ref so we don't mutate the source map.
			newRef := map[string]any{}
			for k, v := range refMap {
				newRef[k] = v
			}
			newRef["name"] = to
			newValueFrom := map[string]any{}
			for k, v := range e.ValueFrom {
				newValueFrom[k] = v
			}
			newValueFrom["secretKeyRef"] = newRef
			copy := e
			copy.ValueFrom = newValueFrom
			out[i] = copy
			continue
		}
		out[i] = e
	}
	return out
}
