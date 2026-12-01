package projects

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/builds"
	"kuso/server/internal/imagecheck"
	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/registryauth"
)

var (
	// ErrForbidden is a request the caller's project role doesn't cover.
	ErrForbidden = errors.New("projects: forbidden")
	// ErrImageMissing: the registry says the tag does not exist.
	ErrImageMissing = errors.New("projects: image not found")
	// ErrImageBlocked: the vulnerability gate refuses the image.
	ErrImageBlocked = errors.New("projects: image blocked by the vulnerability gate")
)

// ImageResolver looks an image up in its registry (imagecheck.Resolver).
type ImageResolver interface {
	Resolve(ctx context.Context, repository, tag string, dockerConfig []byte) imagecheck.Result
}

// DeployImageRequest deploys one image to one environment.
type DeployImageRequest struct {
	// Tag is a tag, or "<tag>@sha256:…" to name an exact manifest.
	Tag string `json:"tag"`
	// Repository is the environment's own one when empty.
	Repository string `json:"repository,omitempty"`
	// SkipImageCheck deploys a tag the registry says is missing.
	SkipImageCheck bool `json:"skipImageCheck,omitempty"`

	// AllowExec: the caller may point the service at another repository
	// (project admin). Set by the handler, never from the body.
	AllowExec bool `json:"-"`
}

// DeployImageResult is what an image deploy or promotion did.
type DeployImageResult struct {
	Service     string `json:"service"`
	Environment string `json:"environment"`
	Image       string `json:"image"`
	Digest      string `json:"digest,omitempty"`
	Build       string `json:"build,omitempty"`
	// Pending: the image waits for the environment's release hook.
	Pending bool `json:"pending,omitempty"`
	// Unchanged: the environment already runs exactly this image.
	Unchanged bool `json:"unchanged,omitempty"`
	// ScanPending: a vulnerability scan of the image was queued and has no
	// result yet, so nothing gated this deploy.
	ScanPending bool `json:"scanPending,omitempty"`
}

// splitTag splits "<tag>@sha256:…".
func splitTag(in string) (tag, digest string, err error) {
	tag, digest, pinned := strings.Cut(strings.TrimSpace(in), "@")
	if pinned && !imagecheck.ValidDigest(digest) {
		return "", "", fmt.Errorf("%w: digest must look like sha256:<64 hex characters>", ErrInvalid)
	}
	if tag == "" {
		return "", "", fmt.Errorf("%w: image tag is required", ErrInvalid)
	}
	return tag, digest, nil
}

// ResolveDeployEnv finds the env CR `service --env env` names, following an
// env group to its clone ("web --env staging" is web-staging).
func (s *Service) ResolveDeployEnv(ctx context.Context, project, service, env string) (*kube.KusoEnvironment, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	e, err := s.Kube.ResolveServiceEnv(ctx, ns, project, kube.ServiceShort(project, service), env)
	if errors.Is(err, kube.ErrEnvNotFound) {
		return nil, fmt.Errorf("%w: environment %q of %s/%s", ErrNotFound, env, project, service)
	}
	return e, err
}

// DeployEnvImage points one environment of a runtime=image service at a tag
// and leaves the others alone. A non-production environment deployed this
// way stops following the service's image; production's image stays the
// service's own, so the service spec moves with it.
func (s *Service) DeployEnvImage(ctx context.Context, project, service, env string, req DeployImageRequest) (*DeployImageResult, error) {
	tag, digest, err := splitTag(req.Tag)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(req.Repository)
	if err := validateServiceImageSpec(&ServiceImageSpec{Repository: repository, Tag: tag}); err != nil {
		return nil, err
	}
	cur, err := s.ResolveDeployEnv(ctx, project, service, env)
	if err != nil {
		return nil, err
	}
	svc, err := s.GetService(ctx, project, kube.ServiceShort(project, cur.Spec.Service))
	if err != nil {
		return nil, err
	}
	if svc.Spec.Runtime != "image" {
		return nil, fmt.Errorf("%w: %s builds from source; deploy a build or promote another environment's image", ErrInvalid, service)
	}
	base := cur.Spec.Image
	if base == nil || base.Repository == "" {
		base = cur.Spec.PendingImage
	}
	if base == nil || base.Repository == "" {
		base = svc.Spec.Image
	}
	if base == nil {
		base = &kube.KusoImage{}
	}
	if repository == "" {
		repository = base.Repository
	}
	if repository != base.Repository && !req.AllowExec {
		return nil, fmt.Errorf("%w: deploying from another repository (%s, the environment runs %s) requires the project admin role; a tag of the same repository does not", ErrForbidden, repository, base.Repository)
	}
	if repository != base.Repository && registryauth.ForeignRepo(project, repository) {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, registryauth.ForeignRepoReason("image repository", project))
	}
	img := kube.KusoImage{Repository: repository, Tag: tag, PullPolicy: base.PullPolicy, PullSecret: base.PullSecret}
	if digest == "" {
		if digest, err = s.resolveDigest(ctx, cur, &img, req.SkipImageCheck); err != nil {
			return nil, err
		}
	}
	if digest != "" {
		img.Digest, img.DigestRef = digest, img.TagRef()
	}
	return s.deployImage(ctx, project, svc, cur, img, deployOpts{own: true})
}

