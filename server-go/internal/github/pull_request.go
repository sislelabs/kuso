package github

import (
	"context"
	"errors"
	"strings"
	"time"

	"kuso/server/internal/kube"
)

// PullRequestEvent is a pull or merge request event from any git host,
// reduced to what the preview path needs. GitHub App deliveries decode
// into prEvent and convert; other hosts (GitLab merge requests, Gitea and
// Forgejo pull requests via deploy hooks) build one directly.
type PullRequestEvent struct {
	// Action is one of the PRAction* values; anything else is ignored.
	Action string
	Number int
	// Repo keys the close tombstones and the per-PR ordering: GitHub's
	// owner/name, or the repo identity for every other host.
	Repo string
	// RepoID is kube.RepoIdentity of the base repo (github.com/acme/web,
	// gitlab.com/group/sub/app). Services match on it.
	RepoID string
	// HeadRepo names the repo the head branch lives in (logs only).
	HeadRepo string
	Title    string
	Body     string
	Author   string
	HeadRef  string
	HeadSHA  string
	BaseRef  string
	Draft    bool
	Labels   []string
	// AddedLabel is the label a PRActionLabeled event added.
	AddedLabel string
	// Fork is true when the head branch lives in another repo.
	Fork bool
	// AuthorTrusted is true when the host vouches that the author has
	// write access to the base repo. Hosts whose payloads carry no such
	// signal leave it false, so their fork requests stay gated.
	AuthorTrusted bool

	CreatedAt time.Time
	UpdatedAt time.Time
	ClosedAt  time.Time

	// Project limits the event to one kuso project; "" = every project
	// with a service on the repo (GitHub App deliveries).
	Project string
	// Forge reports back to the host and lists the changed files. nil =
	// GitHub through the dispatcher's App client.
	Forge Forge
}

// Actions the preview path acts on. Hosts map their own names onto these.
const (
	PRActionOpened      = "opened"
	PRActionReopened    = "reopened"
	PRActionSynchronize = "synchronize"
	PRActionClosed      = "closed"
	// PRActionReadyForReview: a draft was marked ready.
	PRActionReadyForReview = "ready_for_review"
	// PRActionLabeled: AddedLabel was added.
	PRActionLabeled = "labeled"
)

// Forge is the git host a pull request came from, as the preview path
// talks back to it. Every method is best-effort.
type Forge interface {
	// ChangedFiles returns every path the request changes against its
	// base. Known is false when the host could not give the full list.
	ChangedFiles(ctx context.Context) PRChanges
	// PostStatus sets a commit status on the request's head commit.
	PostStatus(ctx context.Context, sha string, in CommitStatusInput) error
	// PostComment comments on the request.
	PostComment(ctx context.Context, body string) error
}

// PRChanges is the changed-file set of a pull request.
type PRChanges struct {
	Known  bool
	Files  []string
	Reason string // why Known is false
}

// errNoForge is what githubForge returns when the project has no GitHub
// App installation to talk through.
var errNoForge = errors.New("no GitHub App installation for this project")

// neutral converts a GitHub pull_request delivery.
func (p *prEvent) neutral() *PullRequestEvent {
	out := &PullRequestEvent{
		Action:        p.Action,
		Number:        p.Number,
		Repo:          p.Repository.FullName,
		RepoID:        "github.com/" + strings.ToLower(p.Repository.FullName),
		HeadRepo:      p.PullRequest.Head.Repo.FullName,
		Title:         p.PullRequest.Title,
		Body:          p.PullRequest.Body,
		Author:        p.PullRequest.User.Login,
		HeadRef:       p.PullRequest.Head.Ref,
		HeadSHA:       p.PullRequest.Head.SHA,
		BaseRef:       p.PullRequest.Base.Ref,
		Draft:         p.PullRequest.Draft,
		AddedLabel:    p.Label.Name,
		Fork:          isForkPR(p),
		AuthorTrusted: authorIsTrusted(p),
		CreatedAt:     p.PullRequest.CreatedAt,
		UpdatedAt:     p.PullRequest.UpdatedAt,
		ClosedAt:      p.PullRequest.ClosedAt,
	}
	for _, l := range p.PullRequest.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	return out
}

