// v0.2 project/service/environment/addon API methods.
//
// All requests bind to /api/projects/... and rely on the bearer token wired
// up by KusoClient.Init / SetApiUrl. Note: KusoClient.client is a
// *resty.Request, not a Client — call .SetBody() then .Post(path).

package kusoApi

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/go-resty/resty/v2"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
)

// esc escapes a single URL path segment. Project/service identifiers
// are kuso-validated DNS labels so they're effectively safe, but
// host names (with `:`, `.`), env var names, secret keys, and addon
// names are user-controlled — an unescaped `/` or `?` would either
// pierce the next path segment or graft a phantom query string onto
// the request. PathEscape leaves `:` alone (legal in a path segment
// per RFC 3986 §3.3), so a `host:port` domain still round-trips.
func esc(s string) string { return url.PathEscape(s) }

// Project DTOs are now defined in kuso/api/v1. The aliases below
// keep every existing kusoApi.CreateProjectRequest call site
// compiling while the shared module becomes the single source of
// truth for wire shape. A future field add in api/v1/projects.go
// flows through to both server and CLI automatically.
type (
	CreateProjectRequest   = apiv1.CreateProjectRequest
	UpdateProjectRequest   = apiv1.UpdateProjectRequest
	RequestLimitsPatch     = apiv1.RequestLimitsPatch
	RepoRef                = apiv1.RepoRef
	GitHubInstallationRef  = apiv1.GitHubInstallationRef
	PreviewsSettings       = apiv1.PreviewsSettings
	PreviewsPatch          = apiv1.PreviewsPatch
	DependencyUpdatesPatch = apiv1.DependencyUpdatesPatch
	BranchEnvsSettings     = apiv1.BranchEnvsSettings
	Preview                = apiv1.Preview
	PreviewService         = apiv1.PreviewService

	// Service + addon DTOs land here from apiv1 so the CLI shares
	// the canonical wire shape with server-go. Fields appearing in
	// apiv1 but not in the old CLI shape (DisplayName, Command,
	// Domains, EnvVars, Scale, Sleep, Static, Buildpacks) are now
	// CLI-visible too — a long-overdue surface widening.
	//
	// SetEnvRequest stays a CLI-local type in env.go because its
	// callers build `[]map[string]any` rather than the typed
	// EnvVar slice; the wire shape matches either way (apiv1's
	// EnvVar carries the same json tags) and rewriting every
	// caller costs more than it earns.
	AddDomainRequest  = apiv1.AddDomainRequest
	DomainRules       = apiv1.DomainRules
	SetEnvVarRequest  = apiv1.SetEnvVarRequest
	SecretRefBody     = apiv1.SecretRefBody
	UpdateAddonBackup = apiv1.UpdateAddonBackup
	AddonExternalSpec = apiv1.AddonExternalSpec
	EnvVar            = apiv1.EnvVar
	ServiceDomain     = apiv1.ServiceDomain
	ServiceRepoSpec   = apiv1.ServiceRepoSpec
	ServiceScale      = apiv1.ServiceScale
	ServiceSleep      = apiv1.ServiceSleep
	ServiceStatic     = apiv1.ServiceStatic
	ServiceBuildpacks = apiv1.ServiceBuildpacks
	ServiceRelease    = apiv1.ServiceRelease
)

// Pointer helpers re-exported so existing call sites keep their
// kusoApi.BoolPtr / IntPtr / StringPtr names.
var (
	BoolPtr   = apiv1.BoolPtr
	IntPtr    = apiv1.IntPtr
	StringPtr = apiv1.StringPtr
)

// CreateServiceRequest and friends now alias the apiv1 wire shapes
// directly. Existing call sites that set Repo as a value-typed
// anonymous struct were migrated to the apiv1.ServiceRepoSpec
// pointer at the same time as this alias landed.
type (
	CreateServiceRequest = apiv1.CreateServiceRequest
	ServiceImageSpec     = apiv1.ServiceImage
	CreateAddonRequest   = apiv1.CreateAddonRequest
	AddonPoolerSpec      = apiv1.AddonPoolerSpec
	UpdateAddonPooler    = apiv1.AddonPoolerPatch
	AddonExternalRequest = apiv1.AddonExternalSpec
)