func (s *Service) resolveDigest(ctx context.Context, env *kube.KusoEnvironment, img *kube.KusoImage, skipCheck bool) (string, error) {
	if s.Images == nil {
		return "", nil
	}
	var login []byte
	if img.PullSecret != "" && s.Kube.Clientset != nil {
		sec, err := s.Kube.Clientset.CoreV1().Secrets(env.Namespace).Get(ctx, img.PullSecret, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return "", fmt.Errorf("get registry credential %s: %w", img.PullSecret, err)
		}
		if err == nil {
			login = sec.Data[corev1.DockerConfigJsonKey]
		}
	}
	res := s.Images.Resolve(ctx, img.Repository, img.Tag, login)
	if res.Status == imagecheck.NotFound && !skipCheck {
		return "", fmt.Errorf("%w: %s (nothing was changed; skip the check to set it anyway)", ErrImageMissing, res.Detail)
	}
	return res.Digest, nil
}

type deployOpts struct {
	// own takes a non-production env off later service-wide image changes.
	own bool
	// build names the kuso build the image came from.
	build string
	// rollback: the vulnerability gate never keeps an env on a broken image.
	rollback bool
}

// deployImage writes img onto env, behind its release hook when it has one.
func (s *Service) deployImage(ctx context.Context, project string, svc *kube.KusoService, cur *kube.KusoEnvironment, img kube.KusoImage, opts deployOpts) (*DeployImageResult, error) {
	if cur.Spec.Kind == "preview" || addons.IsPreviewEnv(cur) {
		return nil, fmt.Errorf("%w: a preview environment's image comes from its pull request", ErrInvalid)
	}
	short := kube.ServiceShort(project, svc.Name)
	// The service spec and the env are two writes; another deploy in between
	// would leave them naming different images.
	mu := s.lockService(project, short)
	defer mu.Unlock()
	group := envGroupOf(cur)
	out := &DeployImageResult{Service: short, Environment: group, Image: img.TagRef(), Digest: img.Digest, Build: opts.build}
	ctx, scope := s.beginRevision(ctx)
	hook := cur.Spec.Release != nil && len(cur.Spec.Release.Command) > 0
	if s.ImageGate != nil && !opts.rollback && !sameImage(cur.Spec.Image, &img) {
		v, err := s.ImageGate.Check(ctx, builds.VulnGateRequest{
			Project: project, Service: short, Image: gateRef(&img), Since: time.Now(), PullSecret: gatePullSecret(cur, &img),
		})
		switch {
		case err != nil:
			return nil, fmt.Errorf("vulnerability gate: %w", err)
		case v.Decision == builds.VulnBlock:
			return nil, fmt.Errorf("%w: %s", ErrImageBlocked, v.Message)
		}
		out.ScanPending = v.Decision == builds.VulnPending
	}
	primary := primaryEnv(cur)
	if primary && svc.Spec.Runtime == "image" && !sameTag(svc.Spec.Image, &img) {
		// Without the propagation marker: this deploy is production's only.
		if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, cur.Namespace, svc.Name, func(live *kube.KusoService) error {
			next := kube.KusoImage{Repository: img.Repository, Tag: img.Tag, PullSecret: img.PullSecret}
			if live.Spec.Image != nil {
				next.PullPolicy = live.Spec.Image.PullPolicy
			}
			live.Spec.Image = &next
			return nil
		}); err != nil {
			return nil, fmt.Errorf("set service image: %w", err)
		}
	}
	before := "none"
	_, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, cur.Namespace, cur.Name, func(e *kube.KusoEnvironment) error {
		if e.Spec.Image != nil && e.Spec.Image.Repository != "" {
			before = e.Spec.Image.TagRef()
		}
		if opts.own && !primary {
			setAnn(e, kube.AnnOwnImage, "true")
		}
		out.Unchanged = sameImage(e.Spec.Image, &img)
		if out.Unchanged {
			e.Spec.PendingImage = nil
			delete(e.Annotations, kube.AnnPendingBuild)
			return nil
		}
		delete(e.Annotations, imagerelease.AnnFailedImage)
		delete(e.Annotations, imagerelease.AnnFailedAttempts)
		delete(e.Annotations, imagerelease.AnnFailedAt)
		if hook {
			e.Spec.PendingImage = &img
			delete(e.Annotations, kube.AnnPendingBuild)
			if opts.build != "" {
				setAnn(e, kube.AnnPendingBuild, opts.build)
			}
			return nil
		}
		e.Spec.Image = &img
		e.Spec.PendingImage = nil
		delete(e.Annotations, kube.AnnPendingBuild)
		if opts.build != "" {
			setAnn(e, kube.AnnPromotedBuild, opts.build)
		}
		kube.StampPromotedAt(e, time.Now())
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("set env image: %w", err)
	}
	out.Pending = hook && !out.Unchanged
	if out.Unchanged {
		return out, nil
	}
	if !hook && s.Promotions != nil {
		s.Promotions.FollowImage(ctx, cur, img, opts.build)
	}
	s.recordEnvImage(ctx, scope, project, cur, group, before, img)
	return out, nil
}

