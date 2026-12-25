package incidents

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// tokenMinter mints a short-lived GitHub App token restricted to ONE repo
// with contents:write + pull_requests:write. Satisfied by
// *github.Client.MintRepoPushToken (injected so the resolver is testable
// without a real GitHub App). Never the installation-wide minter: a
// prompt-injected agent holding an installation token could push to every
// repo the App is installed on, and kuso auto-deploys default branches.
type tokenMinter interface {
	MintRepoPushToken(ctx context.Context, installationID int64, owner, repo string) (string, error)
}

// GithubRepoResolver resolves an incident's repo coordinates + a push token
// for the implement phase. It reads the project's KusoService CR (repo URL +
// installation id), falling back to the project-level GitHub installation id,
// and mints a token. Implements incidents.RepoResolver.
type GithubRepoResolver struct {
	Kube      *kube.Client
	Tokens    tokenMinter
	Namespace string // home namespace where the CRs live (e.g. "kuso")
}

// Resolve implements RepoResolver.
func (g *GithubRepoResolver) Resolve(ctx context.Context, in db.Incident) (RepoInfo, error) {
	if g.Kube == nil {
		return RepoInfo{}, fmt.Errorf("incidents: repo resolver has no kube client")
	}
	if in.Project == "" || in.Service == "" {
		// node.unreachable and project-less incidents have no repo to fix.
		return RepoInfo{}, fmt.Errorf("incident %s has no project/service repo", in.ID)
	}
	home := g.Namespace
	if home == "" {
		home = "kuso"
	}
	proj, err := g.Kube.GetKusoProject(ctx, home, in.Project)
	if err != nil {
		return RepoInfo{}, fmt.Errorf("get project %s: %w", in.Project, err)
	}
	ns := cmp.Or(proj.Spec.Namespace, home)
	svcCR := in.Project + "-" + in.Service
	svc, err := g.Kube.GetKusoService(ctx, ns, svcCR)
	if err != nil {
		return RepoInfo{}, fmt.Errorf("get service CR %s: %w", svcCR, err)
	}
	// The same fallbacks as a build.
	repoURL := ""
	if svc.Spec.Repo != nil {
		repoURL = svc.Spec.Repo.URL
	}
	if repoURL == "" && proj.Spec.DefaultRepo != nil {
		repoURL = proj.Spec.DefaultRepo.URL
	}
	if repoURL == "" {
		return RepoInfo{}, fmt.Errorf("service %s has no repo configured", svcCR)
	}
	owner, name, err := parseGitHubURL(repoURL)
	if err != nil {
		return RepoInfo{}, err
	}
	branch := builds.EffectiveDefaultBranch(proj, svc)

	// Installation id: service-level overrides project-level.
	instID := int64(0)
	if svc.Spec.Github != nil {
		instID = svc.Spec.Github.InstallationID
	}
	if instID == 0 && proj.Spec.GitHub != nil {
		instID = proj.Spec.GitHub.InstallationID
	}

	// The agent must not get, or push to, a repository that only took over
	// the name of the one the service was set up with.
	if li, ok := g.Tokens.(builds.RepoIdentifier); ok {
		if bound := builds.BoundRepoID(proj, svc, repoURL); bound != 0 {
			id, fullName, err := li.LookupRepo(ctx, instID, owner, name)
			if err != nil {
				return RepoInfo{}, fmt.Errorf("check the repository of %s: %w", svcCR, err)
			}
			if id != bound {
				return RepoInfo{}, fmt.Errorf("github.com/%s/%s is not the repository service %s was set up with", owner, name, svcCR)
			}
			if kube.ValidGithubFullName(fullName) {
				owner, name, _ = strings.Cut(fullName, "/")
			}
		}
	}

	info := RepoInfo{Owner: owner, Name: name, DefaultBranch: branch}
	if g.Tokens != nil && instID > 0 {
		tok, terr := g.Tokens.MintRepoPushToken(ctx, instID, owner, name)
		if terr != nil {
			return info, fmt.Errorf("mint git token (installation %d): %w", instID, terr)
		}
		info.GitToken = tok
	}
	return info, nil
}

// parseGitHubURL extracts owner + repo from a GitHub URL. Tolerates the
// common forms: https://github.com/o/r(.git), git@github.com:o/r(.git).
func parseGitHubURL(url string) (owner, repo string, err error) {
	s := strings.TrimSpace(url)
	s = strings.TrimSuffix(s, ".git")
	// Normalize scp-like git@host:owner/repo to host/owner/repo.
	if i := strings.Index(s, "@"); i >= 0 {
		s = s[i+1:]
		s = strings.Replace(s, ":", "/", 1)
	}
	// Strip scheme.
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	// Now host/owner/repo... — take the two segments after the host.
	parts := strings.Split(strings.Trim(s, "/"), "/")
	if len(parts) < 3 {
		return "", "", fmt.Errorf("not a github owner/repo URL: %q", url)
	}
	// Defence in depth: only github.com. The agent's git token is a GitHub
	// App installation token; we never hand it to a non-github host even if
	// a KusoService CR was misconfigured (or tampered) with another host.
	if !strings.EqualFold(parts[0], "github.com") {
		return "", "", fmt.Errorf("only github.com repos are supported, got host %q", parts[0])
	}
	owner, repo = parts[1], parts[2]
	if owner == "" || repo == "" {
		return "", "", fmt.Errorf("empty owner/repo in URL: %q", url)
	}
	return owner, repo, nil
}
