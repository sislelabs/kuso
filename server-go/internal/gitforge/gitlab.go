package gitforge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"kuso/server/internal/github"
	"kuso/server/internal/kube"
)

// GitLabMergeRequestEvent is the X-Gitlab-Event of merge request hooks.
const GitLabMergeRequestEvent = "Merge Request Hook"

// gitlabMRHook is the part of GitLab's merge request hook payload kuso reads.
type gitlabMRHook struct {
	ObjectKind string `json:"object_kind"`
	Project    struct {
		WebURL string `json:"web_url"`
	} `json:"project"`
	Attrs struct {
		IID             int      `json:"iid"`
		Action          string   `json:"action"`
		State           string   `json:"state"`
		Title           string   `json:"title"`
		Description     string   `json:"description"`
		SourceBranch    string   `json:"source_branch"`
		TargetBranch    string   `json:"target_branch"`
		SourceProjectID int64    `json:"source_project_id"`
		TargetProjectID int64    `json:"target_project_id"`
		Draft           bool     `json:"draft"`
		WorkInProgress  bool     `json:"work_in_progress"`
		OldRev          string   `json:"oldrev"`
		CreatedAt       flexTime `json:"created_at"`
		UpdatedAt       flexTime `json:"updated_at"`
		LastCommit      struct {
			ID string `json:"id"`
		} `json:"last_commit"`
		Source struct {
			PathWithNamespace string `json:"path_with_namespace"`
		} `json:"source"`
	} `json:"object_attributes"`
	User struct {
		Username string `json:"username"`
	} `json:"user"`
	Labels []struct {
		Title string `json:"title"`
	} `json:"labels"`
	Changes struct {
		Draft *struct {
			Previous bool `json:"previous"`
			Current  bool `json:"current"`
		} `json:"draft"`
		Labels *struct {
			Previous []struct {
				Title string `json:"title"`
			} `json:"previous"`
			Current []struct {
				Title string `json:"title"`
			} `json:"current"`
		} `json:"labels"`
	} `json:"changes"`
}

// ParseGitLabMergeRequest turns a merge request hook into a request event.
// skip is non-empty when the event needs no preview work, and says why.
func ParseGitLabMergeRequest(body []byte) (ev *github.PullRequestEvent, skip string) {
	var h gitlabMRHook
	if err := json.Unmarshal(body, &h); err != nil {
		return nil, "merge request payload is not JSON"
	}
	if h.ObjectKind != "merge_request" || h.Attrs.IID <= 0 {
		return nil, "not a merge request event"
	}
	repoID := kube.RepoIdentity(h.Project.WebURL)
	if repoID == "" {
		return nil, "merge request payload names no project"
	}
	ev = &github.PullRequestEvent{
		Number:    h.Attrs.IID,
		Repo:      repoID,
		RepoID:    repoID,
		HeadRepo:  h.Attrs.Source.PathWithNamespace,
		URL:       strings.TrimRight(h.Project.WebURL, "/") + "/-/merge_requests/" + strconv.Itoa(h.Attrs.IID),
		Title:     h.Attrs.Title,
		Body:      h.Attrs.Description,
		Author:    h.User.Username,
		HeadRef:   h.Attrs.SourceBranch,
		HeadSHA:   h.Attrs.LastCommit.ID,
		BaseRef:   h.Attrs.TargetBranch,
		Draft:     h.Attrs.Draft || h.Attrs.WorkInProgress,
		Fork:      h.Attrs.SourceProjectID != 0 && h.Attrs.SourceProjectID != h.Attrs.TargetProjectID,
		CreatedAt: h.Attrs.CreatedAt.Time,
		UpdatedAt: h.Attrs.UpdatedAt.Time,
	}
	for _, l := range h.Labels {
		ev.Labels = append(ev.Labels, l.Title)
	}
	switch h.Attrs.Action {
	case "open":
		ev.Action = github.PRActionOpened
	case "reopen":
		ev.Action = github.PRActionReopened
	case "close", "merge":
		ev.Action = github.PRActionClosed
		ev.ClosedAt = h.Attrs.UpdatedAt.Time
	case "update":
		switch {
		case h.Attrs.OldRev != "":
			ev.Action = github.PRActionSynchronize
		case h.Changes.Draft != nil && h.Changes.Draft.Previous && !h.Changes.Draft.Current:
			ev.Action = github.PRActionReadyForReview
		case h.Changes.Labels != nil:
			prev := map[string]bool{}
			for _, l := range h.Changes.Labels.Previous {
				prev[strings.ToLower(l.Title)] = true
			}
			for _, l := range h.Changes.Labels.Current {
				if !prev[strings.ToLower(l.Title)] {
					ev.AddedLabels = append(ev.AddedLabels, l.Title)
				}
			}
			if len(ev.AddedLabels) == 0 {
				return nil, "merge request update removed labels only"
			}
			ev.Action = github.PRActionLabeled
		default:
			return nil, "merge request update changes nothing a preview uses"
		}
	default:
		return nil, "merge request action " + strconv.Quote(h.Attrs.Action) + " ignored"
	}
	return ev, ""
}

