package v1

// CreateProjectRequest is the wire shape for POST /api/projects.
//
// DefaultRepo + GitHub are optional on the server side; the CLI's
// earlier version inlined these as anonymous structs which made
// referencing them in tests awkward — they're named here.
type CreateProjectRequest struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	BaseDomain  string                 `json:"baseDomain,omitempty"`
	Namespace   string                 `json:"namespace,omitempty"`
	DefaultRepo *RepoRef               `json:"defaultRepo,omitempty"`
	GitHub      *GitHubInstallationRef `json:"github,omitempty"`
	Previews    *PreviewsSettings      `json:"previews,omitempty"`
}

// UpdateProjectRequest is PATCH /api/projects/{name}.
//
// Pointer fields = optional; absent = "leave alone", zero-value
// pointer = "set to zero". The server handles the omitempty
// semantics on its side via reflection in the patch decoder.
type UpdateProjectRequest struct {
	Description       *string                 `json:"description,omitempty"`
	BaseDomain        *string                 `json:"baseDomain,omitempty"`
	DefaultRepo       *RepoRef                `json:"defaultRepo,omitempty"`
	GitHub            *GitHubInstallationRef  `json:"github,omitempty"`
	Previews          *PreviewsPatch          `json:"previews,omitempty"`
	DependencyUpdates *DependencyUpdatesPatch `json:"dependencyUpdates,omitempty"`
	// AlwaysOn=true overrides every per-service sleep config so all
	// services in this project run with scale-to-zero disabled.
	AlwaysOn *bool `json:"alwaysOn,omitempty"`
	// IncidentMonitoring=true opts the project into the incident-
	// response agent. Omitted = leave unchanged.
	IncidentMonitoring *bool `json:"incidentMonitoring,omitempty"`
	// Uptime sets the project-wide uptime-check opt-out. Omitted = leave
	// unchanged.
	Uptime *UptimePatch `json:"uptime,omitempty"`
	// RequestLimits sets the project default for its services' ingress
	// limits. Omitted = leave unchanged.
	RequestLimits *RequestLimitsPatch `json:"requestLimits,omitempty"`
	// ClearDefaultRepo=true removes the project's default repository.
	// An omitted or empty defaultRepo leaves it unchanged.
	ClearDefaultRepo bool `json:"clearDefaultRepo,omitempty"`
	// ConfigAsCode toggles kuso.yaml-on-push and whether a push may
	// prune. Changing it needs project admin. Omitted = leave unchanged.
	ConfigAsCode *ConfigAsCodePatch `json:"configAsCode,omitempty"`
	// Placement replaces the default placement of the project's services,
	// and Quota its limits; an empty one clears it. kuso.yml only.
	Placement *Placement    `json:"-"`
	Quota     *ProjectQuota `json:"-"`
}

// Placement has the shape of kube.KusoPlacement.
type Placement struct {
	Labels map[string]string `json:"labels,omitempty"`
	Nodes  []string          `json:"nodes,omitempty"`
}

// ProjectQuota has the shape of kube.KusoProjectQuota.
type ProjectQuota struct {
	Enabled                 *bool  `json:"enabled,omitempty"`
	CPU                     string `json:"cpu,omitempty"`
	Memory                  string `json:"memory,omitempty"`
	Pods                    string `json:"pods,omitempty"`
	PVCs                    string `json:"pvcs,omitempty"`
	Services                string `json:"services,omitempty"`
	DefaultPodCPURequest    string `json:"defaultPodCPURequest,omitempty"`
	DefaultPodMemoryRequest string `json:"defaultPodMemoryRequest,omitempty"`
	DefaultPodCPULimit      string `json:"defaultPodCPULimit,omitempty"`
	DefaultPodMemoryLimit   string `json:"defaultPodMemoryLimit,omitempty"`
}

// ConfigAsCodePatch is the `configAsCode` block of a project PATCH. Nil
// fields are left alone.
type ConfigAsCodePatch struct {
	Enabled    *bool `json:"enabled,omitempty"`
	AllowPrune *bool `json:"allowPrune,omitempty"`
}

// UptimePatch is the `uptime` block of a PATCH. Nil fields are left
// alone. Path applies to services only; projects ignore it.
type UptimePatch struct {
	Disabled *bool   `json:"disabled,omitempty"`
	Path     *string `json:"path,omitempty"`
}

// RequestLimitsPatch is the `requestLimits` block of a project or
// service PATCH: limits on the shared ingress, counted per Traefik
// replica and per Host. Nil leaves a field alone, 0 clears it (inherit
// the next level), -1 on maxConcurrent or ratePerSecond means no limit.
type RequestLimitsPatch struct {
	MaxConcurrent *int `json:"maxConcurrent,omitempty"`
	RatePerSecond *int `json:"ratePerSecond,omitempty"`
	Burst         *int `json:"burst,omitempty"`
}

