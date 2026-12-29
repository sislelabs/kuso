package builds

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
)

// CloneSource is what a sandbox checks out of a service: its repository,
// the branch its production deploys, and for a private repository the same
// credential a build of it clones with. A GitHub token is minted for that
// one repository with contents:read only.
type CloneSource struct {
	URL           string
	DefaultBranch string
	Token         string
	// User goes with Token in HTTP basic auth.
	User string
}

// CloneSource resolves the repository of project/service the way a build
// does.
func (s *Service) CloneSource(ctx context.Context, project, service string) (CloneSource, error) {
	ns := s.nsFor(ctx, project)
	svc, err := s.Kube.GetOwnedService(ctx, ns, project, project+"-"+service)
	if kube.IsNotFoundOrNotOwned(err) {
		return CloneSource{}, fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
	}
	if err != nil {
		return CloneSource{}, fmt.Errorf("get service: %w", err)
	}
	proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if apierrors.IsNotFound(err) {
		return CloneSource{}, fmt.Errorf("%w: project %s", ErrNotFound, project)
	}
	if err != nil {
		return CloneSource{}, fmt.Errorf("get project: %w", err)
	}
	url := ""
	if svc.Spec.Repo != nil {
		url = svc.Spec.Repo.URL
	}
	if url == "" && proj.Spec.DefaultRepo != nil {
		url = proj.Spec.DefaultRepo.URL
	}
	if url == "" {
		return CloneSource{}, fmt.Errorf("%w: service %s has no repository", ErrInvalid, service)
	}
	if err := ValidateRepoURL(url); err != nil {
		return CloneSource{}, fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	out := CloneSource{URL: NormalizeRepoURL(url), DefaultBranch: EffectiveDefaultBranch(proj, svc), User: "x-access-token"}
	if kube.RepoProviderForRef(svc.Spec.Repo) == kube.ProviderGitLab {
		out.User = "oauth2"
	}
	if svc.Spec.Repo != nil && svc.Spec.Repo.TokenSecret != "" {
		login, err := s.readRepoLogin(ctx, ns, svc.Spec.Repo.TokenSecret)
		if err != nil {
			return CloneSource{}, err
		}
		out.Token = login.Token
		if login.User != "" {
			out.User = login.User
		}
	}
	owner, repo := splitGithubURL(out.URL)
	id := GithubInstallationID(proj, svc)
	if owner != "" && id == 0 && s.InstallResolver != nil {
		if got, err := s.InstallResolver.ResolveInstallationForRepo(ctx, owner, repo); err == nil {
			id = got
		}
	}
	if out.URL, err = s.identifyRepo(ctx, ns, proj, svc, id, out.URL); err != nil {
		return CloneSource{}, err
	}
	owner, repo = splitGithubURL(out.URL)
	if owner == "" || id == 0 || s.Tokens == nil {
		return out, nil
	}
	rs, ok := s.Tokens.(RepoScopedTokenMinter)
	if !ok {
		return CloneSource{}, fmt.Errorf("mint clone token: cannot scope a token to %s/%s", owner, repo)
	}
	out.User = "x-access-token"
	if out.Token, err = rs.MintRepoScopedToken(ctx, id, owner, repo); err != nil {
		return CloneSource{}, fmt.Errorf("mint repo-scoped token: %w", err)
	}
	return out, nil
}
