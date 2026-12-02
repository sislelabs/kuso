package v1

// Wire shapes for /api/projects/{project}/services. Handlers decode
// these directly; the server-side domain converts to its internal
// types at the boundary. The CLI consumes them as-is, so a field
// added here lands on both surfaces in one step.

// CreateServiceRequest is the body of POST /api/projects/:p/services.
//
// Name is either the slug (kebab-case, ≤30 chars) OR the free-form
// display name. The server slugifies it via SlugifyServiceName so
// callers don't have to. When DisplayName is empty, Name's
// pre-slugify value is preserved as the display name; when both
// are set, DisplayName wins.
type CreateServiceRequest struct {
	Name        string           `json:"name"`
	DisplayName string           `json:"displayName,omitempty"`
	Repo        *ServiceRepoSpec `json:"repo,omitempty"`
	Runtime     string           `json:"runtime,omitempty"`
	// GitHub pins the GitHub App installation that can clone Repo, for
	// a private repo behind a different installation than the project's.
	GitHub *GitHubInstallationRef `json:"github,omitempty"`
	// Dockerfile overrides the Dockerfile filename (relative to repo.path)
	// for runtime=dockerfile. Empty = "Dockerfile". For monorepos with a
	// non-standard name, e.g. "apps/web/Dockerfile.dev".
	Dockerfile string `json:"dockerfile,omitempty"`
	// Command is argv for runtime=worker. Ignored for other runtimes.
	Command []string `json:"command,omitempty"`
	// FromService is the sibling service whose built image this service
	// reuses. Only valid (and required) when Runtime=="worker": the
	// worker has no repo of its own and inherits the sibling's image
	// on every build promote. Pair with Command to set the worker's
	// argv. The build poller propagates new tags to FromService
	// consumers in promoteToFromServiceConsumers
	// (server-go/internal/builds).
	FromService string          `json:"fromService,omitempty"`
	Port        int32           `json:"port,omitempty"`
	Domains     []ServiceDomain `json:"domains,omitempty"`
	EnvVars     []EnvVar        `json:"envVars,omitempty"`
	Scale       *ServiceScale   `json:"scale,omitempty"`
	Sleep       *ServiceSleep   `json:"sleep,omitempty"`
	Static      *ServiceStatic  `json:"static,omitempty"`
	// Buildpacks configures the buildpacks runtime. Both fields
	// default to Paketo's jammy-base + lifecycle 0.20.x when empty.
	Buildpacks *ServiceBuildpacks `json:"buildpacks,omitempty"`
	// Image, when runtime=image, points kuso at an existing registry
	// image instead of building from a repo. Repository required;
	// Tag defaults to "latest" when empty.
	Image *ServiceImage `json:"image,omitempty"`
	// Release configures the pre-deploy release hook (migrations etc.)
	// at create time. An empty/omitted Command means no hook.
	Release *ServiceRelease `json:"release,omitempty"`
	// SnapshotBeforeDeploy opts the service into a pre-deploy postgres
	// snapshot before its release hook runs. nil = default (false).
	SnapshotBeforeDeploy *bool `json:"snapshotBeforeDeploy,omitempty"`
	// BuildArgs / PublicEnv configure build-time env at create time.
	// BuildArgs become --build-arg inputs; PublicEnv names get
	// sentinel-baked at build and substituted at pod start.
	BuildArgs map[string]string `json:"buildArgs,omitempty"`
	PublicEnv []string          `json:"publicEnv,omitempty"`
	// SecurityContext is the opt-in escape hatch for images that need
	// specific Linux capabilities or privilege escalation (e.g.
	// setpriv-based entrypoints). nil = chart default (drop-ALL, no
	// escalation). The server validates capabilities against its
	// allowlist.
	SecurityContext *ServiceSecurityContext `json:"securityContext,omitempty"`
	// Resources is the pod CPU/memory requests+limits in k8s
	// ResourceRequirements shape ({"requests":{...},"limits":{...}}).
	// nil = the instance's default pod size; an empty map = none.
	Resources *map[string]any `json:"resources,omitempty"`
	// SkipFirstBuild creates the service without starting its first
	// build, so the caller can add variables or addons first and deploy
	// later. Request-only: it is not stored on the service.
	SkipFirstBuild bool `json:"skipFirstBuild,omitempty"`
	// EnvValues are stored the way PUT .../env-vars/{name} with auto:true
	// stores them: ${{ refs }} and build-time names on the service, every
	// other value in the managed <service>-secrets Secret (never on the
	// CR). Sent here instead of PUT after create so the first environment
	// is born with them and the first deploy rolls once.
	EnvValues []EnvValue `json:"envValues,omitempty"`
	// SubscribedAddons limits which project addons' connection variables
	// the service mounts (short names, e.g. "db"). nil = every addon,
	// [] = none. Names of addons that don't exist yet are kept, so an
	// addon created right after the service is mounted when it lands.
	SubscribedAddons *[]string `json:"subscribedAddons,omitempty"`
}

