package handlers

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/gitforge"
	"kuso/server/internal/github"
	"kuso/server/internal/projects"
)

// MaxWebhookBytes bounds a webhook payload; GitHub caps its own at 25 MB.
const MaxWebhookBytes = 25 << 20

const (
	smallHookBody  = 1 << 20
	maxLargeHooks  = 4
	largeHookQueue = 20 * time.Second
)

// largeHooks limits how many payloads over smallHookBody are in memory at
// once: a delivery's signature can only be checked after it was read.
var largeHooks = make(chan struct{}, maxLargeHooks)

var errHookBusy = errors.New("too many large webhook deliveries at once, redeliver it later")

// readHookBody reads a webhook payload. release frees its slot; call it when
// the body is no longer used.
func readHookBody(r *http.Request) (body []byte, release func(), err error) {
	release = func() {}
	body, err = io.ReadAll(io.LimitReader(r.Body, smallHookBody+1))
	if err != nil || len(body) <= smallHookBody {
		return body, release, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), largeHookQueue)
	defer cancel()
	select {
	case largeHooks <- struct{}{}:
		release = func() { <-largeHooks }
	case <-ctx.Done():
		return nil, release, errHookBusy
	}
	rest, err := io.ReadAll(io.LimitReader(r.Body, MaxWebhookBytes-smallHookBody))
	if err == nil && len(body)+len(rest) > MaxWebhookBytes {
		err = &http.MaxBytesError{Limit: MaxWebhookBytes}
	}
	return append(body, rest...), release, err
}

func failHookBody(w http.ResponseWriter, err error) {
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("payload is over %d MiB", tooBig.Limit>>20))
	case errors.Is(err, errHookBusy):
		writeErr(w, http.StatusServiceUnavailable, err.Error())
	default:
		writeErr(w, http.StatusBadRequest, "read body: "+err.Error())
	}
}

// hookBuilds is the slice of builds.Service the public trigger needs.
type hookBuilds interface {
	VerifyDeployHook(ctx context.Context, project, service, presented string) bool
	DeployHookWebhookSecret(ctx context.Context, project, service string) (string, error)
	DeployedBranches(ctx context.Context, project, service string) ([]string, error)
	WatchPaths(ctx context.Context, project, service string) ([]string, error)
	PushOnlyAdded(ctx context.Context, project, service, before, after string) bool
	CancelBranchBuilds(ctx context.Context, project, service, branch, reason string) (int, error)
	CreateWithOutcome(ctx context.Context, project, service string, req builds.CreateBuildRequest) (builds.CreateOutcome, error)
}

// hookPreviews runs the merge/pull request events a deploy hook receives.
type hookPreviews interface {
	DispatchHookPullRequest(parent context.Context, project, service string, pr *github.PullRequestEvent,
		newForge func(repoURL, token string) (github.HookForge, error)) error
	DispatchHookBranchPush(parent context.Context, project, service, branch, sha, pusher, message string, changes github.PushChanges, deleted bool,
		newForge func(repoURL, token string) (github.HookForge, error)) error
}

type imageDeployer interface {
	DeployEnvImage(ctx context.Context, project, service, env string, req projects.DeployImageRequest) (*projects.DeployImageResult, error)
}

// DeployHookHandler serves per-service deploy hooks: a secret URL that
// starts a build, for repos no GitHub App installation covers, or deploys a
// tag of a runtime=image service.
type DeployHookHandler struct {
	Hooks hookBuilds
	// Images deploys a tag (?tag=) to a runtime=image service. nil = off.
	Images imageDeployer
	// Previews takes GitLab merge request and Gitea/Forgejo pull request
	// events. nil = they are acknowledged and skipped.
	Previews hookPreviews
	// BaseCtx outlives the request; preview work runs under it.
	BaseCtx context.Context
	// Svc backs the authenticated management routes (nil in trigger-only tests).
	Svc    *builds.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
}

// Mount registers the authenticated management routes.
func (h *DeployHookHandler) Mount(r chi.Router) {
	r.Get("/api/projects/{project}/services/{service}/deploy-hook", h.Get)
	r.Post("/api/projects/{project}/services/{service}/deploy-hook", h.Enable)
	r.Delete("/api/projects/{project}/services/{service}/deploy-hook", h.Disable)
}

// MountPublic registers the trigger. No JWT: the token in the path is the
// credential, so a repo webhook or a CI job can call it.
func (h *DeployHookHandler) MountPublic(r chi.Router) {
	r.Post("/api/hooks/deploy/{project}/{service}/{token}", h.Trigger)
}

