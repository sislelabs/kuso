// v0.2 resource shapes (project / service / environment / addon),
// projected from the server's CR types (server-go/internal/kube/
// types.go). Read-side only: these decode what the API returns.
// Server-managed plumbing (envFromSecrets round-trip shapes, pending
// images, spread policy, …) is intentionally not surfaced; declared
// user configuration is.

package types

type Project struct {
	APIVersion string       `json:"apiVersion,omitempty"`
	Kind       string       `json:"kind,omitempty"`
	Metadata   ResourceMeta `json:"metadata"`
	Spec       ProjectSpec  `json:"spec"`
}

type ProjectSpec struct {
	Description string `json:"description,omitempty"`
	BaseDomain  string `json:"baseDomain,omitempty"`
	// Namespace is the execution namespace for the project's child
	// resources; empty = the server's home namespace.
	Namespace   string `json:"namespace,omitempty"`
	DefaultRepo struct {
		URL           string `json:"url,omitempty"`
		DefaultBranch string `json:"defaultBranch,omitempty"`
	} `json:"defaultRepo,omitempty"`
	GitHub struct {
		InstallationID int64 `json:"installationId,omitempty"`
	} `json:"github,omitempty"`
	Previews struct {
		Enabled    bool   `json:"enabled,omitempty"`
		TTLDays    int    `json:"ttlDays,omitempty"`
		BaseDomain string `json:"baseDomain,omitempty"`

		SkipDrafts       bool        `json:"skipDrafts,omitempty"`
		RequireLabel     string      `json:"requireLabel,omitempty"`
		BranchEnvs       *BranchEnvs `json:"branchEnvs,omitempty"`
		ReclaimAfterDays *int        `json:"reclaimAfterDays,omitempty"`
	} `json:"previews,omitempty"`
	// Placement is the project-default node pinning; services without
	// their own placement inherit it.
	Placement         *Placement         `json:"placement,omitempty"`
	RequestLimits     *RequestLimits     `json:"requestLimits,omitempty"`
	DependencyUpdates *DependencyUpdates `json:"dependencyUpdates,omitempty"`
	Uptime            *Uptime            `json:"uptime,omitempty"`
	ConfigAsCode      *struct {
		Enabled    bool `json:"enabled"`
		AllowPrune bool `json:"allowPrune,omitempty"`
	} `json:"configAsCode,omitempty"`
	// AlwaysOn disables sleep/scale-to-zero for every service in the
	// project regardless of per-service sleep config.
	AlwaysOn           bool `json:"alwaysOn,omitempty"`
	IncidentMonitoring bool `json:"incidentMonitoring,omitempty"`
}

type BranchEnvs struct {
	Pattern string `json:"pattern,omitempty"`
	TTL     string `json:"ttl,omitempty"`
	Max     int    `json:"max,omitempty"`
}

type RequestLimits struct {
	MaxConcurrent int `json:"maxConcurrent,omitempty"`
	RatePerSecond int `json:"ratePerSecond,omitempty"`
	Burst         int `json:"burst,omitempty"`
}

type DependencyUpdates struct {
	Enabled   *bool  `json:"enabled,omitempty"`
	Automerge string `json:"automerge,omitempty"`
}

type Uptime struct {
	Disabled bool   `json:"disabled,omitempty"`
	Path     string `json:"path,omitempty"`
}

// Resources is the CPU and memory a pod asks for and may use.
type Resources struct {
	Requests map[string]any `json:"requests,omitempty"`
	Limits   map[string]any `json:"limits,omitempty"`
}

// Healthcheck is the HTTP probe; a service without one is probed over TCP.
type Healthcheck struct {
	Path                string `json:"path,omitempty"`
	Port                int    `json:"port,omitempty"`
	InitialDelaySeconds int    `json:"initialDelaySeconds,omitempty"`
	PeriodSeconds       int    `json:"periodSeconds,omitempty"`
	TimeoutSeconds      int    `json:"timeoutSeconds,omitempty"`
	FailureThreshold    int    `json:"failureThreshold,omitempty"`

	LivenessPath             string `json:"livenessPath,omitempty"`
	LivenessFailureThreshold int    `json:"livenessFailureThreshold,omitempty"`
}

