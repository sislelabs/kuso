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
	// DeployHook: the service's deploy hook asks, on CI's authority.
	DeployHook bool `json:"-"`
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
	if !svc.Spec.RegistryImage() {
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
	img := kube.KusoImage{Repository: repository, Tag: tag, PullPolicy: base.PullPolicy, PullSecret: base.PullSecret, Digest: digest}
	if !req.AllowExec && !req.DeployHook {
		if err := s.requireRanInProduction(ctx, project, svc, cur, img, imageGate{pinned: digest != ""}); err != nil {
			return nil, err
		}
	}
	if digest == "" {
		if digest, err = s.resolveDigest(ctx, cur, &img, req.SkipImageCheck); err != nil {
			return nil, err
		}
	}
	if digest != "" {
		img.Digest, img.DigestRef = digest, img.TagRef()
	}
	opts := deployOpts{own: true}
	if !req.AllowExec {
		opts.ifRepository = repository
	}
	return s.deployImage(ctx, project, svc, cur, img, opts)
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
	return res.Digest, s.setImageArchs(ctx, env.Spec.Project, img, login)
}

type deployOpts struct {
	// own takes a non-production env off later service-wide image changes.
	own bool
	// follow puts the env back on service-wide image changes.
	follow bool
	// ifRepository is the repository the env must still be on, "" for any.
	ifRepository string
	// build names the kuso build the image came from.
	build string
	// from is the environment a promotion takes it from.
	from string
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
	// would leave them naming different images. Other replicas are kept apart
	// by deciding everything from what each write itself reads.
	mu := s.lockService(project, short)
	defer mu.Unlock()
	group := envGroupOf(cur)
	out := &DeployImageResult{Service: short, Environment: group, Image: img.TagRef(), Digest: img.Digest, Build: opts.build}
	ctx, scope := s.beginRevision(ctx)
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
	before := "none"
	asked := time.Now().UTC()
	_, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, cur.Namespace, cur.Name, func(e *kube.KusoEnvironment) error {
		out.Pending, out.Unchanged = false, false
		if repo := envRepository(e); opts.ifRepository != "" && repo != "" && repo != opts.ifRepository {
			return fmt.Errorf("%w: the environment was moved to %s meanwhile", ErrConflict, repo)
		}
		if e.Spec.Image != nil && e.Spec.Image.Repository != "" {
			before = e.Spec.Image.TagRef()
		}
		switch {
		case opts.follow:
			delete(e.Annotations, kube.AnnOwnImage)
		case opts.own && !primary:
			setAnn(e, kube.AnnOwnImage, "true")
		}
		if out.Unchanged = sameImage(e.Spec.Image, &img); out.Unchanged {
			if e.Spec.PendingImage != nil {
				// Takes back what was waiting, and what was built before.
				kube.StampPromotedAt(e, time.Now())
			}
			kube.ClearPendingImage(e)
			return nil
		}
		delete(e.Annotations, imagerelease.AnnFailedImage)
		delete(e.Annotations, imagerelease.AnnFailedAttempts)
		delete(e.Annotations, imagerelease.AnnFailedAt)
		if e.Spec.Release != nil && len(e.Spec.Release.Command) > 0 {
			out.Pending = true
			kube.SetPendingImage(e, &img, opts.build, time.Now())
			return nil
		}
		e.Spec.Image = &img
		e.Spec.WaitScript = kube.CurrentWaitScript
		kube.ClearPendingImage(e)
		if opts.build != "" {
			setAnn(e, kube.AnnPromotedBuild, opts.build)
		}
		kube.StampPromotedAt(e, time.Now())
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("set env image: %w", err)
	}
	if primary && svc.Spec.RegistryImage() {
		if err := s.serviceImageFromEnv(ctx, svc, cur, asked); err != nil {
			return nil, fmt.Errorf("the environment has the image, but the service's own was not set: %w", err)
		}
	}
	if !out.Unchanged {
		s.recordEnvImage(ctx, scope, project, cur, group, before, opts.from, img)
	}
	// Unchanged too: deploying the same image again is how what did not
	// follow last time is retried.
	if !out.Pending && s.Promotions != nil {
		if err := s.Promotions.FollowImage(ctx, cur, img, opts.build); err != nil {
			return nil, fmt.Errorf("%w: %w", builds.ErrFollowersBehind, err)
		}
	}
	return out, nil
}

