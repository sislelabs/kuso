package builds

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
)

// PromotionSource is the build behind the image an environment runs.
type PromotionSource struct {
	Build string
	// CrossBranch: the target deploys another branch, so this is code a
	// push to its own branch would not have put there.
	CrossBranch bool
	Branch      string
}

// OrForce is how a refusal a forced promotion would skip says so; a caller
// that may not force has it dropped.
const OrForce = ", or force the promotion"

// CheckPromotable decides whether the build from runs may be moved to to
// as it is. A pull request's build never may: anyone who can open a PR
// wrote it. A build whose image has from's build-time values baked in may
// not unless force.
func (s *Service) CheckPromotable(ctx context.Context, project string, from, to *kube.KusoEnvironment, force bool) (*PromotionSource, error) {
	img := from.Spec.Image
	name := from.Annotations[annPromotedBuild]
	builtFor := from.Spec.Service
	if img != nil && img.Tag != "" && name == "" {
		inherited, err := s.inheritedBuild(ctx, project, from)
		if err != nil {
			return nil, err
		}
		if inherited != "" {
			name, builtFor = inherited, from.Annotations[annGroupSource]
		}
	}
	if img == nil || img.Tag == "" || name == "" {
		group := envGroupName(from, from.Spec.Service)
		short := kube.ServiceShort(project, cmp.Or(from.Annotations[annGroupSource], from.Spec.Service))
		return nil, fmt.Errorf("%w: %s runs no kuso build; build it first: kuso build trigger %s %s --env %s --follow", ErrInvalid, group, project, short, group)
	}
	b, err := s.Kube.GetKusoBuild(ctx, from.Namespace, name)
	archived := apierrors.IsNotFound(err)
	if err != nil && !archived {
		return nil, fmt.Errorf("get build: %w", err)
	}
	var tag string
	switch {
	case !archived:
		// Builds from before a rename name the service as it was then.
		sameImage := b.Spec.Image != nil && b.Spec.Image.Repository == img.Repository && b.Spec.Image.Tag == img.Tag
		if b.Spec.Project != project || b.Spec.Service != builtFor && !sameImage {
			return nil, fmt.Errorf("%w: build %s", ErrNotFound, name)
		}
		if b.Spec.Image != nil {
			tag = b.Spec.Image.Tag
		}
	case s.RecordLookup != nil:
		rec, ok, lerr := s.RecordLookup.GetBuildImage(ctx, project, name)
		if lerr != nil {
			return nil, fmt.Errorf("get build record: %w", lerr)
		}
		if !ok || rec.PreviewEnv == nil {
			return nil, fmt.Errorf("%w: kuso did not record where build %s came from; rebuild the commit instead", ErrInvalid, name)
		}
		tag = rec.Tag
		b = &kube.KusoBuild{}
		b.Spec.Branch = rec.Branch
		b.Annotations = map[string]string{AnnPreviewEnv: *rec.PreviewEnv, AnnPreviewPR: rec.PreviewPR}
	default:
		return nil, fmt.Errorf("%w: build %s no longer exists; rebuild the commit instead", ErrInvalid, name)
	}
	if b.Annotations[AnnPreviewEnv] != "" || b.Annotations[AnnPreviewPR] != "" {
		return nil, fmt.Errorf("%w: build %s was made for a pull request; a pull request's image can't be promoted (merge it and deploy the branch)", ErrForbidden, name)
	}
	if tag != img.Tag {
		return nil, fmt.Errorf("%w: %s runs image tag %s, which is not what its recorded build %s produced", ErrInvalid, envGroupName(from, from.Spec.Service), img.Tag, name)
	}
	if !force {
		if archived {
			return nil, fmt.Errorf("%w: build %s is too old for kuso to know which build-time values are in its image; rebuild the commit"+OrForce, ErrInvalid, name)
		}
		diff, derr := s.bakedDifferences(ctx, project, b, to)
		if derr != nil {
			return nil, derr
		}
		if len(diff) > 0 {
			return nil, fmt.Errorf("%w: the image was built with values %s does not use (%s), so it can't move there unchanged; rebuild for %s"+OrForce+" if the image doesn't contain them",
				ErrInvalid, envGroupName(to, to.Spec.Service), strings.Join(diff, ", "), envGroupName(to, to.Spec.Service))
		}
	}
	defaultBranch := s.defaultBranchIn(ctx, to.Namespace, project, to.Spec.Service)
	return &PromotionSource{Build: name, Branch: b.Spec.Branch, CrossBranch: !promotionBranchMatches(b.Spec.Branch, to.Spec.Branch, defaultBranch)}, nil
}

// inheritedBuild is the build behind the image an env-group copy was
// created with: until it builds its own, a copy runs its source service's
// image, and that image's build is recorded on the source, not the copy.
// "" when from is no copy or no live build of the source made its image.
func (s *Service) inheritedBuild(ctx context.Context, project string, from *kube.KusoEnvironment) (string, error) {
	source := from.Annotations[annGroupSource]
	if source == "" {
		return "", nil
	}
	// Not only the source's: builds from before a rename name it as it was.
	list, err := s.Kube.ListKusoBuildsByLabels(ctx, from.Namespace, map[string]string{kube.LabelProject: project})
	if err != nil {
		return "", fmt.Errorf("list builds of %s: %w", source, err)
	}
	for i := range list {
		b := &list[i]
		if b.Spec.Project == project && b.Spec.Image != nil && b.Spec.Image.Repository == from.Spec.Image.Repository && b.Spec.Image.Tag == from.Spec.Image.Tag {
			return b.Name, nil
		}
	}
	return "", nil
}