// Projects

func (k *KusoClient) GetProjects() (*resty.Response, error) {
	return k.client.Get("/api/projects")
}

func (k *KusoClient) GetProject(name string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(name))
}

// GetPreviews lists a project's PR previews and branch environments.
func (k *KusoClient) GetPreviews(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/previews")
}

func (k *KusoClient) CreateProject(req CreateProjectRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects")
}

// DeleteProjectOptions toggles destructive behavior on the delete
// endpoint. PurgeData=true ALSO wipes every PVC labeled with this
// project — required when the caller wants a clean slate, not just
// a CR delete. Default false preserves data per
// helm.sh/resource-policy: keep semantics.
type DeleteProjectOptions struct {
	PurgeData bool
}

func (k *KusoClient) DeleteProjectOpts(name string, opts DeleteProjectOptions) (*resty.Response, error) {
	url := "/api/projects/" + esc(name)
	if opts.PurgeData {
		url += "?purgeData=true"
	}
	return k.client.Delete(url)
}

func (k *KusoClient) UpdateProject(name string, req UpdateProjectRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Patch("/api/projects/" + esc(name))
}

// RawPost sends a raw byte body with an explicit content-type. Used by
// the restore flow where the body is a SQLite file, not JSON, and by
// trigger-style endpoints that don't take a body at all.
//
// resty rejects SetBody(nil) for a typed-nil []byte with
// "unsupported 'Body' type/value", so we explicitly clear the body
// when the caller passes nil. Empty []byte{} would also work but nil
// is what most callers reach for first.
func (k *KusoClient) RawPost(path string, body []byte, contentType string) (*resty.Response, error) {
	k.client.SetHeader("Content-Type", contentType)
	if body == nil {
		k.client.Body = nil
	} else {
		k.client.SetBody(body)
	}
	return k.client.Post(path)
}

// RawPostWithHeaders is RawPost plus extra headers for this call only.
func (k *KusoClient) RawPostWithHeaders(path string, body []byte, contentType string, headers map[string]string) (*resty.Response, error) {
	for h, v := range headers {
		k.client.SetHeader(h, v)
	}
	return k.RawPost(path, body, contentType)
}

// RawPut mirrors RawPost for the handful of admin settings endpoints
// that take a JSON body on PUT (backup-settings, settings/build,
// settings/session).
func (k *KusoClient) RawPut(path string, body []byte, contentType string) (*resty.Response, error) {
	k.client.SetHeader("Content-Type", contentType)
	if body == nil {
		k.client.Body = nil
	} else {
		k.client.SetBody(body)
	}
	return k.client.Put(path)
}

// Services

func (k *KusoClient) GetServices(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services")
}

func (k *KusoClient) GetService(project, service string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service))
}

func (k *KusoClient) AddService(project string, req CreateServiceRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services" + k.imageCheckQuery())
}

func (k *KusoClient) DeleteService(project, service string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/services/" + esc(service))
}

// PatchServiceDomain is the wire shape of one entry in the PATCH
// .../services/{s}.domains list. Same struct as apiv1.ServiceDomain
// but with the json:"host" / json:"tls" tags using strict (non-
// omitempty) emission so a {"host":"","tls":false} clear is
// distinguishable from "leave alone."
type PatchServiceDomain = apiv1.ServiceDomain