// EnvValue is one variable for the server to store wherever it belongs.
type EnvValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ServiceRelease is the pre-deploy release hook (migrations etc.).
// TimeoutSeconds defaults to 900 server-side when <= 0.
type ServiceRelease struct {
	Command        []string `json:"command,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	// Rehearse holds production deploys until the hook passed on a copy
	// of production's Postgres.
	Rehearse bool `json:"rehearse,omitempty"`
}

// ServiceSecurityContext mirrors the KusoService spec.securityContext
// block: an allowlisted set of added capabilities plus the
// allowPrivilegeEscalation toggle. Pointer bool so "omitted" and
// "explicitly false" stay distinguishable on the wire.
type ServiceSecurityContext struct {
	Capabilities             *ServiceCapabilities `json:"capabilities,omitempty"`
	AllowPrivilegeEscalation *bool                `json:"allowPrivilegeEscalation,omitempty"`
	// HostUsers false runs the pods in a Kubernetes user namespace.
	HostUsers *bool `json:"hostUsers,omitempty"`
}

// ServiceCapabilities is the capabilities block on
// ServiceSecurityContext.
type ServiceCapabilities struct {
	Add []string `json:"add,omitempty"`
}

// PatchServiceRequest is intentionally NOT in this file yet. The
// PATCH path's domain shape (placement, volumes, previews,
// per-scale fields) is broader than the create path; reconciling
// it into apiv1 needs a careful pass to make sure no live field
// is silently dropped. Until that lands, PATCH handlers keep
// decoding into projects.PatchServiceRequest directly.

// ServiceRepoSpec is the repo block on CreateServiceRequest. Path
// is relative to the repo root; empty = "."
type ServiceRepoSpec struct {
	URL  string `json:"url,omitempty"`
	Path string `json:"path,omitempty"`
	// Provider names the VCS host: "github" or "gitlab". Optional —
	// inferred from the URL host when empty (github.com → github,
	// gitlab.com / *gitlab* → gitlab). Set for self-hosted hosts the
	// inference can't recognise.
	Provider string `json:"provider,omitempty"`
	// DefaultBranch pins the branch this service builds and deploys.
	// Empty = track the project's default branch.
	DefaultBranch string `json:"defaultBranch,omitempty"`
	// Token is a repo clone credential supplied on write: a GitLab
	// deploy / project-access / personal token, or a GitHub personal
	// access token for a repo no GitHub App installation covers.
	// WRITE-ONLY: the server stores it in a per-service Secret and NEVER
	// returns it on read. Empty leaves any existing stored token untouched.
	Token string `json:"token,omitempty"`
}

// ServiceDomain is one host + TLS-flag pair on a service. TLS=true
// triggers a Let's Encrypt cert via cert-manager; TLS=false keeps
// the listener on http only.
type ServiceDomain struct {
	Host string `json:"host,omitempty"`
	TLS  bool   `json:"tls,omitempty"`
	// TLSSecret names a pre-provisioned TLS secret serving this host.
	// Required for (and currently only valid with) wildcard hosts
	// ("*.example.com"): Let's Encrypt can't HTTP-01 a wildcard, so the
	// operator provisions one DNS-01 cert out of band and kuso routes
	// every matching subdomain with it — no per-host issuance.
	TLSSecret string `json:"tlsSecret,omitempty"`
	DomainRules
}

// DomainRules is how an exact host is routed. Path limits it to a path
// and everything under it ("/api"), StripPath removes that path before
// the app sees it, RedirectTo sends every request to another hostname,
// and Headers are set on every response.
type DomainRules struct {
	Path       string            `json:"path,omitempty"`
	StripPath  bool              `json:"stripPath,omitempty"`
	RedirectTo string            `json:"redirectTo,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
}

// EnvVar is the wire-shape of a per-service environment variable.
// The service controller accepts plain {name,value} pairs as well
// as secret-backed {name, valueFrom: {secretKeyRef: ...}} entries;
// the freeform ValueFrom map preserves whichever shape the client
// sent.
type EnvVar struct {
	Name      string         `json:"name"`
	Value     string         `json:"value,omitempty"`
	ValueFrom map[string]any `json:"valueFrom,omitempty"`
}

// ServiceScale holds the HPA-equivalent knobs. Zero values mean
// chart defaults (Min=1, Max=5, TargetCPU=70).
type ServiceScale struct {
	Min       int `json:"min,omitempty"`
	Max       int `json:"max,omitempty"`
	TargetCPU int `json:"targetCPU,omitempty"`
	// HPA speed overrides; unset keeps the chart defaults.
	ScaleUpStabilizationSeconds   *int `json:"scaleUpStabilizationSeconds,omitempty"`
	ScaleUpPods                   int  `json:"scaleUpPods,omitempty"`
	ScaleUpPercent                int  `json:"scaleUpPercent,omitempty"`
	ScaleDownStabilizationSeconds *int `json:"scaleDownStabilizationSeconds,omitempty"`
}

