package github

import (
	"context"
	"errors"
	"fmt"

	gogithub "github.com/google/go-github/v66/github"
)

// GitHub lists at most 3000 files for a pull request; a PR at the cap may
// change more.
const prFilesCap = 3000

// ErrPRFilesTruncated: the PR changes more files than GitHub lists.
var ErrPRFilesTruncated = errors.New("github: pull request file list truncated")

// PullRequestFiles lists every path PR #number changes against its base,
// renamed files under both names. Needs the App's pull_requests: read.
func (c *Client) PullRequestFiles(ctx context.Context, installationID int64, owner, repo string, number int) ([]string, error) {
	if c == nil {
		return nil, errors.New("github client not configured")
	}
	gh, err := c.installationAPI(installationID)
	if err != nil {
		return nil, err
	}
	return listPRFiles(ctx, gh, owner, repo, number)
}

func listPRFiles(ctx context.Context, gh *gogithub.Client, owner, repo string, number int) ([]string, error) {
	var out []string
	seen := 0
	opts := &gogithub.ListOptions{PerPage: 100}
	for {
		files, resp, err := gh.PullRequests.ListFiles(ctx, owner, repo, number, opts)
		if err != nil {
			return nil, fmt.Errorf("github: list files of %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, f := range files {
			seen++
			out = append(out, f.GetFilename())
			if prev := f.GetPreviousFilename(); prev != "" {
				out = append(out, prev)
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		if seen >= prFilesCap {
			break
		}
		opts.Page = resp.NextPage
	}
	if seen >= prFilesCap {
		return nil, ErrPRFilesTruncated
	}
	return out, nil
}