// PatchServiceRequest stays a CLI-local type until apiv1 grows the
// full server-side PatchServiceRequest surface (placement, volumes,
// scale, sleep, repo, previews — the domain shape is broader than
// the create path). The CLI only edits the small subset below.
type PatchServiceRequest struct {
	DisplayName        *string                      `json:"displayName,omitempty"`
	Port               *int32                       `json:"port,omitempty"`
	Runtime            *string                      `json:"runtime,omitempty"`
	Domains            *[]PatchServiceDomain        `json:"domains,omitempty"`
	Internal           *bool                        `json:"internal,omitempty"`
	PrivateEgress      *bool                        `json:"privateEgress,omitempty"`
	PlatformAPIEgress  *bool                        `json:"platformApiEgress,omitempty"`
	WaitForCI          *bool                        `json:"waitForCI,omitempty"`
	StrictBuildSecrets *bool                        `json:"strictBuildSecrets,omitempty"`
	AutoDeployPaused   *bool                        `json:"autoDeployPaused,omitempty"`
	Uptime             *UptimePatch                 `json:"uptime,omitempty"`
	Verify             *VerifyPatch                 `json:"verify,omitempty"`
	RequestLimits      *RequestLimitsPatch          `json:"requestLimits,omitempty"`
	Scale              *PatchScaleRequest           `json:"scale,omitempty"`
	Repo               *PatchRepoRequest            `json:"repo,omitempty"`
	SecurityContext    *PatchSecurityContextRequest `json:"securityContext,omitempty"`
	// Resources replaces spec.resources verbatim; an empty map clears it.
	Resources *map[string]any `json:"resources,omitempty"`
	// WatchPaths replaces the push-build watch globs; an empty list clears.
	WatchPaths *[]string `json:"watchPaths,omitempty"`
	// Image replaces spec.image (runtime=image services).
	Image *PatchImageRequest `json:"image,omitempty"`
	// Dockerfile overrides the Dockerfile filename; "" resets to "Dockerfile".
	Dockerfile *string `json:"dockerfile,omitempty"`
	// Command replaces the run argv; an empty list clears it.
	Command *[]string `json:"command,omitempty"`
	// Release edits the pre-deploy release hook; {"clear":true} drops it.
	Release *PatchReleaseRequest `json:"release,omitempty"`
	// SnapshotBeforeDeploy toggles the pre-release postgres snapshot.
	SnapshotBeforeDeploy *bool `json:"snapshotBeforeDeploy,omitempty"`
	// Previews sets the per-service PR-preview opt-out; {"clear":true}
	// goes back to inheriting the project setting.
	Previews *PatchServicePreviewsRequest `json:"previews,omitempty"`
	// DependencyUpdates sets the per-service dependency-bump opt-out.
	DependencyUpdates *DependencyUpdatesPatch `json:"dependencyUpdates,omitempty"`
	// Static / Buildpacks replace their block WHOLESALE server-side, so
	// callers editing one sub-field must resend the others.
	Static     *ServiceStatic     `json:"static,omitempty"`
	Buildpacks *ServiceBuildpacks `json:"buildpacks,omitempty"`
	// BuildArgs / PublicEnv replace the build-time env config wholesale;
	// an empty map / list clears it.
	BuildArgs *map[string]string `json:"buildArgs,omitempty"`
	PublicEnv *[]string          `json:"publicEnv,omitempty"`
	// Placement replaces the node placement; {"clear":true} drops the
	// override so the project default applies.
	Placement *PatchPlacementRequest `json:"placement,omitempty"`
	// Volumes replaces the whole volume list; an empty list drops all.
	Volumes *[]VolumePatch `json:"volumes,omitempty"`
	// Healthcheck replaces the HTTP health check wholesale; an empty path
	// drops it (the pods fall back to a TCP port check).
	Healthcheck *Healthcheck `json:"healthcheck,omitempty"`
	// TCPLiveness turns the default TCP liveness probe on or off.
	TCPLiveness *bool `json:"tcpLiveness,omitempty"`
}

// Healthcheck mirrors the server's kube.KusoHealthcheck. Zero fields take
// the chart defaults.
type Healthcheck struct {
	Path                string `json:"path"`
	Port                int32  `json:"port,omitempty"`
	InitialDelaySeconds int32  `json:"initialDelaySeconds,omitempty"`
	PeriodSeconds       int32  `json:"periodSeconds,omitempty"`
	TimeoutSeconds      int32  `json:"timeoutSeconds,omitempty"`
	FailureThreshold    int32  `json:"failureThreshold,omitempty"`
}

