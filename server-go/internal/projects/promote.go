package projects

import (
	"context"
	"errors"
	"fmt"

	"kuso/server/internal/addons"
	"kuso/server/internal/builds"
	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/registryauth"
)

// PromoteRequest moves the image one environment runs to another.
type PromoteRequest struct {
	From string `json:"from"`
	// To is "production" when empty.
	To string `json:"to,omitempty"`
	// Force skips two checks: that the image ran healthy in From, and that
	// no build-time value of From is baked into it. Project admins only.
	Force bool `json:"force,omitempty"`

	// AllowExec: the caller may run other code with To's secrets (project
	// admin). Set by the handler, never from the body.
	AllowExec bool `json:"-"`
}

// annEnvGroupSource names the service an env-group clone was made from.
const annEnvGroupSource = "kuso.sislelabs.com/env-group-source-service"

// BuildPromotions checks the build behind a promoted image (builds.Service).
type BuildPromotions interface {
	CheckPromotable(ctx context.Context, project string, from, to *kube.KusoEnvironment, force bool) (*builds.PromotionSource, error)
	FollowImage(ctx context.Context, env *kube.KusoEnvironment, img kube.KusoImage, build string)
}

// PromoteImage deploys exactly the image From runs to To: same manifest, no
// rebuild, To's release hook first.
func (s *Service) PromoteImage(ctx context.Context, project, service string, req PromoteRequest) (*DeployImageResult, error) {
	if req.From == "" {
		return nil, fmt.Errorf("%w: name the environment to promote from", ErrInvalid)
	}
	if req.To == "" {
		req.To = "production"
	}
	if req.Force && !req.AllowExec {
		return nil, fmt.Errorf("%w: forcing a promotion requires the project admin role", ErrForbidden)
	}
	from, err := s.ResolveDeployEnv(ctx, project, service, req.From)
	if err != nil {
		return nil, err
	}
	to, err := s.ResolveDeployEnv(ctx, project, service, req.To)
	if err != nil {
		return nil, err
	}
	if src := from.Annotations[annEnvGroupSource]; from.Name == to.Name && src != "" {
		return nil, fmt.Errorf("%w: %s is %s's copy of %s; promote %s instead", ErrInvalid, service, req.From, kube.ServiceShort(project, src), kube.ServiceShort(project, src))
	}
	if from.Name == to.Name {
		return nil, fmt.Errorf("%w: %s and %s are the same environment", ErrInvalid, req.From, req.To)
	}
	if from.Spec.Kind == "preview" || addons.IsPreviewEnv(from) {
		return nil, fmt.Errorf("%w: a pull request preview can't be promoted; merge it and deploy the branch", ErrForbidden)
	}
	svc, err := s.GetService(ctx, project, kube.ServiceShort(project, to.Spec.Service))
	if err != nil {
		return nil, err
	}
	if svc.Spec.FromService != "" {
		return nil, fmt.Errorf("%w: %s runs %s's image; promote %s", ErrInvalid, service, svc.Spec.FromService, svc.Spec.FromService)
	}
	src := from.Spec.Image
	if src == nil || src.Repository == "" || src.Tag == "" {
		return nil, fmt.Errorf("%w: %s runs no image yet", ErrInvalid, req.From)
	}
	if from.Spec.PendingImage != nil {
		return nil, fmt.Errorf("%w: %s is waiting for its release hook to bring up %s; promote it once it runs", ErrConflict, req.From, from.Spec.PendingImage.TagRef())
	}
	if !req.Force && !imagerelease.RanLive(from, src.TagRef()) {
		return nil, fmt.Errorf("%w: %s has not been seen running healthy in %s yet; wait for its rollout, or force the promotion", ErrConflict, src.TagRef(), req.From)
	}
	// A tag pushed again is live under the same name while its new pods are
	// still coming up.
	if !req.Force && s.envRolloutPending(from.Namespace, from, nil) != "" {
		return nil, fmt.Errorf("%w: %s is still rolling out in %s; promote it once it is done", ErrConflict, src.TagRef(), req.From)
	}
	if registryauth.ForeignRepo(project, src.Repository) {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, registryauth.ForeignRepoReason("image.repository", project))
	}
	img := *src
	opts := deployOpts{from: envGroupOf(from)}
	if svc.Spec.Runtime == "image" {
		if cur := to.Spec.Image; cur != nil && cur.Repository != "" && cur.Repository != img.Repository && !req.AllowExec {
			return nil, fmt.Errorf("%w: %s runs %s and %s runs %s; promoting another repository requires the project admin role", ErrForbidden, req.To, cur.Repository, req.From, img.Repository)
		}
		opts.own = true
	} else {
		if s.Promotions == nil {
			return nil, fmt.Errorf("%w: builds are not available", ErrInvalid)
		}
		p, err := s.Promotions.CheckPromotable(ctx, project, from, to, req.Force)
		if err != nil {
			return nil, promotionErr(err)
		}
		if p.CrossBranch && !req.AllowExec {
			return nil, fmt.Errorf("%w: the build is from branch %q, which %s does not deploy; promoting across branches requires the project admin role", ErrForbidden, p.Branch, req.To)
		}
		opts.build = p.Build
	}
	return s.deployImage(ctx, project, svc, to, img, opts)
}

func promotionErr(err error) error {
	switch {
	case errors.Is(err, builds.ErrForbidden):
		return fmt.Errorf("%w: %w", ErrForbidden, err)
	case errors.Is(err, builds.ErrNotFound):
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	case errors.Is(err, builds.ErrInvalid):
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return err
}