// File is a mounted file without its content.
type File struct {
	Path      string `json:"path"`
	SecretKey string `json:"secretKey,omitempty"`
	Mode      string `json:"mode,omitempty"`
}

// Verify is the deploy check of a new version.
type Verify struct {
	Window string `json:"window,omitempty"`
	Guard  bool   `json:"guard,omitempty"`
	Checks []struct {
		Path           string `json:"path"`
		Status         int    `json:"status,omitempty"`
		Contains       string `json:"contains,omitempty"`
		TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
	} `json:"checks,omitempty"`
}

// Placement pins workloads to a subset of cluster nodes. Labels AND
// together; the nodes list further restricts to specific hostnames.
type Placement struct {
	Labels map[string]string `json:"labels,omitempty"`
	Nodes  []string          `json:"nodes,omitempty"`
}

// Domain is one custom domain on a service.
type Domain struct {
	Host       string            `json:"host,omitempty"`
	TLS        bool              `json:"tls,omitempty"`
	Path       string            `json:"path,omitempty"`
	StripPath  bool              `json:"stripPath,omitempty"`
	RedirectTo string            `json:"redirectTo,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
}

// Volume is one persistent disk mounted into every pod of a service.
type Volume struct {
	Name         string `json:"name"`
	MountPath    string `json:"mountPath"`
	SizeGi       int    `json:"sizeGi,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	AccessMode   string `json:"accessMode,omitempty"` // RWO|RWX

	Backup *VolumeBackup `json:"backup,omitempty"`
}

// VolumeBackup schedules backups of a volume. Omitted on a write it keeps
// the saved setting; enabled=false turns it off.
type VolumeBackup struct {
	Enabled       bool   `json:"enabled"`
	Schedule      string `json:"schedule,omitempty" jsonschema:"5-field cron expression, UTC"`
	RetentionDays *int   `json:"retentionDays,omitempty" jsonschema:"prune backups older than N days; 0 keeps them forever, default 14"`
	StopDuring    bool   `json:"stopDuring,omitempty" jsonschema:"stop the service while its volume is copied (clean copy of an embedded database)"`
}

// SecurityContext is the opt-in relaxation of kuso's hardened default
// (drop ALL capabilities, no privilege escalation).
type SecurityContext struct {
	Capabilities *struct {
		Add []string `json:"add,omitempty"`
	} `json:"capabilities,omitempty"`
	AllowPrivilegeEscalation *bool `json:"allowPrivilegeEscalation,omitempty"`
	HostUsers                *bool `json:"hostUsers,omitempty"`
}

type Service struct {
	APIVersion string       `json:"apiVersion,omitempty"`
	Kind       string       `json:"kind,omitempty"`
	Metadata   ResourceMeta `json:"metadata"`
	Spec       ServiceSpec  `json:"spec"`
}