// PatchReleaseRequest mirrors the server's projects.PatchReleaseRequest.
type PatchReleaseRequest struct {
	Command        []string `json:"command,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	Clear          bool     `json:"clear,omitempty"`
	Rehearse       *bool    `json:"rehearse,omitempty"`
}

// PatchServicePreviewsRequest mirrors the server's projects.PatchPreviewsRequest.
// Disabled is serialized even when false: {"disabled":false} is how a
// service opts back in while still overriding the project.
type PatchServicePreviewsRequest struct {
	Disabled bool `json:"disabled"`
	Clear    bool `json:"clear,omitempty"`
}

// PatchPlacementRequest mirrors the server's projects.PatchPlacementRequest.
type PatchPlacementRequest struct {
	Labels map[string]string `json:"labels,omitempty"`
	Nodes  []string          `json:"nodes,omitempty"`
	Clear  bool              `json:"clear,omitempty"`
}

// VolumePatch mirrors the server's projects.VolumePatch. StorageClass and
// AccessMode are immutable on a bound PVC; the server keeps the stored
// values when they're omitted for an existing volume. It keeps Backup too.
type VolumePatch struct {
	Name         string `json:"name"`
	MountPath    string `json:"mountPath"`
	SizeGi       int    `json:"sizeGi,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	AccessMode   string `json:"accessMode,omitempty"`

	Backup *VolumeBackupSettings `json:"backup,omitempty"`
}

// PatchImageRequest mirrors the server's projects.ServiceImageSpec.
// PullSecret nil keeps the current credential; "" clears it.
type PatchImageRequest struct {
	Repository string  `json:"repository"`
	Tag        string  `json:"tag"`
	PullSecret *string `json:"pullSecret,omitempty"`
}

// PatchSecurityContextRequest mirrors the server's kube.KusoSecurityContext.
// It's the opt-in escape hatch for images that self-drop root at runtime
// (setpriv/gosu/su-exec). Nil = leave alone; non-nil sets it verbatim
// (no "empty clears" semantics server-side yet).
type PatchSecurityContextRequest struct {
	Capabilities             *PatchCapabilitiesRequest `json:"capabilities,omitempty"`
	AllowPrivilegeEscalation *bool                     `json:"allowPrivilegeEscalation,omitempty"`
	// HostUsers false runs the pods in a Kubernetes user namespace; nil = no
	// user namespace (kuso's default).
	HostUsers *bool `json:"hostUsers,omitempty"`
}

// PatchCapabilitiesRequest lists Linux capabilities to ADD to the
// container (short form without CAP_, e.g. "SETUID", "SETGID"). kuso
// always drops ALL by default; entries here are added back on top.
type PatchCapabilitiesRequest struct {
	Add []string `json:"add,omitempty"`
}

// PatchRepoRequest mirrors the server's projects.PatchRepoRequest.
// Server semantics: empty URL clears the repo block entirely — so any
// CLI surface that lets the user change ONE field (path, branch, etc.)
// MUST fetch the current repo first and resend the URL alongside.
type PatchRepoRequest struct {
	URL            string `json:"url,omitempty"`
	Branch         string `json:"branch,omitempty"`
	Path           string `json:"path,omitempty"`
	InstallationID int64  `json:"installationId,omitempty"`
	// Provider names the VCS host: "github" or "gitlab". Optional — the
	// server infers it from the URL host when empty (github.com → github,
	// gitlab.com / *gitlab* → gitlab). Set it for self-hosted hosts the
	// inference can't recognise.
	Provider string `json:"provider,omitempty"`
	// Token is a repo clone credential supplied on write: a GitLab
	// deploy / project-access / personal token, or a GitHub personal
	// access token for a repo no GitHub App installation covers.
	// WRITE-ONLY: the server stores it in a per-service Secret and NEVER
	// returns it on read, so it never round-trips through a
	// fetch-then-patch. Empty leaves any existing stored token untouched.
	Token string `json:"token,omitempty"`
}

// PatchScaleRequest mirrors the server's projects.PatchScaleRequest.
// Each field is a pointer so unset is distinguishable from zero — Min=0
// is a valid request that means "scale to zero between requests".
type PatchScaleRequest struct {
	Min       *int `json:"min,omitempty"`
	Max       *int `json:"max,omitempty"`
	TargetCPU *int `json:"targetCPU,omitempty"`
	// HPA speed overrides. For the two windows -1 clears the override
	// (back to the chart default) since 0 is a real value; for pods and
	// percent 0 clears it.
	ScaleUpStabilizationSeconds   *int `json:"scaleUpStabilizationSeconds,omitempty"`
	ScaleUpPods                   *int `json:"scaleUpPods,omitempty"`
	ScaleUpPercent                *int `json:"scaleUpPercent,omitempty"`
	ScaleDownStabilizationSeconds *int `json:"scaleDownStabilizationSeconds,omitempty"`
}

