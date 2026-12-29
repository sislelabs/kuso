package projects

import (
	apiv1 "github.com/sislelabs/kuso/api/apiv1"
	"kuso/server/internal/kube"
)

// Request shapes the CLI and the server share live in api/apiv1.
type (
	CreateProjectRequest      = apiv1.CreateProjectRequest
	CreateProjectRepoSpec     = apiv1.RepoRef
	CreateProjectGithubSpec   = apiv1.GitHubInstallationRef
	CreateProjectPreviewsSpec = apiv1.PreviewsSettings
	UpdateProjectRequest      = apiv1.UpdateProjectRequest
	UpdateConfigAsCodeSpec    = apiv1.ConfigAsCodePatch
	UpdateProjectPreviewsSpec = apiv1.PreviewsPatch
	EnvValue                  = apiv1.EnvValue
	ServiceStaticSpec         = apiv1.ServiceStatic
	ServiceBuildpacksSpec     = apiv1.ServiceBuildpacks
	PatchRequestLimits        = apiv1.RequestLimitsPatch
	ServiceScale              = apiv1.ServiceScale
	ServiceSleep              = apiv1.ServiceSleep
	UpdateUptimeSpec          = apiv1.UptimePatch
	CreateServiceRepo         = apiv1.ServiceRepoSpec
	BranchEnvsRequest         = apiv1.BranchEnvsSettings
)

