package gitforge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"kuso/server/internal/github"
	"kuso/server/internal/kube"
)

// giteaPR is the pull request shape Gitea and Forgejo use in both hook
// payloads and the API.
type giteaPR struct {
	Number    int        `json:"number"`
	State     string     `json:"state"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	Draft     bool       `json:"draft"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

// draft reports whether Gitea treats the request as a work in progress:
// the API's draft flag where the version has it, else the title prefixes
// Gitea and Forgejo use by default.
func (p *giteaPR) draft() bool {
	if p.Draft {
		return true
	}
	t := strings.ToLower(strings.TrimSpace(p.Title))
	for _, prefix := range []string{"wip:", "[wip]", "draft:", "[draft]"} {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

func (p *giteaPR) fork() bool {
	return p.Head.Repo != nil && p.Base.Repo != nil && !strings.EqualFold(p.Head.Repo.FullName, p.Base.Repo.FullName)
}

func (p *giteaPR) labels() []string {
	var out []string
	for _, l := range p.Labels {
		out = append(out, l.Name)
	}
	return out
}

// ParseGiteaPullRequest turns a Gitea or Forgejo pull_request hook into a
// request event. skip is non-empty when it needs no preview work.
func ParseGiteaPullRequest(body []byte) (ev *github.PullRequestEvent, skip string) {
	var h struct {
		Action      string  `json:"action"`
		Number      int     `json:"number"`
		PullRequest giteaPR `json:"pull_request"`
		Repository  struct {
			HTMLURL string `json:"html_url"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &h); err != nil {
		return nil, "pull request payload is not JSON"
	}
	pr := &h.PullRequest
	if h.Number <= 0 {
		h.Number = pr.Number
	}
	repoID := kube.RepoIdentity(h.Repository.HTMLURL)
	if h.Number <= 0 || repoID == "" {
		return nil, "not a pull request event"
	}
	ev = &github.PullRequestEvent{
		Number:    h.Number,
		Repo:      repoID,
		RepoID:    repoID,
		URL:       strings.TrimRight(h.Repository.HTMLURL, "/") + "/pulls/" + strconv.Itoa(h.Number),
		Title:     pr.Title,
		Body:      pr.Body,
		Author:    pr.User.Login,
		HeadRef:   pr.Head.Ref,
		HeadSHA:   pr.Head.SHA,
		BaseRef:   pr.Base.Ref,
		Draft:     pr.draft(),
		Labels:    pr.labels(),
		Fork:      pr.fork(),
		CreatedAt: pr.CreatedAt,
		UpdatedAt: pr.UpdatedAt,
	}
	if pr.Head.Repo != nil {
		ev.HeadRepo = pr.Head.Repo.FullName
	}
	switch h.Action {
	case "opened":
		ev.Action = github.PRActionOpened
	case "reopened":
		ev.Action = github.PRActionReopened
	case "synchronized", "synchronize":
		ev.Action = github.PRActionSynchronize
	case "closed":
		ev.Action = github.PRActionClosed
		if pr.ClosedAt != nil {
			ev.ClosedAt = *pr.ClosedAt
		}
	case "edited":
		// Dropping the WIP prefix is how a Gitea draft becomes ready.
		if ev.Draft {
			return nil, "pull request edit keeps it a draft"
		}
		ev.Action = github.PRActionReadyForReview
	case "label_updated":
		// The payload doesn't say which label changed: every current label
		// counts as added, which only matters to a project's label gate.
		ev.Action = github.PRActionLabeled
		ev.AddedLabels = ev.Labels
	default:
		return nil, "pull request action " + strconv.Quote(h.Action) + " ignored"
	}
	return ev, ""
}

// Gitea is a Gitea or Forgejo repository reached with a stored access
// token.
type Gitea struct {
	root, owner, repo, token string
	number                   int
	changes                  *github.PRChanges
}

// NewGiteaForge returns the client for the repository repoURL names.
func NewGiteaForge(repoURL, token string) (github.HookForge, error) {
	root, path, err := repoAPI(repoURL)
	if err != nil {
		return nil, err
	}
	owner, repo, ok := strings.Cut(path, "/")
	if !ok || strings.Contains(repo, "/") {
		return nil, fmt.Errorf("repo path %q is not owner/name", path)
	}
	return &Gitea{root: root, owner: owner, repo: repo, token: token}, nil
}

func (g *Gitea) api(rest string) string {
	return g.root + "/api/v1/repos/" + url.PathEscape(g.owner) + "/" + url.PathEscape(g.repo) + rest
}

func (g *Gitea) auth() map[string]string {
	if g.token == "" {
		return nil
	}
	return map[string]string{"Authorization": "token " + g.token}
}

// Confirm reads the pull request from the API. A fork's author counts as
// trusted only as a collaborator on the base repository.
func (g *Gitea) Confirm(ctx context.Context, pr *github.PullRequestEvent) error {
	var p giteaPR
	if _, err := call(ctx, "GET", g.api("/pulls/"+strconv.Itoa(pr.Number)), g.auth(), nil, &p); err != nil {
		return fmt.Errorf("gitea: get pull request #%d: %w", pr.Number, err)
	}
	if p.State != "open" {
		return fmt.Errorf("gitea: pull request #%d is %s", pr.Number, p.State)
	}
	g.number = pr.Number
	pr.HeadSHA, pr.HeadRef, pr.BaseRef = p.Head.SHA, p.Head.Ref, p.Base.Ref
	pr.Draft, pr.Labels, pr.Author = p.draft(), p.labels(), p.User.Login
	pr.Fork = p.fork()
	pr.AuthorTrusted = false
	if pr.Fork && p.User.Login != "" {
		_, err := call(ctx, "GET", g.api("/collaborators/"+url.PathEscape(p.User.Login)), g.auth(), nil, nil)
		var ae *apiError
		switch {
		case err == nil:
			pr.AuthorTrusted = true
		case errors.As(err, &ae) && ae.Status == 404:
		default:
			return fmt.Errorf("gitea: collaborator check for %s: %w", p.User.Login, err)
		}
	}
	return nil
}

// ChangedFiles lists the files the pull request changes.
func (g *Gitea) ChangedFiles(ctx context.Context) github.PRChanges {
	if g.changes != nil {
		return *g.changes
	}
	ch := github.PRChanges{Reason: "pull request lists no changed files"}
	var files []string
	for page := 1; ; page++ {
		if page > maxListPages {
			ch = github.PRChanges{Reason: "pull request changes more files than kuso reads"}
			break
		}
		var batch []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		}
		hdr, err := call(ctx, "GET", g.api(fmt.Sprintf("/pulls/%d/files?limit=50&page=%d", g.number, page)), g.auth(), nil, &batch)
		if err != nil {
			ch = github.PRChanges{Reason: "changed files unavailable: " + err.Error()}
			break
		}
		for _, f := range batch {
			files = append(files, f.Filename)
			if f.PreviousFilename != "" {
				files = append(files, f.PreviousFilename)
			}
		}
		// The server's MAX_RESPONSE_ITEMS can be below the limit asked for,
		// so a short page isn't the last one.
		if len(batch) == 0 || hdr.Get("X-HasMore") == "false" {
			if len(files) > 0 {
				ch = github.PRChanges{Known: true, Files: files}
			}
			break
		}
	}
	g.changes = &ch
	return ch
}

// PostStatus sets a commit status.
func (g *Gitea) PostStatus(ctx context.Context, sha string, in github.CommitStatusInput) error {
	body := map[string]string{"state": in.State, "context": in.Context, "description": in.Description, "target_url": in.TargetURL}
	if _, err := call(ctx, "POST", g.api("/statuses/"+url.PathEscape(sha)), g.auth(), body, nil); err != nil {
		return fmt.Errorf("gitea: post status %s on %.7s: %w", in.Context, sha, err)
	}
	return nil
}

// PostComment comments on the pull request.
func (g *Gitea) PostComment(ctx context.Context, body string) error {
	if _, err := call(ctx, "POST", g.api(fmt.Sprintf("/issues/%d/comments", g.number)), g.auth(), map[string]string{"body": body}, nil); err != nil {
		return fmt.Errorf("gitea: comment on #%d: %w", g.number, err)
	}
	return nil
}