// PatchService applies a partial update to a service spec. Mirrors
// the UI's Settings → Save flow.
//
// For per-row edits (add one domain, set one env var), prefer the
// delta methods below — PatchService is whole-list replacement and
// races under concurrent edits.
func (k *KusoClient) PatchService(project, service string, req PatchServiceRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Patch("/api/projects/" + esc(project) + "/services/" + esc(service) + k.imageCheckQuery())
}

// SkipImageCheck makes AddService and PatchService accept an image the
// registry says doesn't exist.
func (k *KusoClient) SkipImageCheck(skip bool) { k.skipImageCheck = skip }

func (k *KusoClient) imageCheckQuery() string {
	if k.skipImageCheck {
		return "?skipImageCheck=true"
	}
	return ""
}

// AddDomain appends a single domain to a service. The server applies
// the change under a per-service lock so concurrent adds don't race.
// 409 on a duplicate host with the same TLS flag.
func (k *KusoClient) AddDomain(project, service string, req AddDomainRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/domains")
}

// RemoveDomain drops a single host. 404 when the host wasn't there.
func (k *KusoClient) RemoveDomain(project, service, host string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/services/" + esc(service) + "/domains/" + esc(host))
}

// AddEnvDomain binds a host to ONE environment's additionalHosts (per-env
// routing). Unlike the service-level AddDomain — which mirrors to the
// production env — this targets the named env exactly (staging,
// preview-pr-N, ...). 409 if another env in the project already claims the
// host.
func (k *KusoClient) AddEnvDomain(project, service, env string, req AddDomainRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/envs/" + esc(env) + "/domains")
}

// RemoveEnvDomain drops a host from one environment's additionalHosts.
// Idempotent — removing an absent host is a no-op 200.
func (k *KusoClient) RemoveEnvDomain(project, service, env, host string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/services/" + esc(service) + "/envs/" + esc(env) + "/domains/" + esc(host))
}

// SetEnvVarSecretRefBody is the legacy alias for apiv1.SecretRefBody.
// Kept for one release so external import paths still resolve; new
// code should use SecretRefBody directly.
type SetEnvVarSecretRefBody = apiv1.SecretRefBody

// SetEnvVar adds or overwrites a single env var by name. Idempotent.
func (k *KusoClient) SetEnvVar(project, service, name string, req SetEnvVarRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Put("/api/projects/" + esc(project) + "/services/" + esc(service) + "/env-vars/" + esc(name))
}

// Environments

// CreateEnvRequest mirrors the server's projects.CreateEnvRequest.
// Kept CLI-local rather than aliasing the server type because the
// server type lives in an internal package; the JSON wire-shape is
// the contract and matches field-for-field.
type CreateEnvRequest struct {
	Name         string   `json:"name"`
	Branch       string   `json:"branch"`
	HostOverride string   `json:"host,omitempty"`
	ShareAddons  bool     `json:"shareAddons,omitempty"`
	SeedFrom     string   `json:"seedFrom,omitempty"`
	Addons       []string `json:"addons,omitempty"`
	S3ReadWrite  bool     `json:"s3ReadWrite,omitempty"`
}

func (k *KusoClient) GetEnvironments(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/envs")
}

func (k *KusoClient) GetEnvironment(project, env string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/envs/" + esc(env))
}

// AddEnvironment creates a custom environment (e.g. "staging", "qa")
// on a service. "production" and "pr-*" are reserved server-side. The
// new env inherits the service's envFromSecrets, addons, and port; the
// caller can override the host via req.HostOverride to point at a
// different DNS name than the auto-generated "<service>-<env>.<base>"
// (see projects.AddEnvironment for the other variants).
func (k *KusoClient) AddEnvironment(project, service string, req CreateEnvRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/envs")
}

