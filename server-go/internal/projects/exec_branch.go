package projects

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// Branch choices carry the same gate as the service's own repo.branch
// (SEC-1): the branch decides which code builds and runs with production's
// secrets, and a branch some environment deploys is one any editor may
// build (builds.TrackedBranchOnly).
const (
	ExecFieldProjectRepo   = "defaultRepo.url"
	ExecFieldProjectBranch = "defaultRepo.defaultBranch"
	ExecFieldProjectPath   = "defaultRepo.path"
	ExecFieldEnvBranch     = "environment branch"
	// A copy of a database in an environment's own addon can be read by
	// anyone who may open a tunnel there.
	ExecFieldEnvSeed = "seedFrom"
)

// ExecProjectFields returns the execution-bearing parts of the project's
// default repo that req would change. Every service without its own repo
// settings builds from these.
func ExecProjectFields(cur *kube.KusoRepoRef, req UpdateProjectRequest) []string {
	c := coalesce(cur)
	branch := branchOrMain(c.DefaultBranch)
	if req.ClearDefaultRepo || (req.DefaultRepo != nil && *req.DefaultRepo == (CreateProjectRepoSpec{})) {
		// Cleared, services fall back to the repo root of "main".
		var out []string
		if branch != branchOrMain("") {
			out = append(out, ExecFieldProjectBranch)
		}
		if normRepoPath(c.Path) != "" {
			out = append(out, ExecFieldProjectPath)
		}
		return out
	}
	if req.DefaultRepo == nil {
		return nil
	}
	var out []string
	if u := strings.TrimSpace(req.DefaultRepo.URL); u != "" && kube.RepoIdentity(u) != kube.RepoIdentity(c.URL) {
		out = append(out, ExecFieldProjectRepo)
	}
	if b := req.DefaultRepo.DefaultBranch; b != "" && b != branch {
		out = append(out, ExecFieldProjectBranch)
	}
	if req.DefaultRepo.Path != "" && normRepoPath(req.DefaultRepo.Path) != normRepoPath(c.Path) {
		out = append(out, ExecFieldProjectPath)
	}
	return out
}

// NewEnvExecFields returns ExecFieldEnvBranch when a new environment of
// service would put its secrets in front of a branch the service doesn't
// deploy yet. A preview doesn't count as deploying its branch: it runs
// without production's secrets. With ShareAddons the env also gets
// production's addons, so only production's branch qualifies. Seeding it
// with another environment's data is ExecFieldEnvSeed.
func (s *Service) NewEnvExecFields(ctx context.Context, project, service string, req CreateEnvRequest) ([]string, error) {
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	proj, err := s.Get(ctx, project)
	if err != nil {
		return nil, err
	}
	branch, err := newEnvBranch(proj, svc, req.Branch)
	if err != nil {
		return nil, err
	}
	branches, err := s.deployedBranches(ctx, project, svc, req.ShareAddons)
	if err != nil {
		return nil, err
	}
	var out []string
	if req.SeedFrom != "" {
		out = append(out, ExecFieldEnvSeed)
	}
	if !branches[branch] {
		out = append(out, ExecFieldEnvBranch)
	}
	return out, nil
}

// EnvGroupBranchExecFields is the same check for moving one service of an
// env-group to another branch. Moving it to production's branch is free.
func (s *Service) EnvGroupBranchExecFields(ctx context.Context, project, group, service, branch string) ([]string, error) {
	proj, err := s.Get(ctx, project)
	if err != nil {
		return nil, err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	envs, err := s.Kube.ListProjectEnvironments(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	src, err := s.GetService(ctx, project, service)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	// An environment of the service itself, not of a copy of it.
	if src != nil && (src.Labels[labelEnv] == "" || src.Labels[labelEnv] == "production") {
		if e := kube.FindServiceEnv(envs, project, src.Name, group); e != nil {
			branches, err := s.deployedBranches(ctx, project, src, true)
			if err != nil || branches[branch] || e.Spec.Branch == branch {
				return nil, err
			}
			return []string{ExecFieldEnvBranch}, nil
		}
	}
	clone, err := s.envGroupClone(ctx, project, group, service)
	if err != nil {
		return nil, err
	}
	if branch == effectiveBranch(proj, clone) {
		return nil, nil
	}
	if src != nil && branch == effectiveBranch(proj, src) {
		return nil, nil
	}
	return []string{ExecFieldEnvBranch}, nil
}

// envBranchReplayExecFields gates replaying an environment.branch revision.
func (s *Service) envBranchReplayExecFields(ctx context.Context, project string, snap revisionSnapshot) ([]string, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	e, err := s.Kube.GetKusoEnvironment(ctx, ns, envCRNameFor(project, snap.Service, snap.Env))
	if err != nil {
		return nil, fmt.Errorf("get env: %w", err)
	}
	if e.Spec.Branch == snap.Branch {
		return nil, nil
	}
	svc, err := s.GetService(ctx, project, shortServiceName(project, e.Spec.Service))
	if err != nil {
		return nil, err
	}
	branches, err := s.deployedBranches(ctx, project, svc, true)
	if err != nil {
		return nil, err
	}
	if branches[snap.Branch] {
		return nil, nil
	}
	return []string{ExecFieldEnvBranch}, nil
}

func (s *Service) deployedBranches(ctx context.Context, project string, svc *kube.KusoService, productionOnly bool) (map[string]bool, error) {
	proj, err := s.Get(ctx, project)
	if err != nil {
		return nil, err
	}
	def := effectiveBranch(proj, svc)
	out := map[string]bool{def: true}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	for i := range envs {
		e := &envs[i]
		if e.Spec.Project != project || e.Spec.Service != svc.Name || addons.IsPreviewEnv(e) {
			continue
		}
		if productionOnly && e.Labels[labelEnv] != "production" {
			continue
		}
		if e.Spec.Branch != "" {
			out[e.Spec.Branch] = true
		}
	}
	return out, nil
}

// newEnvBranch is the branch a new environment of svc tracks. An image
// service builds nothing, so it may leave it out and gets production's.
func newEnvBranch(proj *kube.KusoProject, svc *kube.KusoService, branch string) (string, error) {
	switch {
	case branch != "":
		return branch, nil
	case svc.Spec.RegistryImage():
		return effectiveBranch(proj, svc), nil
	}
	return "", fmt.Errorf("%w: branch required: which branch should the environment build from?", ErrInvalid)
}

func effectiveBranch(proj *kube.KusoProject, svc *kube.KusoService) string {
	if b := coalesce(svc.Spec.Repo).DefaultBranch; b != "" {
		return b
	}
	return branchOrMain(coalesce(proj.Spec.DefaultRepo).DefaultBranch)
}

func branchOrMain(b string) string {
	if b == "" {
		return "main"
	}
	return b
}
