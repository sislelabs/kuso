package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"kuso/server/internal/builds"
	"kuso/server/internal/gitforge"
	ghpkg "kuso/server/internal/github"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// githubBuildBridge satisfies builds.CommitStatusReporter,
// builds.CIChecker and builds.GitLabCIChecker over the GitHub App client
// and the GitLab API, keeping builds/ free of a github import (same
// layering as notifyAdapter).
//
// Late-bound: startSingletons (and so the build poller) can start before
// the GitHub config block runs, so the client sits in an atomic pointer
// and the bridge reports unavailable until set is called.
type githubBuildBridge struct {
	cli atomic.Pointer[ghpkg.Client]
	ci  atomic.Pointer[ghpkg.CachedCIChecker]
	// glCI caches GitLab verdicts; the cache's owner/repo slots carry the
	// repo URL and the token (see gitlabVerdicts).
	glCI *ghpkg.CachedCIChecker
	once sync.Once
}

// gitlabVerdicts is the CIVerdictSource behind githubBuildBridge.glCI.
type gitlabVerdicts struct{}

func (gitlabVerdicts) CommitCIVerdict(ctx context.Context, _ int64, repoURL, token, sha string) (ghpkg.CIVerdict, error) {
	g, err := gitforge.NewGitLab(repoURL, token)
	if err != nil {
		return ghpkg.CIVerdict{}, err
	}
	return g.CIVerdict(ctx, sha)
}

func (g *githubBuildBridge) set(c *ghpkg.Client) {
	if c == nil {
		return
	}
	g.ci.Store(ghpkg.NewCachedCIChecker(c))
	g.cli.Store(c)
}

func (g *githubBuildBridge) Available() bool { return g.cli.Load() != nil }

// PostCommitStatus is a no-op without a GitHub App: reporting success
// lets the poller record the state instead of retrying forever.
func (g *githubBuildBridge) PostCommitStatus(ctx context.Context, s builds.CommitStatus) error {
	if s.Provider == kube.ProviderGitLab {
		gl, err := gitforge.NewGitLab(s.RepoURL, s.Token)
		if err != nil {
			return err
		}
		err = gl.PostStatus(ctx, s.SHA, ghpkg.CommitStatusInput{
			State: s.State, Context: s.Context, Description: s.Description, TargetURL: notify.AbsoluteURL(s.TargetPath),
		})
		if gitforge.IsUnauthorized(err) {
			// A deploy token can clone but not post; retrying won't help.
			return nil
		}
		return err
	}
	c := g.cli.Load()
	if c == nil {
		return nil
	}
	return c.PostCommitStatus(ctx, s.InstallationID, s.Owner, s.Repo, s.SHA, ghpkg.CommitStatusInput{
		State:       s.State,
		Context:     s.Context,
		Description: s.Description,
		TargetURL:   notify.AbsoluteURL(s.TargetPath),
	})
}

func (g *githubBuildBridge) CheckCI(ctx context.Context, installationID int64, owner, repo, sha string) (builds.CIVerdict, error) {
	ci := g.ci.Load()
	if ci == nil {
		return builds.CIVerdict{}, errors.New("github app not configured")
	}
	v, err := ci.Check(ctx, installationID, owner, repo, sha)
	if err != nil {
		return builds.CIVerdict{}, err
	}
	return builds.CIVerdict{State: builds.CIState(v.State), Failed: v.Failed, NoChecks: v.NoChecks}, nil
}

func (g *githubBuildBridge) CheckGitLabCI(ctx context.Context, repoURL, token, sha string) (builds.CIVerdict, error) {
	g.once.Do(func() { g.glCI = ghpkg.NewCachedCIChecker(gitlabVerdicts{}) })
	v, err := g.glCI.Check(ctx, 0, repoURL, token, sha)
	if gitforge.IsUnauthorized(err) {
		return builds.CIVerdict{}, fmt.Errorf("%w: %v", builds.ErrCIUnreadable, err)
	}
	if err != nil {
		return builds.CIVerdict{}, err
	}
	return builds.CIVerdict{State: builds.CIState(v.State), Failed: v.Failed, NoChecks: v.NoChecks}, nil
}