func (k *KusoClient) DeleteEnvironment(project, env string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/envs/" + esc(env))
}

// Addons

func (k *KusoClient) GetAddonsForProject(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/addons")
}

func (k *KusoClient) AddAddon(project string, req CreateAddonRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/addons")
}

// DeleteAddonWith deletes an addon; purgeData also removes the data volumes
// and credentials a plain delete keeps, including those left behind by an
// earlier plain delete of the same addon.
func (k *KusoClient) DeleteAddonWith(project, addon string, purgeData bool) (*resty.Response, error) {
	// ?confirm=<addon> is required server-side. Always pass it; the
	// CLI gets its own typed-confirm prompt one layer up.
	path := "/api/projects/" + esc(project) + "/addons/" + esc(addon) + "?confirm=" + esc(addon)
	if purgeData {
		path += "&purgeData=true"
	}
	return k.client.Delete(path)
}

// ListRetainedAddons lists deleted addons whose data was kept.
func (k *KusoClient) ListRetainedAddons(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/retained-addons")
}

// ReattachAddonRequest: Kind, Version and Database are only for addons
// deleted before the server recorded their settings.
type ReattachAddonRequest struct {
	Confirm  string `json:"confirm"`
	Kind     string `json:"kind,omitempty"`
	Version  string `json:"version,omitempty"`
	Database string `json:"database,omitempty"`
}

// ReattachAddon brings a deleted addon back over its kept data.
func (k *KusoClient) ReattachAddon(project, addon string, req ReattachAddonRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/reattach")
}

// UpdateAddonRequest aliases the apiv1 wire shape. The legacy
// nested-Backup field shape is preserved verbatim.
type UpdateAddonRequest = apiv1.UpdateAddonRequest

// UpdateAddon PATCHes an addon's spec. Used by `kuso addon-backup
// schedule` to enable / change / disable the per-addon CronJob.
func (k *KusoClient) UpdateAddon(project, addon string, req UpdateAddonRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Patch("/api/projects/" + esc(project) + "/addons/" + esc(addon))
}

// ResyncExternalAddon re-mirrors an external addon's source Secret
// into its <name>-conn. Use after the upstream credentials rotated.
func (k *KusoClient) ResyncExternalAddon(project, addon string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/resync-external")
}

// ResyncExternalAddonWith merges rotated credentials into the addon's source
// Secret (only one kuso created) and then re-mirrors it.
func (k *KusoClient) ResyncExternalAddonWith(project, addon string, credentials map[string]string) (*resty.Response, error) {
	k.client.SetBody(map[string]any{"credentials": credentials})
	return k.client.Post("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/resync-external")
}

// AddonPods lists the pods backing an addon (the datastore and any sidecar
// such as the PgBouncer pooler) with the reason a pod isn't serving.
func (k *KusoClient) AddonPods(project, addon string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/pods")
}

// AddonLogs returns the recent log lines of an addon's pods, including the
// run before a container's last restart.
func (k *KusoClient) AddonLogs(project, addon string, tail int) (*resty.Response, error) {
	return k.client.Get(fmt.Sprintf("/api/projects/%s/addons/%s/logs?tail=%d", esc(project), esc(addon), tail))
}

// AddonEvents lists recent kube events for an addon's pods and workload.
func (k *KusoClient) AddonEvents(project, addon string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/events")
}

// RestartAddon replaces an addon's pods; its data volume stays.
func (k *KusoClient) RestartAddon(project, addon string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/restart")
}

// ResyncInstanceAddon re-provisions the per-project DB on a shared
// instance addon and rotates the password.
func (k *KusoClient) ResyncInstanceAddon(project, addon string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/resync-instance")
}

// RepairAddonPassword puts back an addon's lost Secrets and sets its
// datastore to the password they hold.
func (k *KusoClient) RepairAddonPassword(project, addon string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/repair-password")
}

// RotateAddonPassword gives a native postgres/mysql addon's app user a new
// password and restarts the services using it.
func (k *KusoClient) RotateAddonPassword(project, addon string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/rotate-password")
}