// serviceImageFromEnv gives a service the image its own env was last
// deployed with. It reads the env inside the service write, so of two
// deploys the one whose env write won is also the one the service names.
// Without the propagation marker: the deploy is that env's only.
func (s *Service) serviceImageFromEnv(ctx context.Context, svc *kube.KusoService, env *kube.KusoEnvironment, asked time.Time) error {
	for range 5 {
		moved, err := s.setServiceImageFromEnv(ctx, svc, env, asked)
		if err != nil || !moved {
			return err
		}
	}
	return fmt.Errorf("%w: the environment's image keeps changing; try again", ErrConflict)
}

// setServiceImageFromEnv also reports that the env moved on after it was read:
// a deploy of what the service named writes no service, so nothing made this
// write fail.
func (s *Service) setServiceImageFromEnv(ctx context.Context, svc *kube.KusoService, env *kube.KusoEnvironment, asked time.Time) (moved bool, err error) {
	var read string
	wrote := false
	_, err = s.Kube.UpdateKusoServiceWithRetry(ctx, env.Namespace, svc.Name, func(live *kube.KusoService) error {
		wrote = false
		e, err := s.Kube.GetKusoEnvironment(ctx, env.Namespace, env.Name)
		if err != nil {
			return err
		}
		read = e.ResourceVersion
		// A service-wide change saved after the deploy was asked for is on
		// its way to the env and newer; one saved before is not.
		if p := readPropagation(live); p.covers(e.Name) && p.changed().Image && p.savedAt().After(asked) {
			return nil
		}
		img := e.Spec.PendingImage
		if img == nil {
			img = e.Spec.Image
		}
		if img == nil || sameTag(live.Spec.Image, img) {
			return nil
		}
		next := kube.KusoImage{Repository: img.Repository, Tag: img.Tag, PullSecret: img.PullSecret}
		if live.Spec.Image != nil {
			next.PullPolicy = live.Spec.Image.PullPolicy
		}
		next.SetArchs(img.RunsOn())
		live.Spec.Image = &next
		wrote = true
		return nil
	})
	if err != nil || !wrote {
		return false, err
	}
	now, err := s.Kube.GetKusoEnvironment(ctx, env.Namespace, env.Name)
	if err != nil {
		return false, err
	}
	return now.ResourceVersion != read, nil
}

func envRepository(e *kube.KusoEnvironment) string {
	for _, img := range []*kube.KusoImage{e.Spec.Image, e.Spec.PendingImage} {
		if img != nil && img.Repository != "" {
			return img.Repository
		}
	}
	return ""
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
	// The service's image may change while this looks it up and writes it,
	// and until the write the env is not one a service-wide change reaches.
	for attempt := 0; ; attempt++ {
		if !svc.Spec.RegistryImage() || svc.Spec.Image == nil || svc.Spec.Image.Repository == "" {
			return nil, fmt.Errorf("%w: %s has no image of its own to follow", ErrInvalid, service)
		}
		img := *svc.Spec.Image
		img.Digest, img.DigestRef = "", ""
		img.SetArchs(nil)
		if img.Digest, err = s.resolveDigest(ctx, cur, &img, true); err != nil {
			return nil, err
		}
		if img.Digest != "" {
			img.DigestRef = img.TagRef()
		}
		out, err := s.deployImage(ctx, project, svc, cur, img, deployOpts{follow: true})
		if err != nil {
			return nil, err
		}
		if svc, err = s.Kube.GetKusoService(ctx, cur.Namespace, svc.Name); err != nil {
			return nil, fmt.Errorf("re-read service: %w", err)
		}
		if sameTag(svc.Spec.Image, &img) {
			return out, nil
		}
		if attempt == 3 {
			return nil, fmt.Errorf("%w: the service's image keeps changing; try again", ErrConflict)
		}
	}
}

func (s *Service) recordEnvImage(ctx context.Context, scope *revisionScope, project string, cur *kube.KusoEnvironment, group, before, from string, img kube.KusoImage) {
	snap := revisionSnapshot{Op: revOpEnvImage, From: from, Image: &kube.KusoImage{Repository: img.Repository, Tag: img.Tag, Digest: img.Digest, DigestRef: img.DigestRef}}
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