type deployHookBody struct {
	Enabled bool `json:"enabled"`
	// URL is the full trigger URL. Only present for callers who may change
	// every environment the hook deploys to (project admins, or editors
	// when production isn't one of them).
	URL string `json:"url,omitempty"`
	// WebhookSecret is what to set as the git host's webhook secret, so
	// its deliveries are signed with something the URL doesn't carry.
	// Shown to the same callers as URL; needed for branch environments.
	WebhookSecret string `json:"webhookSecret,omitempty"`
}

func deployHookURL(r *http.Request, project, service, token string) string {
	return fmt.Sprintf("%s/api/hooks/deploy/%s/%s/%s", publicBaseURL(r), project, service, token)
}

func (h *DeployHookHandler) Get(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := buildsCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	tok, err := h.Svc.DeployHookToken(ctx, project, service)
	if err != nil {
		h.fail(w, "get deploy hook", err)
		return
	}
	out := deployHookBody{Enabled: tok != ""}
	if tok != "" && h.mayHoldURL(ctx, project, service) {
		out.URL = deployHookURL(r, project, service, tok)
		if out.WebhookSecret, err = h.Svc.DeployHookWebhookSecret(ctx, project, service); err != nil {
			h.fail(w, "get deploy hook", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// mayHoldURL: the URL deploys to every environment of the service, so it
// is production's credential when production is one of them.
func (h *DeployHookHandler) mayHoldURL(ctx context.Context, project, service string) bool {
	claims, _ := auth.ClaimsFromContext(ctx)
	if claims.MayChangeProduction(ctx, project) {
		return true
	}
	labels, err := serviceTargets(h.Svc.Kube, h.Svc.Namespace, project, service)(ctx)
	return err == nil && !auth.ReachesProduction(labels)
}

func (h *DeployHookHandler) Enable(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Rotate bool `json:"rotate"`
	}
	if r.ContentLength > 0 {
		if err := decodeStrict(r.Body, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
			return
		}
	}
	ctx, cancel := buildsCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	tok, err := h.Svc.EnsureDeployHook(ctx, project, service, req.Rotate)
	if err != nil {
		h.fail(w, "enable deploy hook", err)
		return
	}
	action := "deployhook.enable"
	if req.Rotate {
		action = "deployhook.rotate"
	}
	h.audit(ctx, action, project, service)
	secret, err := h.Svc.DeployHookWebhookSecret(ctx, project, service)
	if err != nil {
		h.fail(w, "enable deploy hook", err)
		return
	}
	writeJSON(w, http.StatusOK, deployHookBody{Enabled: true, URL: deployHookURL(r, project, service, tok), WebhookSecret: secret})
}

func (h *DeployHookHandler) Disable(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := buildsCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.Svc.DeleteDeployHook(ctx, project, service); err != nil {
		h.fail(w, "disable deploy hook", err)
		return
	}
	h.audit(ctx, "deployhook.disable", project, service)
	writeJSON(w, http.StatusOK, deployHookBody{Enabled: false})
}

func (h *DeployHookHandler) audit(ctx context.Context, action, project, service string) {
	if h.Audit == nil {
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   action,
		Pipeline: project,
		App:      service,
		Resource: "deploy-hook",
		Message:  action + " for " + project + "/" + service,
	})
}

// Trigger starts a build. Three callers, told apart by headers:
//   - a GitHub repo webhook (X-GitHub-Event): builds pushes to a branch one
//     of the service's environments deploys, at the pushed commit; every
//     other event is acknowledged and skipped;
//   - a GitLab push hook (X-Gitlab-Event) or a Bitbucket one (X-Event-Key):
//     same. Skip directives in the head commit and the service's watch paths
//     apply as they do to the App's pushes, except that Bitbucket doesn't
//     list the changed files, so there every push builds;
//   - a GitLab merge request hook, or a Gitea/Forgejo pull request hook:
//     runs the project's PR previews for the service's repo. These must
//     also carry the hook's webhook secret as the webhook's secret token
//     (GitLab) or signing secret (Gitea, Forgejo);
//   - a push to a branch no environment deploys, or a branch delete, runs
//     the project's branch environments, only when signed with the hook's
//     webhook secret;
//   - anything else (curl, CI): builds the default branch, or ?branch= /
//     ?ref=<40-char sha>; for a runtime=image service, deploys ?tag= to
//     ?env= (production when left out).
func (h *DeployHookHandler) Trigger(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := buildsCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	// 404, not 401/403: don't confirm which services exist or have a hook.
	if !h.Hooks.VerifyDeployHook(ctx, project, service, chi.URLParam(r, "token")) {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}

	if parse, newForge, ok := hookPullRequestKind(r); ok {
		h.pullRequestHook(w, r, project, service, parse, newForge)
		return
	}

	req := builds.CreateBuildRequest{TriggeredBy: "api"}
	if event := pushEventName(r); event != "" {
		body, release, err := readHookBody(r)
		defer release()
		if err != nil {
			failHookBody(w, err)
			return
		}
		if r.Header.Get("X-Event-Key") != "" {
			h.bitbucketHook(ctx, w, project, service, event, body)
			return
		}
		push, skip := parsePushHook(event, body)
		branch, sha := push.branch, push.sha
		if push.deleted {
			// Nothing builds, and a build of the branch that is still running
			// would fail at its clone. A branch env of the branch goes with it.
			if n, err := h.Hooks.CancelBranchBuilds(ctx, project, service, branch, "ref deleted (branch deleted)"); err != nil {
				h.Logger.Warn("deploy hook: cancel builds of a deleted branch", "project", project, "service", service, "branch", branch, "err", err)
			} else if n > 0 {
				h.Logger.Info("deploy hook: branch deleted, cancelled its builds", "project", project, "service", service, "branch", branch, "cancelled", n)
			}
			if h.branchPush(w, r, project, service, body, push) {
				return
			}
		}
		if skip == "" {
			deployed, err := h.Hooks.DeployedBranches(ctx, project, service)
			if err != nil {
				h.fail(w, "deploy hook branches", err)
				return
			}
			if !containsString(deployed, branch) {
				if h.branchPush(w, r, project, service, body, push) {
					return
				}
				skip = fmt.Sprintf("no environment of %s/%s deploys branch %q", project, service, branch)
			}
		}
		if skip == "" && push.changes.Known {
			paths, err := h.Hooks.WatchPaths(ctx, project, service)
			if err != nil {
				h.Logger.Warn("deploy hook: read watch paths, building anyway", "project", project, "service", service, "err", err)
			}
			if skip = github.WatchPathsSkip(paths, push.changes); skip != "" {
				skip = github.WatchPathsSkip(paths, h.confirmChanges(ctx, project, service, push))
			}
		}
		if skip != "" {
			// 200: a non-2xx makes the git host flag the webhook as failing.
			writeJSON(w, http.StatusOK, map[string]string{"skipped": skip})
			return
		}
		// "webhook" keeps the commit-keyed build name, so a redelivered
		// push is deduplicated instead of rebuilt.
		req = builds.CreateBuildRequest{Branch: branch, Ref: sha, TriggeredBy: "webhook"}
	} else {
		if tag := strings.TrimSpace(r.URL.Query().Get("tag")); tag != "" {
			h.deployHookImage(w, r, project, service, tag)
			return
		}
		req.Branch = strings.TrimSpace(r.URL.Query().Get("branch"))
		req.Ref = strings.TrimSpace(r.URL.Query().Get("ref"))
		// Same filter as the push path: the hook URL is pasted into
		// third-party CI, so it must not deploy a branch no env tracks.
		if req.Branch != "" {
			deployed, err := h.Hooks.DeployedBranches(ctx, project, service)
			if err != nil {
				h.fail(w, "deploy hook branches", err)
				return
			}
			if !containsString(deployed, req.Branch) {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("no environment of %s/%s deploys branch %q", project, service, req.Branch))
				return
			}
		}
	}

	// The token is the hook's only credential, so a named commit must be
	// on the branch it builds, not any SHA the git host serves for the
	// repo (fork PR refs included).
	req.TrackedBranchOnly = true

	out, err := h.Hooks.CreateWithOutcome(ctx, project, service, req)
	if err != nil {
		if hookSuperseded(w, err) {
			return
		}
		h.fail(w, "deploy hook build", err)
		return
	}
	h.Logger.Info("deploy hook: build started", "project", project, "service", service, "branch", req.Branch, "ref", req.Ref, "existing", out.Existing)
	status, body := createBuildResponse(out)
	writeJSON(w, status, body)
}

// confirmChanges settles a push whose payload doesn't say whether history
// was rewritten: unless the git host confirms that it only added commits,
// its file list can't decide watch paths.
func (h *DeployHookHandler) confirmChanges(ctx context.Context, project, service string, push hookPush) github.PushChanges {
	ch := push.changes
	if !ch.Known || !ch.ForceUnknown {
		return ch
	}
	if !h.Hooks.PushOnlyAdded(ctx, project, service, ch.Before, push.sha) {
		return ch.Unconfirmed()
	}
	ch.ForceUnknown = false
	return ch
}

// hookSuperseded answers a late or re-sent push whose commit a newer build
// already contains. 200: a non-2xx makes the git host flag the webhook as
// failing.
func hookSuperseded(w http.ResponseWriter, err error) bool {
	var late *builds.SupersededError
	if !errors.As(err, &late) {
		return false
	}
	writeJSON(w, http.StatusOK, map[string]string{"skipped": late.Error()})
	return true
}

// hookPullRequestKind recognises a merge/pull request delivery and returns
// its payload parser and host client factory.
func hookPullRequestKind(r *http.Request) (parse func([]byte) (*github.PullRequestEvent, string),
	newForge func(repoURL, token string) (github.HookForge, error), ok bool) {
	if r.Header.Get("X-Gitlab-Event") == gitforge.GitLabMergeRequestEvent {
		return gitforge.ParseGitLabMergeRequest, gitforge.NewGitLabForge, true
	}
	ev := r.Header.Get("X-Forgejo-Event")
	if ev == "" {
		ev = r.Header.Get("X-Gitea-Event")
	}
	switch ev {
	case "pull_request", "pull_request_sync", "pull_request_label":
		return gitforge.ParseGiteaPullRequest, gitforge.NewGiteaForge, true
	}
	return nil, nil, false
}

// hookSecretMatches checks a delivery's signature: GitLab's X-Gitlab-Token
// set to secret, or a Gitea/Forgejo/GitHub HMAC-SHA256 body signature
// keyed with it.
func hookSecretMatches(r *http.Request, secret string, body []byte) bool {
	if secret == "" {
		return false
	}
	if r.Header.Get("X-Gitlab-Event") != "" {
		return subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Gitlab-Token")), []byte(secret)) == 1
	}
	sig := r.Header.Get("X-Forgejo-Signature")
	if sig == "" {
		sig = r.Header.Get("X-Gitea-Signature")
	}
	if sig == "" {
		sig = r.Header.Get("X-Hub-Signature-256") // a GitHub repo webhook with a secret
	}
	got, err := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
	if err != nil || len(got) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// pullRequestHook hands a merge/pull request delivery to the previews.
// Every refusal answers 2xx with the reason, so the host doesn't flag (and
// eventually disable) a hook that also carries the pushes.
func (h *DeployHookHandler) pullRequestHook(w http.ResponseWriter, r *http.Request, project, service string,
	parse func([]byte) (*github.PullRequestEvent, string), newForge func(string, string) (github.HookForge, error)) {
	body, release, err := readHookBody(r)
	defer release()
	if err != nil {
		failHookBody(w, err)
		return
	}
	// The webhook secret, never the hook token: a close tears a preview and
	// its database down without asking the host, so the URL alone must not
	// be enough (the same rule as branchPush).
	if secret := h.webhookSecret(r.Context(), project, service); !hookSecretMatches(r, secret, body) {
		// 200, not 401: hosts disable a webhook that keeps failing, and
		// this one also delivers the pushes that deploy.
		writeJSON(w, http.StatusOK, map[string]string{"skipped": prHookSecretRefusal(secret)})
		return
	}
	if h.Previews == nil {
		writeJSON(w, http.StatusOK, map[string]string{"skipped": "previews are not available on this server"})
		return
	}
	ev, skip := parse(body)
	if skip != "" {
		writeJSON(w, http.StatusOK, map[string]string{"skipped": skip})
		return
	}
	parent := h.BaseCtx
	if parent == nil {
		parent = context.Background()
	}
	if err := h.Previews.DispatchHookPullRequest(parent, project, service, ev, newForge); err != nil {
		if errors.Is(err, github.ErrHookSkipped) {
			writeJSON(w, http.StatusOK, map[string]string{"skipped": err.Error()})
			return
		}
		h.fail(w, "deploy hook pull request", err)
		return
	}
	h.Logger.Info("deploy hook: pull request queued", "project", project, "service", service, "repo", ev.RepoID, "pr", ev.Number, "action", ev.Action)
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": ev.Action, "pullRequest": ev.Number})
}

func prHookSecretRefusal(secret string) string {
	const get = "kuso service deploy-hook <project> <service> --secret"
	if secret == "" {
		return "pull request events need the deploy hook's webhook secret, and this hook has none yet; run " + get + " and set the webhook's secret to it"
	}
	return "this pull request event is not signed with the deploy hook's webhook secret (the hook token in the URL is not accepted); set the webhook's secret to the output of " + get
}

// pushEventName returns the git host's webhook event header, "" for a
// plain call.
func pushEventName(r *http.Request) string {
	if e := r.Header.Get("X-GitHub-Event"); e != "" {
		return e
	}
	return cmp.Or(r.Header.Get("X-Gitlab-Event"), r.Header.Get("X-Event-Key"))
}

// hookPush is what a GitHub or GitLab push payload says.
type hookPush struct {
	branch, sha, pusher, message string
	changes                      github.PushChanges
	deleted                      bool
}

func skipDirectiveReason(message string) string {
	if d, ok := github.SkipCIDirective(message); ok {
		return "the head commit says " + d
	}
	return ""
}

// parsePushHook reads a GitHub or GitLab push payload. skip is non-empty
// when the event must not build, and says why; a branch delete is skipped
// but still reported (deleted).
func parsePushHook(event string, body []byte) (hookPush, string) {
	if event == "delete" {
		// Gitea and Forgejo report a removed branch as its own event, with
		// the bare branch name.
		var d struct {
			Ref     string `json:"ref"`
			RefType string `json:"ref_type"`
			Sender  struct {
				Login string `json:"login"`
			} `json:"sender"`
		}
		if err := json.Unmarshal(body, &d); err != nil || d.RefType != "branch" || d.Ref == "" {
			return hookPush{}, "delete event ignored (not a branch)"
		}
		branch := strings.TrimPrefix(d.Ref, "refs/heads/")
		return hookPush{branch: branch, pusher: d.Sender.Login, deleted: true}, "branch " + branch + " was deleted"
	}
	if event != "push" && event != "Push Hook" {
		return hookPush{}, "event " + event + " ignored (only pushes build)"
	}
	var p struct {
		Ref     string `json:"ref"`
		After   string `json:"after"`
		Deleted bool   `json:"deleted"`
		Pusher  struct {
			Name string `json:"name"`
		} `json:"pusher"`
		UserUsername string `json:"user_username"` // GitLab
		HeadCommit   struct {
			Message string `json:"message"`
		} `json:"head_commit"`
		Commits []struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return hookPush{}, "push payload is not JSON (set the webhook content type to application/json)"
	}
	branch, ok := strings.CutPrefix(p.Ref, "refs/heads/")
	if !ok || branch == "" {
		return hookPush{}, "ref " + p.Ref + " is not a branch"
	}
	out := hookPush{branch: branch, sha: p.After, pusher: p.Pusher.Name, message: p.HeadCommit.Message}
	if out.pusher == "" {
		out.pusher = p.UserUsername
	}
	if out.message == "" {
		for _, c := range p.Commits {
			if c.ID == p.After {
				out.message = c.Message
			}
		}
	}
	if p.Deleted || strings.Trim(p.After, "0") == "" {
		out.deleted, out.sha = true, ""
		return out, "branch " + branch + " was deleted"
	}
	out.changes = github.ParsePushChanges(body)
	return out, skipDirectiveReason(out.message)
}

// parseBitbucketPush reads the branches a Bitbucket Cloud (repo:push) or Data
// Center (repo:refs_changed) delivery moved; one delivery can carry several.
func parseBitbucketPush(event string, body []byte) (pushes []hookPush, skip string) {
	if event != "repo:push" && event != "repo:refs_changed" {
		return nil, "event " + event + " ignored (only pushes build)"
	}
	type ref struct {
		Type   string `json:"type"`
		Name   string `json:"name"`
		Target struct {
			Hash    string `json:"hash"`
			Message string `json:"message"`
		} `json:"target"`
	}
	var p struct {
		Push struct {
			Changes []struct {
				New *ref `json:"new"` // null = deleted
			} `json:"changes"`
		} `json:"push"`
		Changes []struct {
			Ref struct {
				ID string `json:"id"`
			} `json:"ref"`
			ToHash string `json:"toHash"`
			Type   string `json:"type"`
		} `json:"changes"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, "push payload is not JSON"
	}
	for _, c := range p.Push.Changes {
		if c.New != nil && c.New.Type == "branch" && c.New.Name != "" {
			pushes = append(pushes, hookPush{branch: c.New.Name, sha: c.New.Target.Hash, message: c.New.Target.Message})
		}
	}
	for _, c := range p.Changes {
		if branch, ok := strings.CutPrefix(c.Ref.ID, "refs/heads/"); ok && c.Type != "DELETE" {
			pushes = append(pushes, hookPush{branch: branch, sha: c.ToHash})
		}
	}
	if len(pushes) == 0 {
		return nil, "the push moved no branch"
	}
	return pushes, ""
}

// bitbucketHook builds every pushed branch one of the service's
// environments deploys.
func (h *DeployHookHandler) bitbucketHook(ctx context.Context, w http.ResponseWriter, project, service, event string, body []byte) {
	pushes, skip := parseBitbucketPush(event, body)
	if skip != "" {
		writeJSON(w, http.StatusOK, map[string]string{"skipped": skip})
		return
	}
	deployed, err := h.Hooks.DeployedBranches(ctx, project, service)
	if err != nil {
		h.fail(w, "deploy hook branches", err)
		return
	}
	var last *builds.CreateOutcome
	for _, p := range pushes {
		if !containsString(deployed, p.branch) {
			skip = cmp.Or(skip, fmt.Sprintf("no environment of %s/%s deploys branch %q", project, service, p.branch))
			continue
		}
		if reason := skipDirectiveReason(p.message); reason != "" {
			skip = reason
			continue
		}
		out, err := h.Hooks.CreateWithOutcome(ctx, project, service, builds.CreateBuildRequest{
			Branch: p.branch, Ref: p.sha, TriggeredBy: "webhook", TrackedBranchOnly: true,
		})
		var late *builds.SupersededError
		if errors.As(err, &late) {
			skip = late.Error()
			continue
		}
		if err != nil {
			h.fail(w, "deploy hook build", err)
			return
		}
		h.Logger.Info("deploy hook: build started", "project", project, "service", service, "branch", p.branch, "ref", p.sha, "existing", out.Existing)
		last = &out
	}
	if last == nil {
		writeJSON(w, http.StatusOK, map[string]string{"skipped": skip})
		return
	}
	status, resp := createBuildResponse(*last)
	writeJSON(w, status, resp)
}

// branchPush hands a push to a branch the service doesn't deploy to the
// project's branch environments (previews.branchEnvs). The hook URL alone
// must not create or delete environments, so the delivery has to be signed
// with the hook's webhook secret, which the URL doesn't carry. Reports
// whether it answered the request.
func (h *DeployHookHandler) branchPush(w http.ResponseWriter, r *http.Request, project, service string, body []byte, push hookPush) bool {
	if h.Previews == nil || !hookSecretMatches(r, h.webhookSecret(r.Context(), project, service), body) {
		return false
	}
	parent := h.BaseCtx
	if parent == nil {
		parent = context.Background()
	}
	var newForge func(string, string) (github.HookForge, error)
	if r.Header.Get("X-Gitlab-Event") != "" {
		newForge = gitforge.NewGitLabForge
	}
	if !push.deleted {
		push.changes = h.confirmChanges(r.Context(), project, service, push)
	}
	err := h.Previews.DispatchHookBranchPush(parent, project, service, push.branch, push.sha, push.pusher, push.message, push.changes, push.deleted, newForge)
	if errors.Is(err, github.ErrHookSkipped) {
		return false
	}
	if err != nil {
		h.fail(w, "deploy hook branch environment", err)
		return true
	}
	h.Logger.Info("deploy hook: branch environment queued", "project", project, "service", service, "branch", push.branch, "deleted", push.deleted)
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": "branch environment", "branch": push.branch, "deleted": push.deleted})
	return true
}

// webhookSecret is the hook's webhook secret, "" when it has none or the
// lookup failed (which then refuses what needs it).
func (h *DeployHookHandler) webhookSecret(ctx context.Context, project, service string) string {
	s, err := h.Hooks.DeployHookWebhookSecret(ctx, project, service)
	if err != nil {
		h.Logger.Warn("deploy hook: read webhook secret", "project", project, "service", service, "err", err)
		return ""
	}
	return s
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func (h *DeployHookHandler) fail(w http.ResponseWriter, op string, err error) {
	(&BuildsHandler{Logger: h.Logger}).fail(w, op, err)
}