type ServiceSpec struct {
	Project     string `json:"project"`
	DisplayName string `json:"displayName,omitempty"`
	Repo        struct {
		URL  string `json:"url,omitempty"`
		Path string `json:"path,omitempty"`
		// DefaultBranch is set when the service pins its own branch
		// instead of following the project's.
		DefaultBranch string `json:"defaultBranch,omitempty"`
	} `json:"repo,omitempty"`
	Runtime    string   `json:"runtime,omitempty"`
	Dockerfile string   `json:"dockerfile,omitempty"`
	Command    []string `json:"command,omitempty"`
	Port       int      `json:"port,omitempty"`
	// Internal skips the public Ingress; PrivateEgress denies egress
	// to the public internet; Stopped hard-stops at 0 replicas.
	Internal          bool       `json:"internal,omitempty"`
	PrivateEgress     bool       `json:"privateEgress,omitempty"`
	PlatformAPIEgress bool       `json:"platformApiEgress,omitempty"`
	Stopped           bool       `json:"stopped,omitempty"`
	Domains           []Domain   `json:"domains,omitempty"`
	Volumes           []Volume   `json:"volumes,omitempty"`
	Placement         *Placement `json:"placement,omitempty"`
	Scale             struct {
		// Pointer so scale-to-zero (min: 0) is distinguishable from unset.
		Min       *int `json:"min,omitempty"`
		Max       int  `json:"max,omitempty"`
		TargetCPU int  `json:"targetCPU,omitempty"`
		// HPA speed overrides; absent = chart defaults.
		ScaleUpStabilizationSeconds   *int `json:"scaleUpStabilizationSeconds,omitempty"`
		ScaleUpPods                   int  `json:"scaleUpPods,omitempty"`
		ScaleUpPercent                int  `json:"scaleUpPercent,omitempty"`
		ScaleDownStabilizationSeconds *int `json:"scaleDownStabilizationSeconds,omitempty"`
	} `json:"scale,omitempty"`
	Sleep struct {
		Enabled      bool `json:"enabled,omitempty"`
		AfterMinutes int  `json:"afterMinutes,omitempty"`

		NonProduction string `json:"nonProduction,omitempty"`
		ServeStale    bool   `json:"serveStale,omitempty"`
		WakeOn        *struct {
			ExcludePaths []string `json:"excludePaths,omitempty"`
		} `json:"wakeOn,omitempty"`
	} `json:"sleep,omitempty"`
	Healthcheck *Healthcheck `json:"healthcheck,omitempty"`
	TCPLiveness bool         `json:"tcpLiveness,omitempty"`
	// StopGraceSeconds is how long a pod may finish after SIGTERM; 0 = 30.
	StopGraceSeconds int        `json:"stopGraceSeconds,omitempty"`
	Resources        *Resources `json:"resources,omitempty"`
	Files            []File     `json:"files,omitempty"`
	WatchPaths       []string   `json:"watchPaths,omitempty"`
	// FromService is the service whose image a worker runs.
	FromService          string             `json:"fromService,omitempty"`
	RequestLimits        *RequestLimits     `json:"requestLimits,omitempty"`
	DependencyUpdates    *DependencyUpdates `json:"dependencyUpdates,omitempty"`
	Uptime               *Uptime            `json:"uptime,omitempty"`
	Verify               *Verify            `json:"verify,omitempty"`
	WaitForCI            bool               `json:"waitForCI,omitempty"`
	AutoDeployPaused     bool               `json:"autoDeployPaused,omitempty"`
	SnapshotBeforeDeploy bool               `json:"snapshotBeforeDeploy,omitempty"`
	StrictBuildSecrets   bool               `json:"strictBuildSecrets,omitempty"`
	Previews             *struct {
		Disabled bool `json:"disabled,omitempty"`
	} `json:"previews,omitempty"`
	SecurityContext *SecurityContext `json:"securityContext,omitempty"`
	Static          *struct {
		BuildCmd  string `json:"buildCmd,omitempty"`
		OutputDir string `json:"outputDir,omitempty"`
	} `json:"static,omitempty"`
	Buildpacks *struct {
		BuilderImage string `json:"builderImage,omitempty"`
	} `json:"buildpacks,omitempty"`
	// Image is set on runtime=image services (deploy an existing
	// registry image, no build).
	Image *struct {
		Repository string `json:"repository,omitempty"`
		Tag        string `json:"tag,omitempty"`
	} `json:"image,omitempty"`
	BuildArgs map[string]string `json:"buildArgs,omitempty"`
	PublicEnv []string          `json:"publicEnv,omitempty"`
	// SubscribedAddons lists the addons whose conn Secret is mounted into
	// this service. null = legacy (every project addon); [] = none.
	SubscribedAddons []string `json:"subscribedAddons"`
	// Release is the pre-promotion hook (migrations): on non-zero
	// exit the new image is NOT promoted.
	Release *struct {
		Command        []string `json:"command,omitempty"`
		TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
		Rehearse       bool     `json:"rehearse,omitempty"`
	} `json:"release,omitempty"`
	// SharedEnvKeys are the project shared secrets it gets. null = all.
	SharedEnvKeys []string `json:"sharedEnvKeys"`
}