// FollowServiceImage puts an environment back on the service's image.
func (s *Service) FollowServiceImage(ctx context.Context, project, service, env string) (*DeployImageResult, error) {
	cur, err := s.ResolveDeployEnv(ctx, project, service, env)
	if err != nil {
		return nil, err
	}
	svc, err := s.GetService(ctx, project, kube.ServiceShort(project, cur.Spec.Service))
	if err != nil {
		return nil, err
	}
	if svc.Spec.Runtime != "image" || svc.Spec.Image == nil || svc.Spec.Image.Repository == "" {
		return nil, fmt.Errorf("%w: %s has no image of its own to follow", ErrInvalid, service)
	}
	img := *svc.Spec.Image
	img.Digest, img.DigestRef = "", ""
	if img.Digest, err = s.resolveDigest(ctx, cur, &img, true); err != nil {
		return nil, err
	}
	if img.Digest != "" {
		img.DigestRef = img.TagRef()
	}
	out, err := s.deployImage(ctx, project, svc, cur, img, deployOpts{})
	if err != nil {
		return nil, err
	}
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, cur.Namespace, cur.Name, func(e *kube.KusoEnvironment) error {
		delete(e.Annotations, kube.AnnOwnImage)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("clear env image marker: %w", err)
	}
	return out, nil
}

func (s *Service) recordEnvImage(ctx context.Context, scope *revisionScope, project string, cur *kube.KusoEnvironment, group, before string, img kube.KusoImage) {
	snap := revisionSnapshot{Op: revOpEnvImage, Image: &kube.KusoImage{Repository: img.Repository, Tag: img.Tag, Digest: img.Digest, DigestRef: img.DigestRef}}
	if svcPrefix := cur.Spec.Service + "-"; strings.HasPrefix(cur.Name, svcPrefix) {
		snap.Service = strings.TrimPrefix(cur.Spec.Service, project+"-")
		snap.Env = strings.TrimPrefix(cur.Name, svcPrefix)
	} else {
		snap.Informational = true
	}
	scope.record(ctx, project, "environment", strings.TrimPrefix(cur.Name, project+"-"),
		fmt.Sprintf("env %s: image %s → %s", group, before, img.TagRef()), snap)
	// The service's own image moved with it, so its history says so too.
	if primaryEnv(cur) {
		snap.Informational = true
		scope.record(ctx, project, "service", strings.TrimPrefix(cur.Spec.Service, project+"-"),
			fmt.Sprintf("image %s → %s (%s)", before, img.TagRef(), group), snap)
	}
}

// primaryEnv is the env a service's own image belongs to: production, or an
// env-group clone's only env.
func primaryEnv(e *kube.KusoEnvironment) bool {
	return kube.IsProductionEnv(e) || e.Name == e.Spec.Service+"-production"
}

func envGroupOf(e *kube.KusoEnvironment) string {
	if g := e.Labels[labelEnv]; g != "" {
		return g
	}
	return strings.TrimPrefix(e.Name, e.Spec.Service+"-")
}

func sameTag(a, b *kube.KusoImage) bool {
	return a != nil && b != nil && a.TagRef() == b.TagRef()
}

func sameImage(a, b *kube.KusoImage) bool {
	return a != nil && b != nil && a.Ref() == b.Ref() && a.PullSecret == b.PullSecret
}

func gateRef(img *kube.KusoImage) string {
	if img.Digest != "" {
		return img.Repository + "@" + img.Digest
	}
	return img.TagRef()
}

func gatePullSecret(env *kube.KusoEnvironment, img *kube.KusoImage) string {
	if img.PullSecret == "" {
		return ""
	}
	return env.Namespace + "/" + img.PullSecret
}

func setAnn(e *kube.KusoEnvironment, key, value string) {
	if e.Annotations == nil {
		e.Annotations = map[string]string{}
	}
	e.Annotations[key] = value
}