// GitLab is a GitLab project reached with a stored access token (project,
// group or personal; deploy tokens can't use the API).
type GitLab struct {
	root, path, token string
	number            int
	changes           *github.PRChanges
}

// NewGitLab returns the client for the project repoURL names.
func NewGitLab(repoURL, token string) (*GitLab, error) {
	root, path, err := repoAPI(repoURL)
	if err != nil {
		return nil, err
	}
	return &GitLab{root: root, path: path, token: token}, nil
}

// NewGitLabForge adapts NewGitLab to the dispatcher's factory.
func NewGitLabForge(repoURL, token string) (github.HookForge, error) {
	return NewGitLab(repoURL, token)
}

func (g *GitLab) api(rest string) string {
	return g.root + "/api/v4/projects/" + url.PathEscape(g.path) + rest
}

func (g *GitLab) auth() map[string]string {
	if g.token == "" {
		return nil
	}
	return map[string]string{"PRIVATE-TOKEN": g.token}
}

type gitlabMR struct {
	IID             int      `json:"iid"`
	State           string   `json:"state"`
	Draft           bool     `json:"draft"`
	WorkInProgress  bool     `json:"work_in_progress"`
	SHA             string   `json:"sha"`
	SourceBranch    string   `json:"source_branch"`
	TargetBranch    string   `json:"target_branch"`
	SourceProjectID int64    `json:"source_project_id"`
	TargetProjectID int64    `json:"target_project_id"`
	Labels          []string `json:"labels"`
	Title           string   `json:"title"`
	Author          struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"author"`
}

// gitlabDeveloper is GitLab's Developer access level, the first one that
// can push to the project.
const gitlabDeveloper = 30

// Confirm reads the merge request from GitLab. A fork's author counts as
// trusted only with Developer access or more to the target project.
func (g *GitLab) Confirm(ctx context.Context, pr *github.PullRequestEvent) error {
	var mr gitlabMR
	if _, err := call(ctx, "GET", g.api("/merge_requests/"+strconv.Itoa(pr.Number)), g.auth(), nil, &mr); err != nil {
		return fmt.Errorf("gitlab: get merge request !%d: %w", pr.Number, err)
	}
	if mr.State != "opened" {
		return fmt.Errorf("gitlab: merge request !%d is %s", pr.Number, mr.State)
	}
	g.number = pr.Number
	pr.HeadSHA, pr.HeadRef, pr.BaseRef = mr.SHA, mr.SourceBranch, mr.TargetBranch
	pr.Draft = mr.Draft || mr.WorkInProgress
	pr.Labels = mr.Labels
	pr.Author = mr.Author.Username
	pr.Fork = mr.SourceProjectID != mr.TargetProjectID
	pr.AuthorTrusted = false
	if pr.Fork && mr.Author.ID != 0 {
		var m struct {
			AccessLevel int `json:"access_level"`
		}
		_, err := call(ctx, "GET", g.api("/members/all/"+strconv.FormatInt(mr.Author.ID, 10)), g.auth(), nil, &m)
		var ae *apiError
		switch {
		case err == nil:
			pr.AuthorTrusted = m.AccessLevel >= gitlabDeveloper
		case errors.As(err, &ae) && ae.Status == 404:
		default:
			return fmt.Errorf("gitlab: membership of %s: %w", mr.Author.Username, err)
		}
	}
	return nil
}

// ChangedFiles lists the merge request's diff, both sides of a rename.
func (g *GitLab) ChangedFiles(ctx context.Context) github.PRChanges {
	if g.changes != nil {
		return *g.changes
	}
	ch := g.listChanges(ctx)
	g.changes = &ch
	return ch
}

func (g *GitLab) listChanges(ctx context.Context) github.PRChanges {
	seen := map[string]bool{}
	var files []string
	for page := 1; page <= maxListPages; page++ {
		var diffs []struct {
			OldPath string `json:"old_path"`
			NewPath string `json:"new_path"`
		}
		hdr, err := call(ctx, "GET", g.api(fmt.Sprintf("/merge_requests/%d/diffs?per_page=100&page=%d", g.number, page)), g.auth(), nil, &diffs)
		if err != nil {
			return github.PRChanges{Reason: "changed files unavailable: " + err.Error()}
		}
		for _, d := range diffs {
			for _, p := range []string{d.NewPath, d.OldPath} {
				if p != "" && !seen[p] {
					seen[p] = true
					files = append(files, p)
				}
			}
		}
		if hdr.Get("X-Next-Page") == "" {
			if len(files) == 0 {
				return github.PRChanges{Reason: "merge request lists no changed files"}
			}
			return github.PRChanges{Known: true, Files: files}
		}
	}
	return github.PRChanges{Reason: "merge request changes more files than kuso reads"}
}

// gitlabState maps a commit status state onto GitLab's names.
func gitlabState(s string) string {
	switch s {
	case "failure":
		return "failed"
	case "error":
		return "canceled"
	}
	return s // pending, success
}

// PostStatus sets a commit status (an external job named in.Context).
func (g *GitLab) PostStatus(ctx context.Context, sha string, in github.CommitStatusInput) error {
	body := map[string]string{"state": gitlabState(in.State), "name": in.Context}
	if in.Description != "" {
		body["description"] = in.Description
	}
	if in.TargetURL != "" {
		body["target_url"] = in.TargetURL
	}
	_, err := call(ctx, "POST", g.api("/statuses/"+url.PathEscape(sha)), g.auth(), body, nil)
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == 400 && strings.Contains(ae.Body, "Cannot transition status") {
		return nil // already in that state
	}
	if err != nil {
		return fmt.Errorf("gitlab: post status %s on %.7s: %w", in.Context, sha, err)
	}
	return nil
}

// PostComment adds a note to the merge request.
func (g *GitLab) PostComment(ctx context.Context, body string) error {
	if _, err := call(ctx, "POST", g.api(fmt.Sprintf("/merge_requests/%d/notes", g.number)), g.auth(), map[string]string{"body": body}, nil); err != nil {
		return fmt.Errorf("gitlab: comment on !%d: %w", g.number, err)
	}
	return nil
}

// UpsertComment keeps one note on merge request number: the first that
// contains marker is edited to body, else body is added.
func (g *GitLab) UpsertComment(ctx context.Context, number int, marker, body string) error {
	for page := 1; page <= maxListPages; page++ {
		var notes []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
		}
		hdr, err := call(ctx, "GET", g.api(fmt.Sprintf("/merge_requests/%d/notes?per_page=100&page=%d&sort=asc", number, page)), g.auth(), nil, &notes)
		if err != nil {
			return fmt.Errorf("gitlab: notes of !%d: %w", number, err)
		}
		for _, n := range notes {
			if !strings.Contains(n.Body, marker) {
				continue
			}
			if n.Body == body {
				return nil
			}
			if _, err := call(ctx, "PUT", g.api(fmt.Sprintf("/merge_requests/%d/notes/%d", number, n.ID)), g.auth(), map[string]string{"body": body}, nil); err != nil {
				return fmt.Errorf("gitlab: edit note on !%d: %w", number, err)
			}
			return nil
		}
		if hdr.Get("X-Next-Page") == "" {
			break
		}
	}
	if _, err := call(ctx, "POST", g.api(fmt.Sprintf("/merge_requests/%d/notes", number)), g.auth(), map[string]string{"body": body}, nil); err != nil {
		return fmt.Errorf("gitlab: comment on !%d: %w", number, err)
	}
	return nil
}

// CIVerdict aggregates the commit's jobs and external statuses, skipping
// the ones under the kuso/ prefix (kuso's own).
func (g *GitLab) CIVerdict(ctx context.Context, sha string) (github.CIVerdict, error) {
	seen, pending := 0, false
	for page := 1; page <= maxListPages; page++ {
		var sts []struct {
			Name         string `json:"name"`
			Status       string `json:"status"`
			AllowFailure bool   `json:"allow_failure"`
		}
		hdr, err := call(ctx, "GET", g.api(fmt.Sprintf("/repository/commits/%s/statuses?per_page=100&page=%d", url.PathEscape(sha), page)), g.auth(), nil, &sts)
		if err != nil {
			return github.CIVerdict{}, fmt.Errorf("gitlab: statuses of %.7s: %w", sha, err)
		}
		for _, st := range sts {
			if strings.HasPrefix(st.Name, "kuso/") {
				continue
			}
			seen++
			switch st.Status {
			case "success", "skipped", "manual":
			case "failed", "canceled":
				if !st.AllowFailure {
					return github.CIVerdict{State: github.CIStateFailure, Failed: st.Name}, nil
				}
			default: // created, waiting_for_resource, preparing, pending, running, scheduled
				pending = true
			}
		}
		if hdr.Get("X-Next-Page") == "" {
			break
		}
	}
	switch {
	case seen == 0:
		return github.CIVerdict{State: github.CIStatePending, NoChecks: true}, nil
	case pending:
		return github.CIVerdict{State: github.CIStatePending}, nil
	}
	return github.CIVerdict{State: github.CIStateSuccess}, nil
}
