package handlers

import (
	"context"
	"encoding/json"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// ProjectsAPI is the seam between the HTTP handler layer and the
// projects domain service. Listing only the methods the handlers
// actually call lets handler tests stand up a fake instead of the
// full projects.Service god struct + its kube + DB dependencies.
//
// The concrete *projects.Service satisfies this interface
// structurally — there's no explicit "implements" declaration. The
// asserted-nil _ statement at the bottom of the file guards against
// signature drift: if a method on projects.Service changes shape and
// stops matching the interface, the package stops compiling here
// (cheap, immediate signal).
//
// Adding a new public method to projects.Service that handlers call
// requires adding a row to this interface. Methods called only from
// background workers / tests / other domain packages don't need to
// appear here.
type ProjectsAPI interface {
	// Project CRUD
	List(ctx context.Context) ([]kube.KusoProject, error)
	Get(ctx context.Context, name string) (*kube.KusoProject, error)
	Create(ctx context.Context, req projects.CreateProjectRequest) (*kube.KusoProject, error)
	RetainedData(ctx context.Context, req projects.CreateProjectRequest) ([]string, error)
	Describe(ctx context.Context, name string) (*projects.DescribeResponse, error)
	DescribeProject(ctx context.Context, p *kube.KusoProject) (*projects.DescribeResponse, error)
	Update(ctx context.Context, name string, req projects.UpdateProjectRequest) (*kube.KusoProject, error)
	Delete(ctx context.Context, name string) error
	DeleteWithOptions(ctx context.Context, name string, opts projects.DeleteProjectOptions) error
	CheckNamespace(ctx context.Context, project, ns string) error
	StillTearingDown(ctx context.Context, project string) []string

	// Service CRUD + queries
	ListServices(ctx context.Context, project string) ([]kube.KusoService, error)
	GetService(ctx context.Context, project, service string) (*kube.KusoService, error)
	AddService(ctx context.Context, project string, req projects.CreateServiceRequest) (*kube.KusoService, error)
	PatchService(ctx context.Context, project, service string, req projects.PatchServiceRequest) (*kube.KusoService, error)
	DeleteService(ctx context.Context, project, service string) error
	ServiceReferences(ctx context.Context, project, service string) ([]projects.RenameRef, error)
	CheckNoCopies(ctx context.Context, project, service string, toBin bool) error
	RenameService(ctx context.Context, project, oldName, newName string) (*projects.RenameResult, error)
	RevertService(ctx context.Context, project, service string, raw json.RawMessage) error
	RevertServiceSnapshot(ctx context.Context, project, service string, raw []byte) error
	RevertEnvironmentSnapshot(ctx context.Context, project, name string, raw []byte) error
	RevisionExecFields(ctx context.Context, project, kind, name, env string, raw []byte) ([]string, error)
	SetEnvironmentImage(ctx context.Context, project, service, env, repository, tag string) error
	WakeService(ctx context.Context, project, service string) error
	WakeServiceEnv(ctx context.Context, project, service, env string) error
	StopService(ctx context.Context, project, service string) error
	StartService(ctx context.Context, project, service string) error
	StopProject(ctx context.Context, project string) error
	StartProject(ctx context.Context, project string) error

	// Service deltas (domains, env vars)
	AddDomain(ctx context.Context, project, service string, req projects.AddDomainRequest) (*kube.KusoService, error)
	RemoveDomain(ctx context.Context, project, service, host string) (*kube.KusoService, error)
	SetEnvVar(ctx context.Context, project, service, name string, req projects.SetEnvVarRequest) (*kube.KusoService, error)
	// SetEnvValue is the unified "one secret primitive" write — the server
	// decides storage from the value + service build declarations.
	SetEnvValue(ctx context.Context, project, service, name, value string) (*kube.KusoService, error)
	UnsetEnvVar(ctx context.Context, project, service, name string) (*kube.KusoService, error)
	ApplyServiceChanges(ctx context.Context, project, service string, req projects.ServiceChangesRequest) (*projects.ServiceChangesResult, error)
	PreviewServiceChanges(ctx context.Context, project, service string, req projects.ServiceChangesRequest) (*projects.ServiceChangesPreview, error)
	GetEnv(ctx context.Context, project, service string) ([]projects.EnvVar, error)
	GetEnvScoped(ctx context.Context, project, service, envName string, reveal bool) ([]projects.EnvVar, error)
	ProductionCopiedKeys(ctx context.Context, project, service, envName string) (map[string]bool, error)
	GetEnvForEnv(ctx context.Context, project, service, envName string, reveal bool) ([]projects.EnvVar, error)
	// GetEnvRevealed resolves every value to plaintext (admin-only reveal).
	GetEnvRevealed(ctx context.Context, project, service string) ([]projects.EnvVar, error)
	// ResolveEnv is one environment's plaintext environment: all of it
	// (secrets:read), or what limit allows.
	ResolveEnv(ctx context.Context, project, service, envName string, limit *projects.ResolveLimit) (*projects.ResolvedEnv, error)
	// ProductionAddons names the project's addons production uses.
	ProductionAddons(ctx context.Context, project string) (map[string]bool, error)
	SetEnvWithOpts(ctx context.Context, project, service string, envVars []projects.EnvVar, opts projects.SetEnvOpts) error
	GetDetectedEnv(ctx context.Context, project, service string) ([]string, string, error)
	GetDrift(ctx context.Context, project, service, envName string) (*projects.DriftReport, error)
	// Per-service shared-secret subscription. See
	// projects.shared_env_ops.go for the rationale.
	ListSubscribableSharedKeys(ctx context.Context, project, service string) (*projects.SubscribableSharedKeys, error)
	SharedEnvValues(ctx context.Context, project string, keys []string) (map[string]string, error)
	SetSharedEnvKeys(ctx context.Context, project, service string, keys, expected []string) (*kube.KusoService, error)
	// Per-service addon-conn subscription (v0.16.23). Same opt-in
	// model as SharedEnvKeys but for addon-conn secrets.
	ListSubscribableAddons(ctx context.Context, project, service string) (*projects.SubscribableAddons, error)
	SetSubscribedAddons(ctx context.Context, project, service string, addons, expected []string) (*kube.KusoService, error)
	// Per-env custom domains (v0.16.19). Replaces the service-level
	// spec.domains propagation that used to clobber sibling envs.
	PutEnvDomain(ctx context.Context, project, service, envName string, d projects.EnvDomain) (*kube.KusoEnvironment, error)
	UnbindEnvDomain(ctx context.Context, project, service, envName, host string) (*kube.KusoEnvironment, error)
	SetEnvDomains(ctx context.Context, project, service, envName string, hosts []string) (*kube.KusoEnvironment, error)
	GetEnvAccess(ctx context.Context, project, service, envName string) (*projects.EnvAccess, error)
	GetEnvOverrides(ctx context.Context, project, service, envName string) (*projects.EnvOverrides, error)
	PatchEnvOverrides(ctx context.Context, project, service, envName string, req projects.PatchEnvOverridesRequest) (*projects.EnvOverrides, error)
	EnvOverrideExecFields(ctx context.Context, project, service, envName string, req projects.PatchEnvOverridesRequest) ([]string, error)
	SetEnvPassword(ctx context.Context, project, service, envName string, req projects.SetEnvPasswordRequest) (*projects.SetEnvPasswordResult, error)
	ClearEnvPassword(ctx context.Context, project, service, envName string) error
	SetEnvIPAllowList(ctx context.Context, project, service, env string, req projects.SetEnvIPAllowListRequest) (*projects.EnvIPAllowList, error)
	ClearEnvIPAllowList(ctx context.Context, project, service, env string) error
	ListFiles(ctx context.Context, project, service string) ([]projects.ServiceFile, error)
	SetFile(ctx context.Context, project, service string, f kube.KusoFile) error
	DeleteFile(ctx context.Context, project, service, path string) error
	DeployEnvImage(ctx context.Context, project, service, env string, req projects.DeployImageRequest) (*projects.DeployImageResult, error)
	FollowServiceImage(ctx context.Context, project, service, env string) (*projects.DeployImageResult, error)
	PromoteImage(ctx context.Context, project, service string, req projects.PromoteRequest) (*projects.DeployImageResult, error)
	PlanServingRevert(ctx context.Context, project, service, env string) (*projects.ServingRevert, error)
	ApplyServingRevert(ctx context.Context, project, service, env, token string) (*projects.ServingRevert, error)
	GetPreviewPassword(ctx context.Context, project string) (*projects.PreviewPassword, error)
	SetPreviewPassword(ctx context.Context, project string, req projects.SetEnvPasswordRequest) (*projects.SetEnvPasswordResult, error)
	ClearPreviewPassword(ctx context.Context, project string) error
	SetEnvMaintenance(ctx context.Context, project, service, envName string, req projects.EnvMaintenance) (*projects.EnvMaintenance, error)
	SetEnvScopedVar(ctx context.Context, project, service, envName, name string, req projects.SetEnvVarRequest) (*kube.KusoEnvironment, error)
	PlanVarUndo(ctx context.Context, project, service, env string, revs []projects.VarRevision) (*projects.VarUndo, error)
	VarUndoChanges(ctx context.Context, u *projects.VarUndo) ([]projects.VarUndoChange, error)
	ApplyVarUndo(ctx context.Context, u *projects.VarUndo) error
	UndoableVarHistory(ctx context.Context, project, service string) (map[string]bool, error)
	UnsetEnvScopedVar(ctx context.Context, project, service, envName, name string) (*kube.KusoEnvironment, error)

	// Managed-secret key surfacing. Enrich the CR's spec.envVars with
	// name-only entries for keys that live in the kuso-managed
	// <project>-<service>[-<env>]-secrets envFrom mount but have no
	// matching spec.envVars row, so the editor lists them as first-class
	// (masked) secret values. Best-effort — a read error leaves the CR
	// untouched. Must run BEFORE the env-value mask.
	EnrichServiceWithManagedSecretKeys(ctx context.Context, project, service string, svc *kube.KusoService)
	EnrichEnvWithManagedSecretKeys(ctx context.Context, project string, env *kube.KusoEnvironment)
	// EnrichServiceWithAddonSecretKeys adds a row per key the addons the
	// service mounts provide, and returns their conn Secrets by addon.
	EnrichServiceWithAddonSecretKeys(ctx context.Context, project, service string, svc *kube.KusoService) map[string]string

	// Environments
	ListEnvironments(ctx context.Context, project string) ([]kube.KusoEnvironment, error)
	ListPreviews(ctx context.Context, project string) ([]apiv1.Preview, error)
	GetEnvironment(ctx context.Context, project, env string) (*kube.KusoEnvironment, error)
	AddEnvironment(ctx context.Context, project, service string, req projects.CreateEnvRequest) (*kube.KusoEnvironment, error)
	NamedEnvInheritanceWarnings(ctx context.Context, project, service, env string) []string
	NewEnvExecFields(ctx context.Context, project, service string, req projects.CreateEnvRequest) ([]string, error)
	EnvGroupBranchExecFields(ctx context.Context, project, group, service, branch string) ([]string, error)
	DeleteEnvironment(ctx context.Context, project, env string) error

	// Env groups
	ListEnvGroups(ctx context.Context, project string) ([]projects.EnvGroupSummary, error)
	GetEnvGroup(ctx context.Context, project, name string) (*projects.EnvGroupSummary, error)
	CreateEnvGroup(ctx context.Context, project string, req projects.CreateEnvGroupRequest) (*projects.EnvGroupSummary, error)
	DeleteEnvGroup(ctx context.Context, project, name string) error
	SetServiceBranchInEnv(ctx context.Context, project, env, serviceShort, branch string) error

	// Pods + diagnostics
	ListPods(ctx context.Context, project, service, env string) (*projects.PodList, error)
	CrashReport(ctx context.Context, project, service, env string) (*projects.CrashReport, *projects.ContainerWaiting, error)
	ListPodEvents(ctx context.Context, project, service, env string) (*projects.PodEventList, error)
	TestHealthcheck(ctx context.Context, project, service string, req projects.HealthProbeRequest) (*projects.HealthProbeResult, error)
}

// Compile-time guard: *projects.Service must satisfy ProjectsAPI.
// If a method signature drifts on either side this assignment stops
// compiling, surfacing the mismatch at build-time rather than at the
// (hard-to-cover) HTTP-test boundary.
var _ ProjectsAPI = (*projects.Service)(nil)
