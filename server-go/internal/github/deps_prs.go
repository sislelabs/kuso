package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v66/github"
	"golang.org/x/sync/errgroup"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// Bump PR states.
const (
	BumpGreen   = "green"
	BumpRed     = "red"
	BumpWaiting = "waiting"
	// BumpUnchecked: nothing ran on the PR (no CI, no preview), so nothing
	// vouches for it. Not green, or an agent would merge it untested.
	BumpUnchecked = "unchecked"
)

// BumpPR is one open Renovate PR and where its checks stand.
type BumpPR struct {
	Project  string    `json:"project"`
	Repo     string    `json:"repo"`
	Number   int       `json:"number"`
	Title    string    `json:"title"`
	URL      string    `json:"url"`
	HeadRef  string    `json:"headRef"`
	SHA      string    `json:"sha"`
	Major    bool      `json:"major"`
	State    string    `json:"state"`
	Reason   string    `json:"reason,omitempty"`
	OpenedAt time.Time `json:"openedAt"`
}

// bumpPRPages caps the open-PR listing; Renovate's own prConcurrentLimit
// keeps a repo far below 500 open bumps.
const bumpPRPages = 5

// bumpStateReads bounds how many PRs of one repo are read at once: each
// costs two requests, one after the other. A fleet listing reads several
// repos at a time, and GitHub allows 100 concurrent requests.
const bumpStateReads = 5

// ListBumpPRs lists owner/repo's open Renovate PRs with the state of their
// head commit's checks. Project is left for the caller to fill.
func (c *Client) ListBumpPRs(ctx context.Context, installationID int64, owner, repo string) ([]BumpPR, error) {
	if c == nil {
		return nil, errors.New("github client not configured")
	}
	gh, err := c.installationAPI(installationID)
	if err != nil {
		return nil, err
	}
	return listBumpPRs(ctx, gh, owner, repo)
}

func listBumpPRs(ctx context.Context, gh *gogithub.Client, owner, repo string) ([]BumpPR, error) {
	var out []BumpPR
	opts := &gogithub.PullRequestListOptions{State: "open", ListOptions: gogithub.ListOptions{PerPage: 100}}
	for page := 0; page < bumpPRPages; page++ {
		prs, resp, err := gh.PullRequests.List(ctx, owner, repo, opts)
		if err != nil {
			return nil, fmt.Errorf("github: list pull requests for %s/%s: %w", owner, repo, err)
		}
		for _, p := range prs {
			head := p.GetHead().GetRef()
			if !kube.IsBumpBranch(head) {
				continue
			}
			out = append(out, BumpPR{
				Repo:     owner + "/" + repo,
				Number:   p.GetNumber(),
				Title:    p.GetTitle(),
				URL:      p.GetHTMLURL(),
				HeadRef:  head,
				SHA:      p.GetHead().GetSHA(),
				Major:    isMajorBump(p),
				OpenedAt: p.GetCreatedAt().Time,
			})
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(bumpStateReads)
	for i := range out {
		g.Go(func() (err error) {
			out[i].State, out[i].Reason, err = bumpState(ctx, gh, owner, repo, out[i].SHA)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

// isMajorBump: Renovate marks majors inconsistently across configs — a
// "major" label (when labels are set), "(major)" in the default PR title,
// or a renovate/major-<dep> branch when majors are grouped — so any one
// of them counts.
func isMajorBump(p *gogithub.PullRequest) bool {
	labels := make([]string, 0, len(p.Labels))
	for _, l := range p.Labels {
		labels = append(labels, l.GetName())
	}
	return majorBump(labels, p.GetTitle(), p.GetHead().GetRef())
}

func majorBump(labels []string, title, headRef string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, "major") {
			return true
		}
	}
	return strings.Contains(strings.ToLower(title), "(major)") ||
		strings.Contains(headRef, "/major-")
}

// bumpState reads every check run and commit status on sha, kuso's own
// included: a failing preview build or deploy check is what holds a bump.
func bumpState(ctx context.Context, gh *gogithub.Client, owner, repo, sha string) (state, reason string, err error) {
	pending, signals := false, 0
	opts := &gogithub.ListCheckRunsOptions{
		Filter:      gogithub.String("latest"),
		ListOptions: gogithub.ListOptions{PerPage: 100},
	}
	for page := 0; page < checkRunPages; page++ {
		res, resp, err := gh.Checks.ListCheckRunsForRef(ctx, owner, repo, sha, opts)
		if err != nil {
			return "", "", fmt.Errorf("github: list check runs for %s/%s@%.7s: %w", owner, repo, sha, err)
		}
		for _, run := range res.CheckRuns {
			signals++
			if run.GetStatus() != "completed" {
				pending = true
				continue
			}
			switch run.GetConclusion() {
			case "success", "neutral", "skipped":
			default:
				return BumpRed, firstNonEmpty(run.GetOutput().GetTitle(), run.GetName()), nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}

	combined, _, err := gh.Repositories.GetCombinedStatus(ctx, owner, repo, sha, &gogithub.ListOptions{PerPage: 100})
	if err != nil {
		return "", "", fmt.Errorf("github: combined status for %s/%s@%.7s: %w", owner, repo, sha, err)
	}
	kusoBuild, deployCheck := false, false
	for _, st := range combined.Statuses {
		signals++
		ctxName := st.GetContext()
		if strings.HasPrefix(ctxName, kusoContextPrefix) {
			switch {
			case strings.HasSuffix(ctxName, " deploy check"):
				deployCheck = true
			case strings.HasSuffix(ctxName, builds.BuildCheckContextSuffix):
				// The verdict on a service that gets no preview.
			default:
				kusoBuild = true
			}
		}
		switch st.GetState() {
		case "success":
		case "pending":
			pending = true
		default:
			return BumpRed, firstNonEmpty(st.GetDescription(), ctxName), nil
		}
	}
	// A green preview build with no deploy check yet hasn't been judged.
	if pending || (kusoBuild && !deployCheck) {
		return BumpWaiting, "", nil
	}
	if signals == 0 {
		return BumpUnchecked, "no CI or kuso preview ran on this PR", nil
	}
	return BumpGreen, "", nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
