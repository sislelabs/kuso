package secretflow

import (
	"context"
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// submodules judges the repos a service write newly lets builds read as
// private submodules. Their files end up in an image, so naming one is
// reading it: it takes a caller who may use any repo, or one the project
// uses already. An entry carries its host (kube.SubmoduleRepos), so one that
// was allowed before stays the same repo wherever the service's own points.
func (g *guard) submodules(ctx context.Context, ns, project string, cur, next *unstructured.Unstructured) error {
	fresh, err := submodulesOf(next)
	if err != nil {
		return fmt.Errorf("check the private submodules: %w", err)
	}
	had, err := submodulesOf(cur)
	if err != nil {
		return fmt.Errorf("check the private submodules: %w", err)
	}
	fresh = slices.DeleteFunc(fresh, func(r string) bool { return slices.Contains(had, r) })
	c := callerOf(ctx)
	if len(fresh) == 0 || c.AnyRepo != nil && c.AnyRepo(ctx) {
		return nil
	}
	uses, err := g.projectRepos(ctx, ns, project)
	if err != nil {
		return fmt.Errorf("check the private submodules: %w", err)
	}
	for _, r := range fresh {
		if !uses[kube.RepoIdentity("https://"+r)] {
			return c.refused(&Refusal{Repo: fmt.Errorf(
				"%s isn't used by project %s yet; an instance admin or instance editor has to add it first", r, project)})
		}
	}
	return nil
}

func submodulesOf(service *unstructured.Unstructured) ([]string, error) {
	if service == nil {
		return nil, nil
	}
	list, _, err := unstructured.NestedStringSlice(service.Object, "spec", "repo", "privateSubmodules")
	return list, err
}

// projectRepos are the identities of the repos project builds from or was
// allowed as submodules.
func (g *guard) projectRepos(ctx context.Context, ns, project string) (map[string]bool, error) {
	out := map[string]bool{}
	add := func(url string) {
		if id := kube.RepoIdentity(url); id != "" {
			out[id] = true
		}
	}
	projs, err := g.kc.ListKusoProjects(ctx, "")
	if err != nil {
		return nil, err
	}
	for i := range projs {
		if projs[i].Name == project && projs[i].Spec.DefaultRepo != nil {
			add(projs[i].Spec.DefaultRepo.URL)
		}
	}
	svcs, err := g.kc.ListProjectServices(ctx, ns, project)
	if err != nil {
		return nil, err
	}
	for i := range svcs {
		if svcs[i].Spec.Project != project || svcs[i].Spec.Repo == nil {
			continue
		}
		add(svcs[i].Spec.Repo.URL)
		for _, r := range svcs[i].Spec.Repo.PrivateSubmodules {
			add("https://" + r)
		}
	}
	return out, nil
}
