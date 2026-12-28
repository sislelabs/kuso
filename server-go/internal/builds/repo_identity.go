package builds

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"kuso/server/internal/kube"
)

// identifyRepo asks GitHub what the service's repo URL stands for now and
// checks it (see checkRepoIdentity). A URL with a recorded id is always
// checked, any other one only where the App has to be able to read the repo.
func (s *Service) identifyRepo(ctx context.Context, ns string, proj *kube.KusoProject, svc *kube.KusoService, installationID int64, repoURL string) (string, error) {
	li, ok := s.RepoAccess.(RepoIdentifier)
	owner, repo, isGithub := strings.Cut(kube.GithubFullName(repoURL), "/")
	if !ok || !isGithub {
		return repoURL, nil
	}
	if BoundRepoID(proj, svc, repoURL) == 0 {
		// Credentials in the URL may reach what the App can't.
		if installationID == 0 || kube.RepoURLHasCredentials(repoURL) {
			return repoURL, nil
		}
	} else if installationID == 0 && s.InstallResolver != nil {
		// Asked without the App, GitHub calls a private repository missing.
		var err error
		if installationID, err = s.InstallResolver.ResolveInstallationForRepo(ctx, owner, repo); err != nil {
			return "", fmt.Errorf("find the GitHub App installation of %s/%s: %w", owner, repo, err)
		}
	}
	id, fullName, err := li.LookupRepo(ctx, installationID, owner, repo)
	if err != nil {
		return "", repoLookupError(owner, repo, err)
	}
	return s.checkRepoIdentity(ctx, ns, proj, svc, repoURL, id, fullName)
}

func repoLookupError(owner, repo string, err error) error {
	if errors.Is(err, ErrNoRepoAccess) {
		return fmt.Errorf("%w: github preflight failed for %s/%s: %w — install the kuso GitHub App on this repo's owner OR change the repo URL", ErrInvalid, owner, repo, err)
	}
	return fmt.Errorf("%w (%s/%s): %w", ErrGitHubUnavailable, owner, repo, err)
}

// BoundRepoID is the GitHub id recorded for repoURL on the service or
// project that holds it; 0 = none.
func BoundRepoID(proj *kube.KusoProject, svc *kube.KusoService, repoURL string) int64 {
	if svc.Spec.Repo != nil && svc.Spec.Repo.URL != "" {
		return kube.BoundGithubRepoID(svc.Annotations, repoURL)
	}
	return kube.BoundGithubRepoID(proj.Annotations, repoURL)
}

// checkRepoIdentity compares what GitHub has under the service's repo URL
// now (id, fullName) with the repository the URL was bound to, and refuses
// another one: after a rename or transfer anyone who owns the old name can
// create a repository there, and it must not run with the service's
// secrets. An unbound URL is bound. It returns the URL to clone, under the
// repository's present name.
func (s *Service) checkRepoIdentity(ctx context.Context, ns string, proj *kube.KusoProject, svc *kube.KusoService, repoURL string, id int64, fullName string) (string, error) {
	name := kube.GithubFullName(repoURL)
	if id == 0 || name == "" || !kube.ValidGithubFullName(fullName) {
		return repoURL, nil
	}
	own := svc.Spec.Repo != nil && svc.Spec.Repo.URL != ""
	bound := BoundRepoID(proj, svc, repoURL)
	if bound != 0 && bound != id {
		return "", fmt.Errorf("%w: github.com/%s is not the repository this service was set up with: that one was renamed, moved or deleted, and another has its name. To build from the new one, run `kuso project service set %s %s --repo` with the same URL (`kuso project update %s --repo` if it uses the project's default repository)", ErrInvalid, name, proj.Name, strings.TrimPrefix(svc.Name, proj.Name+"-"), proj.Name)
	}
	// Also when GitHub answered for a renamed repo under its old name: that
	// name can go to someone else next.
	if bound == 0 {
		var err error
		if own {
			_, err = s.Kube.UpdateKusoServiceWithRetry(ctx, ns, svc.Name, func(cur *kube.KusoService) error {
				if cur.Spec.Repo != nil && kube.BoundGithubRepoID(cur.Annotations, cur.Spec.Repo.URL) == 0 && kube.GithubFullName(cur.Spec.Repo.URL) == name {
					kube.BindGithubRepo(cur, cur.Spec.Repo.URL, id)
				}
				return nil
			})
		} else {
			_, err = s.Kube.UpdateKusoProjectWithRetry(ctx, s.Namespace, proj.Name, func(cur *kube.KusoProject) error {
				if cur.Spec.DefaultRepo != nil && kube.BoundGithubRepoID(cur.Annotations, cur.Spec.DefaultRepo.URL) == 0 && kube.GithubFullName(cur.Spec.DefaultRepo.URL) == name {
					kube.BindGithubRepo(cur, cur.Spec.DefaultRepo.URL, id)
				}
				return nil
			})
		}
		if err != nil {
			slog.Default().Warn("record the GitHub id of a repository", "project", proj.Name, "service", svc.Name, "repo", name, "err", err)
		}
	}
	return kube.RenameGithubRepo(repoURL, fullName), nil
}
