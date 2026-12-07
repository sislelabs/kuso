package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	gogithub "github.com/google/go-github/v66/github"

	"kuso/server/internal/kube"
)

// MergedBump is a merged dependency bump pull request.
type MergedBump struct {
	Number  int
	Title   string
	URL     string
	HeadRef string
	// NodeID is the GraphQL id revertPullRequest takes.
	NodeID string
}

// RevertPR is the pull request that reverts a bump.
type RevertPR struct {
	Number int
	URL    string
	// Existing: it was already open, nothing was created.
	Existing bool
}

// MergedBumpPR reports the merged same-repo Renovate PR that sha belongs
// to (GET /repos/{o}/{r}/commits/{sha}/pulls). Needs `pull_requests: read`.
func (c *Client) MergedBumpPR(ctx context.Context, installationID int64, owner, repo, sha string) (MergedBump, bool, error) {
	if c == nil {
		return MergedBump{}, false, errors.New("github client not configured")
	}
	gh, err := c.installationAPI(installationID)
	if err != nil {
		return MergedBump{}, false, err
	}
	return mergedBumpPR(ctx, gh, owner, repo, sha)
}

func mergedBumpPR(ctx context.Context, gh *gogithub.Client, owner, repo, sha string) (MergedBump, bool, error) {
	prs, _, err := gh.PullRequests.ListPullRequestsWithCommit(ctx, owner, repo, sha, &gogithub.ListOptions{PerPage: 100})
	if err != nil {
		return MergedBump{}, false, fmt.Errorf("github: pull requests of %s/%s@%.7s: %w", owner, repo, sha, err)
	}
	for _, p := range prs {
		head := p.GetHead()
		// A fork can name its branch renovate/ too; only kuso's Renovate
		// pushes bump branches to the repo itself.
		if p.MergedAt == nil || !kube.IsBumpBranch(head.GetRef()) || head.GetRepo().GetFullName() != p.GetBase().GetRepo().GetFullName() {
			continue
		}
		return MergedBump{Number: p.GetNumber(), Title: p.GetTitle(), URL: p.GetHTMLURL(), HeadRef: head.GetRef(), NodeID: p.GetNodeID()}, true, nil
	}
	return MergedBump{}, false, nil
}

// RevertBumpPR opens a pull request reverting pr, or returns the one
// already open. The token is scoped to the repo with contents and
// pull_requests write, what revertPullRequest needs to push its branch.
func (c *Client) RevertBumpPR(ctx context.Context, installationID int64, owner, repo string, pr MergedBump, body string) (RevertPR, error) {
	if c == nil {
		return RevertPR{}, errors.New("github client not configured")
	}
	tok, err := c.MintRepoPushToken(ctx, installationID, owner, repo)
	if err != nil {
		return RevertPR{}, err
	}
	gh := gogithub.NewClient(&http.Client{Timeout: apiTimeout}).WithAuthToken(tok)
	if c.baseURL != "" {
		if ec, err := gh.WithEnterpriseURLs(c.baseURL, c.baseURL); err == nil {
			gh = ec
		}
	}
	return revertBumpPR(ctx, gh, owner, repo, pr, body)
}

// revertTitle is the title GitHub itself gives a revert.
func revertTitle(pr MergedBump) string { return `Revert "` + pr.Title + `"` }

// revertPRPages bounds the search for an open revert.
const revertPRPages = 5

func revertBumpPR(ctx context.Context, gh *gogithub.Client, owner, repo string, pr MergedBump, body string) (RevertPR, error) {
	if pr.NodeID == "" {
		return RevertPR{}, fmt.Errorf("github: revert #%d: no node id", pr.Number)
	}
	if found, ok, err := openRevertPR(ctx, gh, owner, repo, pr); err != nil || ok {
		return found, err
	}
	return createRevertPR(ctx, gh, pr, body)
}

// openRevertPR finds an open PR that reverts pr: on GitHub's revert branch
// (revert-<n>-<head>) or titled like GitHub titles a revert.
func openRevertPR(ctx context.Context, gh *gogithub.Client, owner, repo string, pr MergedBump) (RevertPR, bool, error) {
	branch := fmt.Sprintf("revert-%d-", pr.Number)
	title := revertTitle(pr)
	opts := &gogithub.PullRequestListOptions{State: "open", ListOptions: gogithub.ListOptions{PerPage: 100}}
	for page := 0; page < revertPRPages; page++ {
		prs, resp, err := gh.PullRequests.List(ctx, owner, repo, opts)
		if err != nil {
			return RevertPR{}, false, fmt.Errorf("github: list open pull requests of %s/%s: %w", owner, repo, err)
		}
		for _, p := range prs {
			if strings.HasPrefix(p.GetHead().GetRef(), branch) || strings.HasPrefix(p.GetTitle(), title) {
				return RevertPR{Number: p.GetNumber(), URL: p.GetHTMLURL(), Existing: true}, true, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return RevertPR{}, false, nil
}

const revertMutation = `mutation($id: ID!, $title: String, $body: String) {
  revertPullRequest(input: {pullRequestId: $id, title: $title, body: $body}) {
    revertPullRequest { number url }
  }
}`

type revertResponse struct {
	Data struct {
		RevertPullRequest *struct {
			RevertPullRequest *struct {
				Number int    `json:"number"`
				URL    string `json:"url"`
			} `json:"revertPullRequest"`
		} `json:"revertPullRequest"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func createRevertPR(ctx context.Context, gh *gogithub.Client, pr MergedBump, body string) (RevertPR, error) {
	req, err := gh.NewRequest(http.MethodPost, graphqlURL(gh.BaseURL), map[string]any{
		"query":     revertMutation,
		"variables": map[string]string{"id": pr.NodeID, "title": revertTitle(pr), "body": body},
	})
	if err != nil {
		return RevertPR{}, fmt.Errorf("github: revert #%d: %w", pr.Number, err)
	}
	var out revertResponse
	if _, err := gh.Do(ctx, req, &out); err != nil {
		return RevertPR{}, fmt.Errorf("github: revert #%d: %w", pr.Number, err)
	}
	if len(out.Errors) > 0 {
		msgs := make([]string, 0, len(out.Errors))
		for _, e := range out.Errors {
			msgs = append(msgs, e.Message)
		}
		return RevertPR{}, fmt.Errorf("github: revert #%d: %s", pr.Number, strings.Join(msgs, "; "))
	}
	if out.Data.RevertPullRequest == nil || out.Data.RevertPullRequest.RevertPullRequest == nil {
		return RevertPR{}, fmt.Errorf("github: revert #%d: no pull request in the response", pr.Number)
	}
	got := out.Data.RevertPullRequest.RevertPullRequest
	return RevertPR{Number: got.Number, URL: got.URL}, nil
}

// graphqlURL is the GraphQL endpoint next to a REST base: api.github.com
// serves it at /graphql, GitHub Enterprise at /api/graphql.
func graphqlURL(rest *url.URL) string {
	u := *rest
	if strings.HasSuffix(u.Path, "/api/v3/") {
		u.Path = strings.TrimSuffix(u.Path, "v3/") + "graphql"
	} else {
		u.Path = "/graphql"
	}
	return u.String()
}
