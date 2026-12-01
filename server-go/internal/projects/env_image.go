package projects

import (
	"context"
	"fmt"
	"strings"

	"kuso/server/internal/kube"
	"kuso/server/internal/registryauth"
)

const revOpEnvImage = "environment.image"

// resolveServiceEnv finds project/service's env CR for env, which is the
// env-group label the UI sends ("production", "staging", "preview-pr-7")
// or the CR suffix. Empty means production.
func (s *Service) resolveServiceEnv(ctx context.Context, ns, project, service, env string) (*kube.KusoEnvironment, error) {
	if env == "" {
		env = "production"
	}
	short := kube.ServiceShort(project, service)
	fqn := project + "-" + short
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project, labelService: short})
	if err != nil {
		return nil, fmt.Errorf("list envs for %s/%s: %w", project, short, err)
	}
	for i := range envs {
		if envs[i].Spec.Service != fqn {
			continue
		}
		if envs[i].Labels[labelEnv] == env || envs[i].Name == envCRNameFor(project, short, env) {
			return &envs[i], nil
		}
	}
	return nil, fmt.Errorf("%w: environment %q of %s/%s", ErrNotFound, env, project, short)
}

// SetEnvironmentImage rolls ONE environment of a runtime=image service back
// to repository:tag, leaving every other env alone. With a release hook the
// image waits in pendingImage for the hook, like propagation does.
func (s *Service) SetEnvironmentImage(ctx context.Context, project, service, env, repository, tag string) error {
	return s.rollbackEnvImage(ctx, project, service, env, kube.KusoImage{Repository: repository, Tag: tag})
}

func (s *Service) rollbackEnvImage(ctx context.Context, project, service, env string, img kube.KusoImage) error {
	img.Repository = strings.TrimSpace(img.Repository)
	img.Tag = strings.TrimSpace(img.Tag)
	if img.Repository == "" {
		return fmt.Errorf("%w: image repository is required", ErrInvalid)
	}
	if img.Tag == "" {
		img.Tag = "latest"
	}
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return err
	}
	if err := kube.ServiceWritable(svc); err != nil {
		return err
	}
	if svc.Spec.Runtime != "image" {
		return fmt.Errorf("%w: %s builds from source; roll back to a build instead", ErrInvalid, service)
	}
	if registryauth.ForeignRepo(project, img.Repository) && (svc.Spec.Image == nil || svc.Spec.Image.Repository != img.Repository) {
		return fmt.Errorf("%w: %s", ErrInvalid, registryauth.ForeignRepoReason("image repository", project))
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	cur, err := s.resolveServiceEnv(ctx, ns, project, service, env)
	if err != nil {
		return err
	}
	// Keep the pull policy and registry credential the env runs with.
	if base := cur.Spec.Image; base != nil {
		img.PullPolicy, img.PullSecret = base.PullPolicy, base.PullSecret
	} else if svc.Spec.Image != nil {
		img.PullPolicy, img.PullSecret = svc.Spec.Image.PullPolicy, svc.Spec.Image.PullSecret
	}
	_, err = s.deployImage(ctx, project, svc, cur, img, deployOpts{rollback: true})
	return err
}
