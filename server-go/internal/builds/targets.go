package builds

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"kuso/server/internal/kube"
)

// ResolveEnv finds the env a restart or rollback naming env acts on.
func (s *Service) ResolveEnv(ctx context.Context, project, service, env string) (*kube.KusoEnvironment, error) {
	return s.resolveEnv(ctx, s.nsFor(ctx, project), project, service, env)
}

// EnvTarget is kube.ServiceEnvTarget in the project's namespace.
func (s *Service) EnvTarget(ctx context.Context, project, service, env string) (string, string) {
	if s == nil || s.Kube == nil {
		return service, env
	}
	return s.Kube.ServiceEnvTarget(ctx, s.nsFor(ctx, project), project, service, env)
}

// CreateTargets returns the env labels a build made from req could promote
// to, plus "production" when it could repoint production's crons or join
// production's promotion wave. It errs towards listing too many.
func (s *Service) CreateTargets(ctx context.Context, project, service string, req CreateBuildRequest) ([]string, error) {
	ns := s.nsFor(ctx, project)
	defaultBranch := s.defaultBranchOf(ctx, project, service)
	b := &kube.KusoBuild{}
	b.Spec.Project, b.Spec.Service, b.Spec.Branch = project, project+"-"+service, req.Branch
	if req.Env != "" {
		e, err := s.resolveEnv(ctx, ns, project, service, req.Env)
		if err != nil {
			return nil, err
		}
		b.Spec.Branch = envBranch(e, defaultBranch)
		if e.Spec.Kind == "preview" {
			b.Annotations = map[string]string{AnnPreviewEnv: e.Name}
			if e.Spec.PullRequest != nil {
				b.Annotations[AnnPreviewPR] = strconv.Itoa(e.Spec.PullRequest.Number)
			}
		}
	}
	if b.Spec.Branch == "" {
		b.Spec.Branch = defaultBranch
	}
	return s.targetLabels(ctx, ns, b, req.Ref != "")
}

// BuildTargets is CreateTargets for an existing build. waves adds the
// promotion wave, which matters for changing a build but not reading it.
func (s *Service) BuildTargets(ctx context.Context, project, service, build string, waves bool) ([]string, error) {
	ns := s.nsFor(ctx, project)
	b, err := s.Kube.GetKusoBuild(ctx, ns, build)
	if err != nil {
		return nil, fmt.Errorf("get build: %w", err)
	}
	if !buildOwnedBy(b, project, service) {
		return nil, fmt.Errorf("%w: build %s", ErrNotFound, build)
	}
	return s.targetLabels(ctx, ns, b, waves && shaRE.MatchString(b.Spec.Ref) && !isBranchHeadBuild(b))
}

func (s *Service) targetLabels(ctx context.Context, ns string, b *kube.KusoBuild, wave bool) ([]string, error) {
	project, fqn := b.Spec.Project, b.Spec.Service
	short := strings.TrimPrefix(fqn, project+"-")
	svc, err := s.Kube.GetOwnedService(ctx, ns, project, fqn)
	if err != nil {
		return nil, fmt.Errorf("get service: %w", err)
	}
	svcs, err := s.Kube.ListProjectServices(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	consumers := map[string]bool{}
	for i := range svcs {
		if svcs[i].Spec.FromService == short && kube.ServiceOwnedBy(&svcs[i], project) {
			consumers[svcs[i].Name] = true
		}
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	defaultBranch := s.defaultBranchIn(ctx, ns, project, fqn)
	preview := b.Annotations[AnnPreviewEnv] != ""
	var out []string
	for i := range envs {
		e := &envs[i]
		if !promotionBranchMatches(b.Spec.Branch, e.Spec.Branch, defaultBranch) {
			continue
		}
		own := e.Spec.Service == fqn
		if (own || consumers[e.Spec.Service]) && previewPromotionAllowed(b, e, own) {
			out = append(out, e.Labels[kube.LabelEnv])
		}
		// Builds of one commit and branch across the project's services
		// hold each other back (promotionHoldVerdict).
		if wave && !preview && kube.IsProductionEnv(e) {
			out = append(out, "production")
		}
	}
	// promoteToCrons follows the default branch, not the env. A clone's
	// crons are the clone's own; any other service's are production's.
	if g := svc.Labels[kube.LabelEnv]; !preview && b.Spec.Branch == defaultBranch && (g == "" || g == "production") {
		out = append(out, "production")
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