// CreateServiceRequest is the body of POST /api/projects/:project/services.
type CreateServiceRequest struct {
	// Name is either the slug (kebab-case, ≤30 chars) OR the free-form
	// display name. The server slugifies it via SlugifyServiceName so
	// callers don't have to. When DisplayName is empty, Name's
	// pre-slugify value is preserved as the display name; when both
	// are set, DisplayName wins. This lets the AddService dialog send
	// just one string ("Todo API") and have both fields populated.
	Name        string             `json:"name"`
	DisplayName string             `json:"displayName,omitempty"`
	Repo        *CreateServiceRepo `json:"repo,omitempty"`
	Runtime     string             `json:"runtime,omitempty"`
	// Dockerfile overrides the Dockerfile filename (relative to repo.path)
	// for runtime=dockerfile. Empty = "Dockerfile". For monorepos with a
	// non-standard name, e.g. "apps/web/Dockerfile.dev".
	Dockerfile string `json:"dockerfile,omitempty"`
	// WatchPaths gates push-triggered builds (see kube.KusoServiceSpec).
	WatchPaths []string `json:"watchPaths,omitempty"`
	// Command is the argv for runtime=worker. Ignored otherwise.
	Command []string `json:"command,omitempty"`
	// FromService is the sibling service whose built image this
	// service reuses. Only valid (and required) when
	// Runtime=="worker": the worker has no repo of its own and
	// inherits the sibling's image on every build promote (see
	// promoteToFromServiceConsumers in internal/builds/builds.go).
	// Pair with Command to set the worker's argv.
	FromService string                 `json:"fromService,omitempty"`
	Port        int32                  `json:"port,omitempty"`
	Domains     []ServiceDomain        `json:"domains,omitempty"`
	EnvVars     []EnvVar               `json:"envVars,omitempty"`
	Scale       *ServiceScale          `json:"scale,omitempty"`
	Sleep       *ServiceSleep          `json:"sleep,omitempty"`
	Static      *ServiceStaticSpec     `json:"static,omitempty"`
	Buildpacks  *ServiceBuildpacksSpec `json:"buildpacks,omitempty"`
	// Image, when runtime=image, points kuso at an existing registry
	// image instead of building from a repo. Bypasses kaniko/build
	// entirely — the env CR's image gets stamped at create time and
	// the helm chart pulls it on next reconcile. Repository required;
	// Tag defaults to "latest" when empty (with the usual caveat that
	// :latest is mutable so rollouts won't observe new versions until
	// the user redeploys with a different tag or kubectl-rolls).
	Image *ServiceImageSpec `json:"image,omitempty"`
	// Release configures the pre-deploy release hook (migrations etc.) at
	// create time. Reuses the patch wire shape; an empty/omitted Command
	// means no hook. Mirrors PatchReleaseRequest minus Clear (a brand-new
	// service has nothing to clear).
	Release *PatchReleaseRequest `json:"release,omitempty"`
	// SnapshotBeforeDeploy opts this service into a pre-deploy postgres
	// snapshot before its release hook runs. nil = default (false).
	SnapshotBeforeDeploy *bool `json:"snapshotBeforeDeploy,omitempty"`
	// BuildArgs / PublicEnv configure build-time env at create time.
	// BuildArgs become --build-arg inputs; PublicEnv names get sentinel-
	// baked at build and substituted at pod start. Mirror KusoServiceSpec.
	BuildArgs map[string]string `json:"buildArgs,omitempty"`
	PublicEnv []string          `json:"publicEnv,omitempty"`
	// SecurityContext is the opt-in escape hatch for images that need
	// specific Linux capabilities or privilege escalation at create
	// time (e.g. setpriv-based entrypoints). nil = chart default
	// (drop-ALL, no escalation).
	SecurityContext *kube.KusoSecurityContext `json:"securityContext,omitempty"`
	// Resources is the pod CPU/memory requests+limits (ResourceRequirements
	// shape). nil = the instance's default pod size; an empty map = none.
	Resources *map[string]any `json:"resources,omitempty"`
	// Size names a pod-size preset used when Resources is nil. Beats the
	// instance default; an unknown preset falls back to the default.
	Size string `json:"size,omitempty"`
	// GitHub stamps spec.github.installationId on the new service.
	GitHub *CreateProjectGithubSpec `json:"github,omitempty"`
	// Born-with network posture: set at create so the production env never
	// exists (and never asks Let's Encrypt for a cert) without them.
	Internal          bool `json:"internal,omitempty"`
	PrivateEgress     bool `json:"privateEgress,omitempty"`
	PlatformAPIEgress bool `json:"platformApiEgress,omitempty"`
	WaitForCI         bool `json:"waitForCI,omitempty"`
	// StrictBuildSecrets nil = on: new services keep credential-shaped
	// build env out of Dockerfile build-args (and so out of image
	// history). Send false to keep the legacy build-arg path.
	StrictBuildSecrets *bool `json:"strictBuildSecrets,omitempty"`
	// Placement nil = the project default.
	Placement *kube.KusoPlacement `json:"placement,omitempty"`
	// Volumes are created with the production env so the first run
	// already writes to persistent disk.
	Volumes []VolumePatch     `json:"volumes,omitempty"`
	Uptime  *UpdateUptimeSpec `json:"uptime,omitempty"`
	Verify  *UpdateVerifySpec `json:"verify,omitempty"`
	// RequestLimits sets the service's ingress limits at creation.
	RequestLimits *PatchRequestLimits `json:"requestLimits,omitempty"`
	// EnvValues are stored like SetEnvValue stores them (chooseEnvStorage):
	// refs and build-time names join EnvVars, every other value goes to the
	// managed <service>-secrets Secret before the production env exists.
	EnvValues []EnvValue `json:"envValues,omitempty"`
	// SubscribedAddons seeds spec.subscribedAddons. nil = mount every addon.
	SubscribedAddons *[]string `json:"subscribedAddons,omitempty"`
	// SharedEnvKeys seeds spec.sharedEnvKeys. nil = every shared key there is
	// now. Set by a kuso.yml applied from a push.
	SharedEnvKeys *[]string `json:"-"`
	// Files are mounted into the service's containers from the first start.
	Files []kube.KusoFile `json:"files,omitempty"`
	// Healthcheck sets the HTTP health check at creation.
	Healthcheck *kube.KusoHealthcheck `json:"healthcheck,omitempty"`
	// StopGraceSeconds is how long a pod may finish its work after SIGTERM.
	StopGraceSeconds int `json:"stopGraceSeconds,omitempty"`
	// Previews and DependencyUpdates are what PatchServiceRequest takes.
	// kuso.yml only.
	Previews          *PatchPreviewsRequest   `json:"-"`
	DependencyUpdates *DependencyUpdatesPatch `json:"-"`
}

