package builds

import (
	"context"
	"fmt"
	"log/slog"

	"kuso/server/internal/kube"
)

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
	bound := kube.BoundGithubRepoID(proj.Annotations, repoURL)
	if own {
		bound = kube.BoundGithubRepoID(svc.Annotations, repoURL)
	}
	if bound != 0 && bound != id {
		return "", fmt.Errorf("%w: github.com/%s is not the repository this service was set up with: that one was renamed, moved or deleted, and another has its name. Set the service's repository again (or the project's default one, if it uses that) to build from the new one", ErrInvalid, name)
	}
	if bound == 0 && kube.GithubFullName("https://github.com/"+fullName) == name {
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