// PublicTCPOptions are the optional access restrictions sent with
// EnablePublicTCP. A nil field leaves the server's value alone; an empty
// SourceRanges or a zero MaxConnections clears it.
type PublicTCPOptions struct {
	SourceRanges   *[]string `json:"sourceRanges,omitempty"`
	MaxConnections *int32    `json:"maxConnections,omitempty"`
}

// EnablePublicTCP opts the addon into a public TCP endpoint, allocating
// a port from the cluster's configured pool, and sets any restrictions
// in opts (also on an already-enabled addon). The server returns
// {"port": <N>, "sourceRanges"?: [...], "maxConnections"?: <N>}.
// Admin-gated.
func (k *KusoClient) EnablePublicTCP(project, addon string, opts PublicTCPOptions) (*resty.Response, error) {
	if opts.SourceRanges != nil || opts.MaxConnections != nil {
		k.client.SetBody(opts)
	}
	return k.client.Post("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/public-tcp")
}

// DisablePublicTCP frees the addon's allocated public TCP port back to
// the pool and removes the Traefik route on the next reconcile.
// Admin-gated. Idempotent (204 even when already off).
func (k *KusoClient) DisablePublicTCP(project, addon string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/public-tcp")
}

// AddonPlacement is the node-placement wire type for an addon
// (mirrors kube.KusoPlacement). An empty struct clears placement.
type AddonPlacement struct {
	Labels map[string]string `json:"labels,omitempty"`
	Nodes  []string          `json:"nodes,omitempty"`
}

// SetAddonPlacement pins (or, with an empty body, unpins) an addon to
// nodes matching the given labels / explicit node names. Editor-gated.
// PUT /api/projects/{project}/addons/{addon}/placement; returns 204.
func (k *KusoClient) SetAddonPlacement(project, addon string, p AddonPlacement) (*resty.Response, error) {
	k.client.SetBody(p)
	return k.client.Put("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/placement")
}

// AddonSecret returns the addon's plaintext connection values
// (DATABASE_URL, passwords, …) as {"values": {KEY: VAL}}. Admin-gated
// server-side — the same boundary as reading env values.
func (k *KusoClient) AddonSecret(project, addon string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/secret")
}

// AddonSecretKeys lists the keys in the addon's connection secret
// without exposing values ({"keys": [KEY, …]}). Viewer-gated.
func (k *KusoClient) AddonSecretKeys(project, addon string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/secret-keys")
}

// Apply posts a kuso.yml body to the server's config-as-code endpoint.
// dryRun=true returns a Plan without writing; false applies it.
// rotateSecrets=true forces generated secrets ({generate: …}) to be
// re-minted even if they already exist (default is generate-once).
func (k *KusoClient) Apply(project string, yamlBody []byte, dryRun, rotateSecrets bool) (*resty.Response, error) {
	return k.ApplyWith(project, yamlBody, ApplyOptions{DryRun: dryRun, RotateSecrets: rotateSecrets})
}

// ApplyOptions are the apply endpoint's switches. AdoptData brings back the
// kept data of addons the plan would create.
type ApplyOptions struct {
	DryRun, RotateSecrets, AdoptData bool
}

// ApplyWith POSTs a kuso.yaml body with every switch.
func (k *KusoClient) ApplyWith(project string, yamlBody []byte, opts ApplyOptions) (*resty.Response, error) {
	url := "/api/projects/" + esc(project) + "/apply"
	q := []string{}
	if opts.DryRun {
		q = append(q, "dryRun=1")
	}
	if opts.RotateSecrets {
		q = append(q, "rotateSecrets=1")
	}
	if opts.AdoptData {
		q = append(q, "adoptData=1")
	}
	if len(q) > 0 {
		url += "?" + strings.Join(q, "&")
	}
	k.client.SetBody(yamlBody)
	k.client.SetHeader("Content-Type", "application/yaml")
	return k.client.Post(url)
}

// ApplyConfig POSTs a kuso.yaml body to the config-as-code apply
// endpoint. dryRun adds ?dryRun=1 so the server returns the plan only
// and writes nothing; rotateSecrets adds ?rotateSecrets=1. Body is sent
// as application/yaml. This is the config-as-code name for Apply.
func (k *KusoClient) ApplyConfig(project string, body []byte, dryRun, rotateSecrets bool) (*resty.Response, error) {
	return k.Apply(project, body, dryRun, rotateSecrets)
}