// ServiceImageSpec is the deploy-from-registry shape for runtime=image.
// Repository is the full reference up to (but not including) the tag,
// e.g. "ghcr.io/foo/bar". Tag defaults to "latest" when empty.
type ServiceImageSpec struct {
	Repository string `json:"repository,omitempty"`
	Tag        string `json:"tag,omitempty"`
	// PullSecret references a project registry credential by registry
	// host ("ghcr.io") or Secret name. nil keeps the current one on a
	// patch; "" clears it.
	PullSecret *string `json:"pullSecret,omitempty"`
}

type ServiceDomain struct {
	Host string `json:"host,omitempty"`
	TLS  bool   `json:"tls,omitempty"`
	// TLSSecret names a pre-provisioned TLS secret; set for wildcard
	// hosts. See kube.KusoWildcardDomain.
	TLSSecret string `json:"tlsSecret,omitempty"`
	kube.KusoDomainRules
}

// EnvVar is the wire-shape of a per-service environment variable. The
// service controller accepts plain {name,value} pairs as well as
// secret-backed {name, valueFrom: {secretKeyRef: ...}} entries; the
// freeform ValueFrom map preserves whichever shape the client sent.
type EnvVar struct {
	Name      string         `json:"name"`
	Value     string         `json:"value,omitempty"`
	ValueFrom map[string]any `json:"valueFrom,omitempty"`
	// Source is a server-set, read-only hint. "managed-secret" marks a key
	// enumerated from the kuso-managed <service>-secrets envFrom mount (not
	// a spec.envVars entry) so the editor renders it as an editable secret
	// value. Empty for normal entries.
	Source string `json:"source,omitempty"`
	// Addon names the addon supplying this key when Source="addon-secret".
	// The value lives in that addon's helm-owned <addon>-conn Secret; an
	// edit writes a normal service var of the same name, which takes
	// precedence over the envFrom mount.
	Addon string `json:"addon,omitempty"`
	// The four below are set by GetEnvForEnv only.
	//
	// EnvValue is the environment's copy of a plain value when it differs
	// from the shared Value (service and public host refs follow the env).
	EnvValue string `json:"envValue,omitempty"`
	// EnvRef names the addon key the environment reads, "<addon>.<KEY>". A
	// staging env reads its own clone, not the addon ValueFrom names.
	EnvRef string `json:"envRef,omitempty"`
	// EnvOnly: the environment has its own value for this name, so it does
	// not read this one. Value is blank outside production.
	EnvOnly bool `json:"envOnly,omitempty"`
	// NoServiceValue: only the environment sets this name; the service has
	// no value of it, so it is the environment's own row, not a service row.
	NoServiceValue bool `json:"noServiceValue,omitempty"`
	// Plain is set on a managed-secret row the Secret has a record of:
	// true when it was written as a plain value (shown like a literal),
	// false for a secret. Absent for keys written before the record.
	Plain *bool `json:"plain,omitempty"`
}

// SetEnvRequest is the body of POST /api/projects/:p/services/:s/env.
//
// AllowPending lets the caller persist `${{ addon.KEY }}` references
// to addons that don't exist yet — useful when the user is wiring
// up a service while the addon is still mid-provisioning. The pod
// will sit in CreateContainerConfigError until the addon's conn
// Secret materialises, then start cleanly. Without AllowPending,
// strict validation rejects the unknown ref so a typo can't reach
// the cluster.
type SetEnvRequest struct {
	EnvVars      []EnvVar `json:"envVars"`
	AllowPending bool     `json:"allowPending,omitempty"`
}