type Environment struct {
	APIVersion string          `json:"apiVersion,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Metadata   ResourceMeta    `json:"metadata"`
	Spec       EnvironmentSpec `json:"spec"`
}

type EnvironmentSpec struct {
	Project string `json:"project"`
	Service string `json:"service"`
	Kind    string `json:"kind"` // production | preview
	Branch  string `json:"branch"`
	Host    string `json:"host,omitempty"`
	// AdditionalHosts mirrors the service's custom domains; TLSHosts
	// is the subset the server flagged as cert-eligible.
	AdditionalHosts []string `json:"additionalHosts,omitempty"`
	TLSHosts        []string `json:"tlsHosts,omitempty"`
	Internal        bool     `json:"internal,omitempty"`
	Image           struct {
		Repository string `json:"repository,omitempty"`
		Tag        string `json:"tag,omitempty"`
	} `json:"image,omitempty"`
	WildcardDomains []struct {
		Host string `json:"host"`
	} `json:"wildcardDomains,omitempty"`
	Stopped bool `json:"stopped,omitempty"`
	// BasicAuthSecret is set when the environment asks for a password.
	BasicAuthSecret string `json:"basicAuthSecret,omitempty"`
	IPAllowList     *struct {
		Ranges      []string `json:"ranges,omitempty"`
		BehindProxy bool     `json:"behindProxy,omitempty"`
	} `json:"ipAllowList,omitempty"`
	Maintenance *struct {
		Enabled           bool   `json:"enabled,omitempty"`
		Message           string `json:"message,omitempty"`
		RetryAfterSeconds int    `json:"retryAfterSeconds,omitempty"`
	} `json:"maintenance,omitempty"`
	// Overrides is what the environment keeps when production changes.
	Overrides *struct {
		Fields    []string          `json:"fields,omitempty"`
		VarsUnset []string          `json:"varsUnset,omitempty"`
		BuildArgs map[string]string `json:"buildArgs,omitempty"`
	} `json:"overrides,omitempty"`
	PullRequest *struct {
		Number  int    `json:"number"`
		HeadRef string `json:"headRef"`
	} `json:"pullRequest,omitempty"`
}

type Addon struct {
	APIVersion string       `json:"apiVersion,omitempty"`
	Kind       string       `json:"kind,omitempty"`
	Metadata   ResourceMeta `json:"metadata"`
	Spec       AddonSpec    `json:"spec"`
}

type AddonSpec struct {
	Project     string `json:"project"`
	Kind        string `json:"kind"`
	Version     string `json:"version,omitempty"`
	Size        string `json:"size,omitempty"`
	HA          bool   `json:"ha,omitempty"`
	StorageSize string `json:"storageSize,omitempty"`
	Database    string `json:"database,omitempty"`
	// Variant is the postgres image: "" (official), pgvector or postgis.
	Variant string `json:"variant,omitempty"`
	// TLS is the in-cluster wire-TLS mode for kind=postgres
	// ("" = plaintext, "require" = self-signed server TLS).
	TLS string `json:"tls,omitempty"`
	// SyncReplication: "" or "off" (asynchronous), "preferred", "required".
	SyncReplication string     `json:"syncReplication,omitempty"`
	Backup          *Backup    `json:"backup,omitempty"`
	Placement       *Placement `json:"placement,omitempty"`
	// External connects to an existing datastore via a user Secret
	// instead of provisioning one.
	External *struct {
		SecretName string `json:"secretName,omitempty"`
	} `json:"external,omitempty"`
	// UseInstanceAddon points at an admin-registered instance-shared
	// database server instead of provisioning a dedicated one.
	UseInstanceAddon string `json:"useInstanceAddon,omitempty"`
	Pooler           *struct {
		Enabled bool `json:"enabled,omitempty"`
	} `json:"pooler,omitempty"`
	PublicTCP *struct {
		Enabled bool `json:"enabled,omitempty"`
		Port    int  `json:"port,omitempty"`
	} `json:"publicTCP,omitempty"`
	Stopped bool `json:"stopped,omitempty"`
	WebUI   *struct {
		Enabled bool `json:"enabled,omitempty"`
	} `json:"webUI,omitempty"`
}

// Backup is an addon's backup schedule + retention.
type Backup struct {
	Schedule      string `json:"schedule,omitempty"`
	RetentionDays int    `json:"retentionDays,omitempty"`
}

type ResourceMeta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	CreationTimestamp string            `json:"creationTimestamp,omitempty"`
}

// ProjectDetail is the rolled-up shape returned by GET /api/projects/:p
// (matches the server's projects.DescribeResponse: project + services +
// environments). Addons are NOT part of this response — fetch them from
// GET /api/projects/:p/addons (a bare []Addon).
type ProjectDetail struct {
	Project      Project       `json:"project"`
	Services     []Service     `json:"services"`
	Environments []Environment `json:"environments"`
}