// RepoRef pairs a repo URL with optional branch + path. Used by
// both project-level (defaultRepo) and service-level (repo) specs.
type RepoRef struct {
	URL           string `json:"url"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	Path          string `json:"path,omitempty"`
}

// GitHubInstallationRef carries the installation id for projects /
// services that authenticate clones via a GitHub App installation
// token.
type GitHubInstallationRef struct {
	InstallationID int64 `json:"installationId,omitempty"`
}

// PreviewsSettings is the create-time shape.
type PreviewsSettings struct {
	Enabled    bool   `json:"enabled"`
	TTLDays    int    `json:"ttlDays,omitempty"`
	BaseDomain string `json:"baseDomain,omitempty"`
	// BranchEnvs gives pushes to matching branches their own environment.
	BranchEnvs *BranchEnvsSettings `json:"branchEnvs,omitempty"`
	// ReclaimAfterDays: see PreviewsPatch.ReclaimAfterDays.
	ReclaimAfterDays *int `json:"reclaimAfterDays,omitempty"`
}

// BranchEnvsSettings is previews.branchEnvs. Pattern "" turns them off.
type BranchEnvsSettings struct {
	// Pattern selects branches, e.g. "agent/*" ("*" also matches "/").
	Pattern string `json:"pattern"`
	// TTL is how long an env lives after its last push ("72h"); "" = 72h.
	TTL string `json:"ttl,omitempty"`
	// Max caps the branch envs a project runs at once; 0 = 10.
	Max int `json:"max,omitempty"`
}

// Preview is one entry of GET /api/projects/{project}/previews: a pull
// request's preview or a branch env, across the services it covers.
type Preview struct {
	// Name is the environment name commands take: preview-pr-12,
	// preview-br-agent-fix-login.
	Name string `json:"name"`
	// Kind is "pull-request" or "branch".
	Kind        string           `json:"kind"`
	PullRequest int              `json:"pullRequest,omitempty"`
	Branch      string           `json:"branch,omitempty"`
	Services    []PreviewService `json:"services"`
	// LastPushAt is the last push kuso saw (RFC 3339), "" before the first.
	LastPushAt string `json:"lastPushAt,omitempty"`
	// ExpiresAt is when the TTL deletes it unless something is pushed.
	ExpiresAt string `json:"expiresAt,omitempty"`
	// ReclaimAt is when the idle reclaim deletes it unless something is
	// pushed; "" when the project keeps idle previews.
	ReclaimAt string `json:"reclaimAt,omitempty"`
}

// PreviewService is one service's environment within a Preview.
type PreviewService struct {
	Service string `json:"service"`
	// Env is the environment's resource name.
	Env string `json:"env"`
	URL string `json:"url,omitempty"`
}

// PreviewsPatch is the update-time shape — pointer fields so callers
// can flip Enabled without resetting TTLDays.
type PreviewsPatch struct {
	Enabled         *bool   `json:"enabled,omitempty"`
	TTLDays         *int    `json:"ttlDays,omitempty"`
	BaseDomain      *string `json:"baseDomain,omitempty"`
	BasicAuthSecret *string `json:"basicAuthSecret,omitempty"`
	SkipDrafts      *bool   `json:"skipDrafts,omitempty"`
	RequireLabel    *string `json:"requireLabel,omitempty"`
	// BranchEnvs replaces previews.branchEnvs; a pattern of "" turns
	// branch envs off (running ones stay until their branch or TTL goes).
	BranchEnvs *BranchEnvsSettings `json:"branchEnvs,omitempty"`
	// ReclaimAfterDays deletes previews and branch envs that got no push
	// for this many days (a notification goes out a day before); 0 keeps
	// them. Unset on a project means 7.
	ReclaimAfterDays *int `json:"reclaimAfterDays,omitempty"`
}

// DependencyUpdatesPatch is the update-time shape of dependencyUpdates on a
// project or service. Clear drops the block first; any other field is then
// applied on top, so Clear alone inherits everything.
type DependencyUpdatesPatch struct {
	Enabled *bool `json:"enabled,omitempty"`
	// Automerge is minor | all | off; "" unsets it (inherit).
	Automerge *string `json:"automerge,omitempty"`
	Clear     bool    `json:"clear,omitempty"`
}

// Helpers for building pointer literals tersely. Go 1.21+ has
// generic versions in the stdlib (cmp.Or, etc.) but these stay
// here because every caller already used the legacy names.
func BoolPtr(b bool) *bool       { return &b }
func IntPtr(i int) *int          { return &i }
func StringPtr(s string) *string { return &s }