// GetProjectSpec GETs the project's current live state reconstructed
// as a kuso.yaml document. Returns the raw YAML in resp.Body().
func (k *KusoClient) GetProjectSpec(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/spec")
}

// GetProjectFull returns the project rollup (Describe) — project +
// services + envs in one call.
func (k *KusoClient) GetProjectFull(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project))
}

// ListRevisions returns the most recent revisions for one resource
// (kind ∈ {service, environment, addon, cron}). Limit defaults to 50
// on the server, hard cap 200.
func (k *KusoClient) ListRevisions(project, kind, name string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/revisions/" + esc(kind) + "/" + esc(name))
}

// ListEnvRevisions lists the changes recorded on one environment of a
// service (env-scoped variables, image, domains), resolved server-side.
func (k *KusoClient) ListEnvRevisions(project, service, env string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/revisions/service/" + esc(service) + "?env=" + url.QueryEscape(env))
}

// GetRevision returns one revision (full snapshot included).
func (k *KusoClient) GetRevision(project, id string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/revisions/" + esc(id))
}

// RevertRevision replays a stored snapshot through the matching
// update path (service, environment, addon). Informational revisions
// (secret writes, env creation, renames, crons) return 422.
func (k *KusoClient) RevertRevision(project, id string) (*resty.Response, error) {
	return k.RevertRevisionInEnv(project, id, "")
}

// UndoRevision restores a service's variables to their state from before a
// variable revision, undoing later variable changes with it. Only for
// revisions the server lists as undoable.
func (k *KusoClient) UndoRevision(project, id string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/revisions/" + esc(id) + "/revert?mode=undo")
}

// PlanUndoRevision is UndoRevision without the writes: it answers with the
// variables it would add, change and remove.
func (k *KusoClient) PlanUndoRevision(project, id string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/revisions/" + esc(id) + "/revert?mode=undo&dryRun=true")
}

// RevertRevisionInEnv replays a service revision onto one environment
// only (?env=). The server accepts that for image-only revisions and
// answers 422 for anything else; env "" is the service-wide replay.
func (k *KusoClient) RevertRevisionInEnv(project, id, env string) (*resty.Response, error) {
	path := "/api/projects/" + esc(project) + "/revisions/" + esc(id) + "/revert"
	if env != "" {
		path += "?env=" + url.QueryEscape(env)
	}
	return k.client.Post(path)
}

// RenameService clones the service + envs under newName and deletes
// the old. Implemented server-side as clone-then-delete because kube
// CRD names are immutable.
func (k *KusoClient) RenameService(project, service, newName string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"newName": newName})
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/rename")
}

// ExportProject streams a tar.gz of the project's spec (project +
// services + envs + addons + secrets) over a single response. The
// caller gets the raw bytes back via resp.Body().
func (k *KusoClient) ExportProject(project string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/export")
}

// ImportProject uploads a tarball produced by ExportProject. policy
// is one of "error" (default), "rename", "overwrite" — see the
// server's ExportHandler.Import for semantics.
func (k *KusoClient) ImportProject(tarball []byte, policy string) (*resty.Response, error) {
	k.client.SetBody(tarball)
	k.client.SetHeader("Content-Type", "application/gzip")
	path := "/api/projects/import"
	if policy != "" {
		path += "?policy=" + policy
	}
	return k.client.Post(path)
}

// GetDeployHook reports whether a service's deploy hook is enabled and,
// for editors, its URL. Read-only.
func (k *KusoClient) GetDeployHook(project, service string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service) + "/deploy-hook")
}

// EnableDeployHook enables (or, with rotate, replaces) a service's deploy
// hook and returns its URL.
func (k *KusoClient) EnableDeployHook(project, service string, rotate bool) (*resty.Response, error) {
	k.client.SetBody(map[string]bool{"rotate": rotate})
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/deploy-hook")
}

func (k *KusoClient) DeleteDeployHook(project, service string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/services/" + esc(service) + "/deploy-hook")
}