// bakedDifferences names the build-time inputs of b that a build for to
// would have had another value for. Secret-backed inputs only ever reach a
// build as mounts, and PublicEnv values are substituted at pod start, so
// neither is in the image.
func (s *Service) bakedDifferences(ctx context.Context, project string, b *kube.KusoBuild, to *kube.KusoEnvironment) ([]string, error) {
	svc, err := s.Kube.GetOwnedService(ctx, to.Namespace, project, to.Spec.Service)
	if err != nil {
		return nil, fmt.Errorf("get service: %w", err)
	}
	vars, args := to.Spec.EnvVars, buildArgsFor(svc, to)
	if kube.IsProductionEnv(to) {
		vars, args = svc.Spec.EnvVars, svc.Spec.BuildArgs
	}
	var out []string
	for _, k := range b.Spec.PublicEnv {
		if !slices.Contains(to.Spec.PublicEnv, k) {
			out = append(out, k)
		}
	}
	diff := func(have, want map[string]string) {
		for k := range maps.Keys(have) {
			if v, ok := want[k]; !ok || v != have[k] {
				out = append(out, k)
			}
		}
		for k := range maps.Keys(want) {
			if _, ok := have[k]; !ok {
				out = append(out, k)
			}
		}
	}
	want, err := s.resolveBuildEnv(ctx, to.Namespace, vars)
	if err != nil {
		return nil, err
	}
	diff(bakedLiterals(b.Spec.BuildEnv, b.Spec.PublicEnv), bakedLiterals(want, b.Spec.PublicEnv))
	diff(b.Spec.BuildArgs, args)
	sort.Strings(out)
	return slices.Compact(out), nil
}

func bakedLiterals(env map[string]string, public []string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		if !IsBuildEnvSecretRef(v) && !IsBuildSecretLiteral(k, v) && !slices.Contains(public, k) {
			out[k] = v
		}
	}
	return out
}

// FollowImage moves what runs a service's image without an env of its own
// to choose it: the fromService workers of the same environment, and on
// production the service's crons. build is "" for an image kuso did not
// build. The environment already moved: what did not follow is in the error,
// and following again (deploying the same image) is safe.
func (s *Service) FollowImage(ctx context.Context, env *kube.KusoEnvironment, img kube.KusoImage, build string) error {
	project, ns := env.Spec.Project, env.Namespace
	short := strings.TrimPrefix(env.Spec.Service, project+"-")
	log := slog.Default()
	var errs []error
	if kube.IsProductionEnv(env) {
		if err := s.repointCrons(ctx, ns, project, short, img, log); err != nil {
			errs = append(errs, fmt.Errorf("repoint crons of %s: %w", short, err))
		}
	}
	svcs, err := s.Kube.ListProjectServices(ctx, ns, project)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("list services: %w", err))...)
	}
	group := envGroupName(env, env.Spec.Service)
	for i := range svcs {
		if svcs[i].Spec.Project != project || svcs[i].Spec.FromService != short {
			continue
		}
		workerShort := strings.TrimPrefix(svcs[i].Name, project+"-")
		worker, err := s.resolveEnv(ctx, ns, project, workerShort, group)
		if errors.Is(err, ErrNotFound) {
			continue // the worker doesn't run in this environment
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		err = s.followSource(ctx, ns, worker.Name, env.Name, img, build)
		switch {
		case errors.Is(err, kube.ErrAbortRetry):
		case errors.Is(err, errEnvMovedOn):
			log.Info("follow image: the environment moved on meanwhile; leaving the worker to that deploy", "env", worker.Name, "tag", img.Tag)
			continue
		case err != nil:
			errs = append(errs, fmt.Errorf("update worker %s: %w", worker.Name, err))
			continue
		}
		if kube.IsProductionEnv(worker) {
			if err := s.repointCrons(ctx, ns, project, workerShort, img, log); err != nil {
				errs = append(errs, fmt.Errorf("repoint crons of %s: %w", workerShort, err))
			}
		}
	}
	return errors.Join(errs...)
}

// followSource puts the worker env on img, the image source runs, unless
// source runs another one by now (errEnvMovedOn) or the worker already has
// it (kube.ErrAbortRetry). Source is read inside the write, so of two follows
// finishing out of order the older one loses; the worker is dated with the
// source's deploy, so a build older than that can't take it back either.
func (s *Service) followSource(ctx context.Context, ns, worker, source string, img kube.KusoImage, build string) error {
	_, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, worker, func(e *kube.KusoEnvironment) error {
		src, err := s.Kube.GetKusoEnvironment(ctx, ns, source)
		if err != nil {
			return err
		}
		if src.Spec.Image == nil || src.Spec.Image.TagRef() != img.TagRef() {
			return errEnvMovedOn
		}
		deployed := time.Now()
		if t, err := time.Parse(time.RFC3339Nano, src.Annotations[kube.AnnPromotedAt]); err == nil {
			deployed = t
		}
		if kube.DeployedSince(e, deployed) {
			return errEnvMovedOn
		}
		if e.Spec.Image != nil && e.Spec.Image.Ref() == img.Ref() {
			return kube.ErrAbortRetry
		}
		pinned := img
		e.Spec.Image = &pinned
		e.Spec.WaitScript = kube.CurrentWaitScript
		if build != "" {
			if e.Annotations == nil {
				e.Annotations = map[string]string{}
			}
			e.Annotations[annPromotedBuild] = build
		}
		kube.StampPromotedAt(e, deployed)
		return nil
	})
	return err
}