// ServiceSleep configures scale-to-zero for a service.
type ServiceSleep struct {
	Enabled      bool `json:"enabled,omitempty"`
	AfterMinutes int  `json:"afterMinutes,omitempty"`
	// NonProduction: "" / "on" = non-production envs sleep when idle
	// (the default); "off" = they never sleep.
	NonProduction string `json:"nonProduction,omitempty"`
	// ServeStale: while a sleeping env wakes, answer anonymous GET/HEAD
	// with the last cacheable 200 for that URL.
	ServeStale bool `json:"serveStale,omitempty"`
}

// ServiceStatic configures the static runtime: optional buildCmd
// runs in builderImage; outputDir is COPYed into runtimeImage.
type ServiceStatic struct {
	BuilderImage string `json:"builderImage,omitempty"`
	RuntimeImage string `json:"runtimeImage,omitempty"`
	BuildCmd     string `json:"buildCmd,omitempty"`
	OutputDir    string `json:"outputDir,omitempty"`
}

// ServiceBuildpacks configures the buildpacks runtime.
type ServiceBuildpacks struct {
	BuilderImage   string `json:"builderImage,omitempty"`
	LifecycleImage string `json:"lifecycleImage,omitempty"`
}

// ServiceImage is the deploy-from-registry shape for runtime=image.
// Repository is the full reference up to (but not including) the
// tag, e.g. "ghcr.io/foo/bar". Tag defaults to "latest" when empty
// (with the usual caveat that :latest is mutable so rollouts won't
// observe new versions until the user redeploys with a different
// tag or kubectl-rolls).
type ServiceImage struct {
	Repository string `json:"repository,omitempty"`
	Tag        string `json:"tag,omitempty"`
	// PullSecret names a project registry credential by registry host
	// ("ghcr.io") or Secret name, for private images.
	PullSecret string `json:"pullSecret,omitempty"`
}

// AddDomainRequest is the body of POST .../services/{s}/domains.
// TLSSecret is required for wildcard hosts ("*.example.com") and names
// the pre-provisioned wildcard cert secret; see ServiceDomain.TLSSecret.
type AddDomainRequest struct {
	Host string `json:"host"`
	// TLS false is refused for a public hostname (always HTTPS) and needed
	// for one that can't get a certificate; nil lets the server decide.
	TLS       *bool  `json:"tls,omitempty"`
	TLSSecret string `json:"tlsSecret,omitempty"`
	DomainRules
	// Replace overwrites an existing entry for the host, rules included.
	Replace bool `json:"replace,omitempty"`
}

// SetEnvRequest is the body of POST .../services/{s}/env (whole-
// list replacement). AllowPending lets the caller persist
// `${{ addon.KEY }}` references to addons that don't exist yet —
// the pod sits in CreateContainerConfigError until the addon's
// conn Secret materialises, then starts cleanly. Without
// AllowPending, strict validation rejects the unknown ref so a
// typo can't reach the cluster.
type SetEnvRequest struct {
	EnvVars      []EnvVar `json:"envVars"`
	AllowPending bool     `json:"allowPending,omitempty"`
}

// SetEnvVarRequest is the body of PUT
// .../services/{s}/env-vars/{name} (single-var idempotent set).
// Exactly one of Value, SecretRef, or SecretValue must be set.
type SetEnvVarRequest struct {
	Value     string         `json:"value,omitempty"`
	SecretRef *SecretRefBody `json:"secretRef,omitempty"`
	// SecretValue stores an actual secret VALUE in the kuso-managed
	// <service>-secrets Secret (envFrom-mounted into the pod) rather than a
	// literal on the CR or a secretKeyRef pointer. Pointer so an empty
	// string is a valid write distinct from "not set". This is how the
	// editor writes secret env values (e.g. WETRAVEL_API_KEY).
	SecretValue *string `json:"secretValue,omitempty"`
	// Auto is the "one secret primitive" write: the client sends just
	// {value, auto:true} and the SERVER decides storage — a ${{ ref }}
	// becomes addon/shared wiring, a build-relevant name (publicEnv/
	// buildArgs) stays a CR literal, and everything else becomes a managed
	// secret (off the CR). The user never picks plain-vs-secret. When Auto
	// is set, Value is the value and SecretRef/SecretValue are ignored.
	// Omitted (false) → the legacy explicit three-form contract, unchanged.
	Auto bool `json:"auto,omitempty"`
	// Force sets the value although the service takes the same name from
	// a shared secret (env share), which it then replaces. Without it
	// that write is refused with 409 code "shadowed".
	Force bool `json:"force,omitempty"`
}

// SecretRefBody is the shape valueFrom.secretKeyRef takes in the
// per-var set path.
type SecretRefBody struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}
