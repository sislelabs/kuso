package github

import (
	"context"
	"errors"
	"fmt"
	"strings"

	gogithub "github.com/google/go-github/v66/github"
)

// CompareResult is the commits and files between two commits.
type CompareResult struct {
	Commits []CompareCommit
	Files   []string
}

type CompareCommit struct {
	SHA, Message, Author string
}

// CompareCommits lists what base..head adds (up to 100 commits and the
// files GitHub returns with them). Needs `contents: read`.
func (c *Client) CompareCommits(ctx context.Context, installationID int64, owner, repo, base, head string) (CompareResult, error) {
	if c == nil {
		return CompareResult{}, errors.New("github client not configured")
	}
	gh, err := c.installationAPI(installationID)
	if err != nil {
		return CompareResult{}, err
	}
	return compareCommits(ctx, gh, owner, repo, base, head)
}

func compareCommits(ctx context.Context, gh *gogithub.Client, owner, repo, base, head string) (CompareResult, error) {
	cmp, _, err := gh.Repositories.CompareCommits(ctx, owner, repo, base, head, &gogithub.ListOptions{PerPage: 100})
	if err != nil {
		return CompareResult{}, fmt.Errorf("github: compare %.7s...%.7s: %w", base, head, err)
	}
	var out CompareResult
	for _, cm := range cmp.Commits {
		msg, _, _ := strings.Cut(cm.GetCommit().GetMessage(), "\n")
		author := cm.GetAuthor().GetLogin()
		if author == "" {
			author = cm.GetCommit().GetAuthor().GetName()
		}
		out.Commits = append(out.Commits, CompareCommit{SHA: cm.GetSHA(), Message: msg, Author: author})
	}
	for _, f := range cmp.Files {
		out.Files = append(out.Files, f.GetFilename())
	}
	return out, nil
}

// reportCommentPages bounds the search for the comment to edit.
const reportCommentPages = 10

// UpsertPRComment keeps one comment on the pull request: the first that
// contains marker is edited to body, else body is posted. Needs the App
// permission `issues: write` (or `pull_requests: write`).
func (c *Client) UpsertPRComment(ctx context.Context, installationID int64, owner, repo string, number int, marker, body string) error {
	if c == nil {
		return errors.New("github client not configured")
	}
	gh, err := c.installationAPI(installationID)
	if err != nil {
		return err
	}
	return upsertPRComment(ctx, gh, owner, repo, number, marker, body)
}

func upsertPRComment(ctx context.Context, gh *gogithub.Client, owner, repo string, number int, marker, body string) error {
	opts := &gogithub.IssueListCommentsOptions{ListOptions: gogithub.ListOptions{PerPage: 100}}
	for page := 0; page < reportCommentPages; page++ {
		comments, resp, err := gh.Issues.ListComments(ctx, owner, repo, number, opts)
		if err != nil {
			return fmt.Errorf("github: list comments on %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, cm := range comments {
			if strings.Contains(cm.GetBody(), marker) {
				if cm.GetBody() == body {
					return nil
				}
				if _, _, err := gh.Issues.EditComment(ctx, owner, repo, cm.GetID(), &gogithub.IssueComment{Body: gogithub.String(body)}); err != nil {
					return fmt.Errorf("github: edit comment on %s/%s#%d: %w", owner, repo, number, err)
				}
				return nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	if _, _, err := gh.Issues.CreateComment(ctx, owner, repo, number, &gogithub.IssueComment{Body: gogithub.String(body)}); err != nil {
		return fmt.Errorf("github: comment on %s/%s#%d: %w", owner, repo, number, err)
	}
	return nil
}
