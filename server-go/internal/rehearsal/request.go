package rehearsal

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
)

// ErrNotFound: the service, environment or build named in a Request
// doesn't exist.
var ErrNotFound = errors.New("not found")

// Request is a rehearsal someone asks for. Without Build or Image it
// rehearses what is waiting to be deployed.
type Request struct {
	// Build rehearses that build's image.
	Build string `json:"build,omitempty"`
	// Image rehearses this tag of the environment's image.
	Image string `json:"image,omitempty"`
	// Env names the environment whose data and variables are used;
	// production when empty.
	Env string `json:"env,omitempty"`
}

func (s *Service) namespace(ctx context.Context, project string) string {
	if s.Addons != nil && s.Addons.NSResolver != nil {
		return s.Addons.NSResolver.NamespaceFor(ctx, project)
	}
	return s.HomeNS
}

// Resolve finds the environment and image req names for a service (short
// name), and the build the image came from when there is one.
func (s *Service) Resolve(ctx context.Context, project, service string, req Request) (*kube.KusoEnvironment, *kube.KusoImage, string, error) {
	if req.Build != "" && req.Image != "" {
		return nil, nil, "", fmt.Errorf("%w: pass a build or an image tag, not both", errRefused)
	}
	env, err := s.Env(ctx, project, service, req.Env)
	if err != nil {
		return nil, nil, "", err
	}
	ns, fqn, from := env.Namespace, env.Spec.Service, orProduction(req.Env)
	switch {
	case req.Build != "":
		b, err := s.Kube.GetKusoBuild(ctx, ns, req.Build)
		if apierrors.IsNotFound(err) || (err == nil && (b.Spec.Service != fqn || b.Spec.Project != project)) {
			return nil, nil, "", fmt.Errorf("%w: build %s of %s", ErrNotFound, req.Build, service)
		}
		if err != nil {
			return nil, nil, "", fmt.Errorf("get build: %w", err)
		}
		if b.Spec.Image == nil || b.Spec.Image.Tag == "" {
			return nil, nil, "", fmt.Errorf("%w: build %s has no image yet", errRefused, req.Build)
		}
		return env, b.Spec.Image, b.Name, nil
	case req.Image != "":
		base := env.Spec.PendingImage
		if base == nil {
			base = env.Spec.Image
		}
		if base == nil || base.Repository == "" {
			return nil, nil, "", fmt.Errorf("%w: %s has no image repository to take tag %s from; pass a build instead", errRefused, env.Name, req.Image)
		}
		return env, &kube.KusoImage{Repository: base.Repository, Tag: req.Image, PullSecret: base.PullSecret}, "", nil
	}
	if p := env.Spec.PendingImage; p != nil && p.Tag != "" {
		return env, p, "", nil
	}
	builds, err := s.Kube.ListKusoBuildsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, nil, "", fmt.Errorf("list builds: %w", err)
	}
	var newest *kube.KusoBuild
	for i := range builds {
		b := &builds[i]
		if b.Spec.Service != fqn || b.Spec.Image == nil || b.Spec.Image.Tag == "" {
			continue
		}
		if newest == nil || b.CreationTimestamp.After(newest.CreationTimestamp.Time) {
			newest = b
		}
	}
	if newest == nil || (env.Spec.Image != nil && newest.Spec.Image.Ref() == env.Spec.Image.Ref()) {
		return nil, nil, "", fmt.Errorf("%w: nothing is waiting to be deployed to %s; pass a build or an image tag", errRefused, from)
	}
	return env, newest.Spec.Image, newest.Name, nil
}

// Env is the service's environment named from (production when empty),
// resolved the way every (service, env) route resolves it, so an env
// group's copy of a service is found by either name.
func (s *Service) Env(ctx context.Context, project, service, from string) (*kube.KusoEnvironment, error) {
	ns := s.namespace(ctx, project)
	e, err := s.Kube.ResolveServiceEnv(ctx, ns, project, kube.ServiceShort(project, service), from)
	if errors.Is(err, kube.ErrEnvNotFound) {
		return nil, fmt.Errorf("%w: %s has no %s environment", ErrNotFound, service, orProduction(from))
	}
	if err != nil {
		return nil, err
	}
	if e.Spec.Kind == "preview" {
		return nil, fmt.Errorf("%w: a preview has its own database already; rehearse production or an env group", errRefused)
	}
	if e.Namespace == "" {
		e.Namespace = ns
	}
	return e, nil
}

func orProduction(env string) string {
	if env == "" {
		return "production"
	}
	return env
}