// forgeFor returns the host pr reports back to for proj.
func (d *Dispatcher) forgeFor(proj *kube.KusoProject, pr *PullRequestEvent) Forge {
	if pr.Forge != nil {
		return pr.Forge
	}
	inst := int64(0)
	if proj.Spec.GitHub != nil {
		inst = proj.Spec.GitHub.InstallationID
	}
	return &githubForge{c: d.Client, installationID: inst, repo: pr.Repo, number: pr.Number}
}

// githubForge talks to GitHub through the App installation a project is
// bound to.
type githubForge struct {
	c              *Client
	installationID int64
	repo           string // owner/name
	number         int

	changes *PRChanges
}

func (g *githubForge) usable() bool {
	return g.c != nil && g.installationID != 0 && strings.Contains(g.repo, "/")
}

func (g *githubForge) ChangedFiles(ctx context.Context) PRChanges {
	if g.changes != nil {
		return *g.changes
	}
	var ch PRChanges
	if !g.usable() {
		ch = PRChanges{Reason: errNoForge.Error()}
	} else {
		owner, name, _ := strings.Cut(g.repo, "/")
		files, err := g.c.PullRequestFiles(ctx, g.installationID, owner, name, g.number)
		switch {
		case errors.Is(err, ErrPRFilesTruncated):
			ch = PRChanges{Reason: "pull request changes more files than GitHub lists"}
		case err != nil:
			ch = PRChanges{Reason: "changed files unavailable: " + err.Error()}
		case len(files) == 0:
			ch = PRChanges{Reason: "pull request lists no changed files"}
		default:
			ch = PRChanges{Known: true, Files: files}
		}
	}
	g.changes = &ch
	return ch
}

func (g *githubForge) PostStatus(ctx context.Context, sha string, in CommitStatusInput) error {
	if !g.usable() {
		return errNoForge
	}
	owner, name, _ := strings.Cut(g.repo, "/")
	return g.c.PostCommitStatus(ctx, g.installationID, owner, name, sha, in)
}

func (g *githubForge) PostComment(ctx context.Context, body string) error {
	if !g.usable() {
		return errNoForge
	}
	return g.c.PostPRComment(ctx, g.installationID, g.repo, g.number, body)
}

// previewGateReason says why pr gets no preview from proj's previews
// settings (skipDrafts, requireLabel); "" = it passes.
func previewGateReason(spec *kube.KusoPreviewsSpec, pr *PullRequestEvent) string {
	if spec == nil {
		return ""
	}
	if spec.SkipDrafts && pr.Draft {
		return "draft pull request (previews.skipDrafts)"
	}
	if want := strings.TrimSpace(spec.RequireLabel); want != "" && !hasLabel(pr.Labels, want) {
		return "pull request lacks the label " + want + " (previews.requireLabel)"
	}
	return ""
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}

// previewActionDeploys reports whether action deploys or refreshes a
// preview for a project with these settings. ready_for_review and
// labeled only matter when they lift a gate the project set: otherwise
// the preview is already there and they would only rebuild it.
func previewActionDeploys(spec *kube.KusoPreviewsSpec, pr *PullRequestEvent) bool {
	switch pr.Action {
	case PRActionOpened, PRActionReopened, PRActionSynchronize:
		return true
	case PRActionReadyForReview:
		return spec != nil && spec.SkipDrafts
	case PRActionLabeled:
		return spec != nil && strings.TrimSpace(spec.RequireLabel) != "" &&
			strings.EqualFold(strings.TrimSpace(pr.AddedLabel), strings.TrimSpace(spec.RequireLabel))
	}
	return false
}

// previewFirstDeploy reports whether action may be the one that brings a
// PR's preview up for the first time (the reviewer comment goes out then).
func previewFirstDeploy(action string) bool {
	switch action {
	case PRActionOpened, PRActionReadyForReview, PRActionLabeled:
		return true
	}
	return false
}
