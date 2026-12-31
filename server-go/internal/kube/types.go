package kube

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Group + version for our CRDs. The "kuso" Kuso CRD (group config) lives
// in the same group despite the historical filename `kuso.dev_kusoes.yaml`
// — the actual metadata.name is kusoes.application.kuso.sislelabs.com.
const (
	GroupName = "application.kuso.sislelabs.com"
	Version   = "v1alpha1"
)

// GVRs for each CRD plural. These are the canonical
// schema.GroupVersionResource values used with dynamic.Interface.
var (
	GVRKuso         = schema.GroupVersionResource{Group: GroupName, Version: Version, Resource: "kusoes"}
	GVRProjects     = schema.GroupVersionResource{Group: GroupName, Version: Version, Resource: "kusoprojects"}
	GVRServices     = schema.GroupVersionResource{Group: GroupName, Version: Version, Resource: "kusoservices"}
	GVREnvironments = schema.GroupVersionResource{Group: GroupName, Version: Version, Resource: "kusoenvironments"}
	GVRAddons       = schema.GroupVersionResource{Group: GroupName, Version: Version, Resource: "kusoaddons"}
	GVRBuilds       = schema.GroupVersionResource{Group: GroupName, Version: Version, Resource: "kusobuilds"}
	GVRCrons        = schema.GroupVersionResource{Group: GroupName, Version: Version, Resource: "kusocrons"}
	GVRRuns         = schema.GroupVersionResource{Group: GroupName, Version: Version, Resource: "kusoruns"}
)

// ---- KusoProject ---------------------------------------------------------

// KusoProject mirrors application.kuso.sislelabs.com_kusoprojects.yaml.
type KusoProject struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KusoProjectSpec `json:"spec,omitempty"`
	Status map[string]any  `json:"status,omitempty"`
}

type KusoProjectSpec struct {
	Description string                 `json:"description,omitempty"`
	BaseDomain  string                 `json:"baseDomain,omitempty"`
	DefaultRepo *KusoRepoRef           `json:"defaultRepo,omitempty"`
	GitHub      *KusoProjectGithubSpec `json:"github,omitempty"`
	Previews    *KusoPreviewsSpec      `json:"previews,omitempty"`
	// DependencyUpdates is the project default for automated dependency
	// bump PRs; a service's own block overrides it field by field.
	DependencyUpdates *KusoDependencyUpdates `json:"dependencyUpdates,omitempty"`
	// Namespace is the execution namespace for this project's child
	// resources (KusoService, KusoEnvironment, KusoAddon, KusoBuild,
	// and the per-service Secrets). The KusoProject CR itself always
	// lives in the server's home namespace. Empty = use the home
	// namespace (the existing single-tenant behaviour).
	Namespace string `json:"namespace,omitempty"`
	// Placement is the project-default node-pinning policy. Services
	// without their own placement inherit it. New environments
	// derived from a service inherit the service's effective
	// placement (with project as fallback).
	Placement *KusoPlacement `json:"placement,omitempty"`
	// AlwaysOn overrides per-service sleep config: when true, every
	// service in the project runs with sleep.enabled=false regardless
	// of what's set on KusoService.spec.sleep. Lets a project opt out
	// of scale-to-zero globally — useful for projects where any cold-
	// start cost is unacceptable (low-traffic but latency-sensitive,
	// background processors, etc).
	AlwaysOn bool `json:"alwaysOn,omitempty"`
	// ConfigAsCode controls kuso.yaml-on-push. Nil = default
	// (enabled). When Enabled is false, a push never triggers a
	// config apply.
	ConfigAsCode *KusoConfigAsCode `json:"configAsCode,omitempty"`
	// IncidentMonitoring opts this project into the incident-response
	// agent. The agent only investigates crashes/alerts/node events for
	// projects with this set to true — opt-in, so a noisy or low-priority
	// project doesn't burn agent runs. Defaults to false (not monitored).
	// Gated additionally by the global KUSO_INCIDENT_AGENT enable.
	IncidentMonitoring bool `json:"incidentMonitoring,omitempty"`
	// NetworkPolicy and Quota feed the kusoproject chart. nil (and every
	// unset field) keeps the chart defaults.
	NetworkPolicy *KusoProjectNetworkPolicy `json:"networkPolicy,omitempty"`
	Quota         *KusoProjectQuota         `json:"quota,omitempty"`
	// RequestLimits is the project default for its services' ingress
	// limits; a service's own spec.requestLimits wins field by field.
	RequestLimits *KusoRequestLimits `json:"requestLimits,omitempty"`
	// Uptime opts the whole project out of uptime checks. nil = checked.
	Uptime *KusoProjectUptime `json:"uptime,omitempty"`
	// Environments are the project's environments other than production.
	Environments []KusoProjectEnvironment `json:"environments,omitempty"`
}

// KusoProjectUptime is the project-level uptime-check opt-out.
type KusoProjectUptime struct {
	Disabled bool `json:"disabled,omitempty"`
}

// KusoServiceUptime is a service's uptime-check settings. Read off the
// service CR by the uptime loop; not mirrored onto envs.
type KusoServiceUptime struct {
	Disabled bool `json:"disabled,omitempty"`
	// Path overrides the checked path. Empty falls back to
	// healthcheck.path, then "/". Setting healthcheck.path would also
	// switch the pod's kube probes to HTTP; this doesn't.
	Path string `json:"path,omitempty"`
}

// KusoServiceVerify is how kuso checks a new version once it serves. Read
// off the service CR by the deploy check loop; not mirrored onto envs.
type KusoServiceVerify struct {
	// Window is how long the deploy check watches a new version before it
	// gives a verdict ("2m" when empty).
	Window string `json:"window,omitempty"`
	// Guard goes back to the version that served before when the verdict
	// is regressed. Never after a release hook ran on the new image.
	Guard bool `json:"guard,omitempty"`
	// Checks are HTTP requests the new version must answer as expected.
	Checks []KusoVerifyCheck `json:"checks,omitempty"`
}

// Deploy check window bounds and default.
const (
	VerifyWindowDefault = 2 * time.Minute
	VerifyWindowMin     = 30 * time.Second
	VerifyWindowMax     = 30 * time.Minute
)

// WatchWindow is how long the deploy check watches; nil or an unreadable
// window gives the default.
func (v *KusoServiceVerify) WatchWindow() time.Duration {
	if v == nil || v.Window == "" {
		return VerifyWindowDefault
	}
	d, err := time.ParseDuration(v.Window)
	if err != nil || d < VerifyWindowMin || d > VerifyWindowMax {
		return VerifyWindowDefault
	}
	return d
}

// KusoVerifyCheck is one GET against the new version.
type KusoVerifyCheck struct {
	Path string `json:"path"`
	// Status is the expected HTTP status (200 when 0).
	Status int `json:"status,omitempty"`
	// Contains, when set, must appear in the first 64 KiB of the body.
	Contains       string `json:"contains,omitempty"`
	TimeoutSeconds int    `json:"timeoutSeconds,omitempty"`
}

// KusoProjectNetworkPolicy is spec.networkPolicy on KusoProject.
type KusoProjectNetworkPolicy struct {
	Enabled                *bool    `json:"enabled,omitempty"`
	PlatformNamespace      string   `json:"platformNamespace,omitempty"`
	ExtraBlockCIDRs        []string `json:"extraBlockCIDRs,omitempty"`
	ExtraIngressNamespaces []string `json:"extraIngressNamespaces,omitempty"`
	// NodeBlockCIDRs is written by the server (envisolation.Syncer) with
	// the nodes' public IPs; ExtraBlockCIDRs stays the operator's own list.
	NodeBlockCIDRs []string `json:"nodeBlockCIDRs,omitempty"`
	// EnvIsolation turns on the env-aware ingress rules (ISO-3). Only
	// flipped through the env-isolation endpoint, which refuses while
	// any env pod is still unlabelled.
	EnvIsolation *bool `json:"envIsolation,omitempty"`
	// IsolateNonProdEnvs (with EnvIsolation) isolates non-production envs
	// from each other as well (ISO-4). On for new projects; existing ones
	// opt in through the env-isolation endpoint.
	IsolateNonProdEnvs *bool `json:"isolateNonProdEnvs,omitempty"`
	// KnownEnvScopes adds env scopes the chart treats as isolated on top
	// of the ones it reads from the project's env CRs.
	KnownEnvScopes []string `json:"knownEnvScopes,omitempty"`
	// AddonScopes maps each addon CR of an env-isolated project to
	// "production" or the env scope it is a clone for. Written by the
	// server (envisolation.Syncer).
	AddonScopes map[string]string `json:"addonScopes,omitempty"`
	// InstanceDBEgress: nil/true keeps the legacy project-wide egress to
	// the instance Postgres; false leaves only the per-addon rule.
	InstanceDBEgress *bool `json:"instanceDBEgress,omitempty"`
}

// KusoProjectQuota is spec.quota on KusoProject (ResourceQuota +
// LimitRange). Quantities are kube quantity strings.
type KusoProjectQuota struct {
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

// KusoConfigAsCode is the spec.configAsCode block on KusoProject.
type KusoConfigAsCode struct {
	// No omitempty: the CRD defaults enabled to true, so a dropped false
	// re-enabled config-as-code on the next typed project write.
	Enabled bool `json:"enabled"`
	// AllowPrune lets a push honour kuso.yaml `prune: true` (deleting
	// services, addons and crons absent from the file). Off by default:
	// anyone who can push to the default branch could otherwise delete
	// production resources.
	AllowPrune bool `json:"allowPrune,omitempty"`
}

// KusoPlacement pins workloads to a subset of cluster nodes. Either
// `labels` (matching node labels — kuso prefixes them with
// kuso.sislelabs.com/ behind the scenes) or `nodes` (specific
// hostnames) or both. Empty placement = schedule anywhere.
//
// Multiple labels AND together (all must match). The `nodes` list ORs
// with the labels: a node satisfies placement if it matches all
// labels AND is in nodes (when nodes is set), or matches all labels
// (when nodes is empty).
type KusoPlacement struct {
	Labels map[string]string `json:"labels,omitempty"`
	Nodes  []string          `json:"nodes,omitempty"`
}

// Placement *matching rules* (PlacementMatchesNode, CountPlacementMatches,
// NodeIdentity) live in internal/placement now. The kube package keeps
// only the wire type (KusoPlacement above) — types-and-client layer,
// no business rules. Importing internal/placement avoids the previous
// "shared rule with no good home" smell.

type KusoRepoRef struct {
	URL           string `json:"url,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	Path          string `json:"path,omitempty"`
	// Provider names the VCS host: "github" or "gitlab". Optional — when
	// empty it's inferred from the URL host (see RepoProviderForURL). Set
	// explicitly only for self-hosted hosts the inference can't recognise.
	Provider string `json:"provider,omitempty"`
	// TokenSecret references a kube Secret holding a private-repo clone
	// credential (currently GitLab: a deploy / project-access / personal
	// token). Empty for public repos and for GitHub (which authenticates
	// via the App installation, not a stored token). The build reads it
	// into the clone container. Name of the Secret in the project ns; the
	// token lives under RepoTokenSecretKey.
	TokenSecret string `json:"tokenSecret,omitempty"`
	// PrivateSubmodules are the repos ("host/owner/name", see SubmoduleRepos)
	// a build may fetch as submodules with the clone token. Services and
	// builds only; read them through SubmodulesOf.
	PrivateSubmodules []string `json:"privateSubmodules,omitempty"`
}

type KusoProjectGithubSpec struct {
	InstallationID int64 `json:"installationId,omitempty"`
}

type KusoPreviewsSpec struct {
	Enabled bool `json:"enabled,omitempty"`
	TTLDays int  `json:"ttlDays,omitempty"`
	// BaseDomain overrides the domain used to build preview hosts.
	// When set, previews are <short>-pr-<N>.<BaseDomain> (e.g.
	// frontend-pr-35.gadgets.example) instead of using the project's
	// spec.baseDomain (typically the kuso-managed *.example.com
	// base). Lets previews live under the same custom domain
	// production serves on. Requires wildcard DNS for *.<BaseDomain>
	// + a working cert-manager HTTP-01 issuer (preview certs are
	// minted per-host from env.spec.host, no chart change needed).
	BaseDomain string `json:"baseDomain,omitempty"`
	// SkipDrafts: draft pull requests get no preview until marked ready
	// for review.
	SkipDrafts bool `json:"skipDrafts,omitempty"`
	// RequireLabel: only pull requests carrying this label get a preview.
	// Empty = no label gate.
	RequireLabel string `json:"requireLabel,omitempty"`
	// BasicAuthSecret names a Secret in the project's namespace holding
	// htpasswd lines under key "users". When set, every preview's ingress
	// requires those credentials (ISO-12). Empty = previews are public.
	BasicAuthSecret string `json:"basicAuthSecret,omitempty"`
	// BranchEnvs gives every push to a matching branch its own preview
	// environment, no pull request needed. nil = off.
	BranchEnvs *KusoBranchEnvsSpec `json:"branchEnvs,omitempty"`
	// ReclaimAfterDays deletes previews and branch envs that got no push
	// for this many days (with a warning a day before); the next push
	// brings them back. nil = DefaultReclaimAfterDays, 0 = never.
	ReclaimAfterDays *int `json:"reclaimAfterDays,omitempty"`
}

// KusoBranchEnvsSpec configures branch environments.
type KusoBranchEnvsSpec struct {
	// Pattern selects the branches, e.g. "agent/*" ("*" also matches "/").
	Pattern string `json:"pattern,omitempty"`
	// TTL is how long a branch env lives after its last push, as a Go
	// duration ("72h"). Empty = DefaultBranchEnvTTL.
	TTL string `json:"ttl,omitempty"`
	// Max caps how many branch envs the project runs at once.
	// 0 = DefaultBranchEnvMax.
	Max int `json:"max,omitempty"`
}

// ---- KusoService ---------------------------------------------------------

// KusoService mirrors application.kuso.sislelabs.com_kusoservices.yaml.
type KusoService struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KusoServiceSpec `json:"spec,omitempty"`
	Status map[string]any  `json:"status,omitempty"`
}

type KusoServiceSpec struct {
	Project string `json:"project"`
	// DisplayName is a free-form label shown in the UI (canvas
	// label, overlay header). Decoupled from the CR name + URL slug
	// so renaming the visual label is fast (one PATCH) and doesn't
	// recreate kube resources. Empty = UI falls back to the slug.
	// Validation: letters/numbers/spaces/hyphens, max 60 chars.
	DisplayName string `json:"displayName,omitempty"`
	// Internal=true skips the Ingress + TLS for this service. The
	// in-cluster Service still exists, so other pods can reach it
	// via ${{ svc.URL }}, but no Ingress rule is rendered + no
	// public DNS / cert is provisioned. Useful for backend
	// services consumed only by sibling pods. Workers (runtime=
	// worker) implicitly have no Ingress regardless of this flag.
	Internal bool `json:"internal,omitempty"`
	// PrivateEgress, when true, denies this service's pods egress to
	// the public internet — they can still reach sibling pods, DNS,
	// and the in-cluster registry. Default false: pods CAN reach the
	// internet (most apps call external APIs). The kusoenvironment
	// chart stamps the kuso.sislelabs.com/network-egress-public label
	// on the pod template unless this is true; the kusoproject
	// NetworkPolicy's allow-public-egress rule keys on that label.
	// Mirrored onto every KusoEnvironment owned by this service.
	PrivateEgress bool `json:"privateEgress,omitempty"`
	// PlatformAPIEgress, when true, allows this service's pods to call
	// the kuso API over in-cluster DNS (http://kuso-server). The default
	// project NetworkPolicy denies all cluster-internal egress, so an
	// app that orchestrates kuso (creates domains, projects, …) needs
	// this opt-in. The kusoenvironment chart stamps the
	// kuso.sislelabs.com/network-egress-platform-api pod label; the
	// kusoproject NetworkPolicy's allow-platform-api-egress rule keys on
	// it. Mirrored onto every KusoEnvironment owned by this service.
	PlatformAPIEgress bool `json:"platformApiEgress,omitempty"`
	// Stopped hard-stops the service: pinned to 0 replicas and NOT woken
	// by traffic (unlike sleep, which the activator wakes on the next
	// request). A stopped service's visitors get a "service stopped" 503
	// until it's explicitly started. Mirrored onto every KusoEnvironment
	// owned by this service so the operator (pin replicas 0) and the
	// activator (don't wake) both see it.
	Stopped bool         `json:"stopped,omitempty"`
	Repo    *KusoRepoRef `json:"repo,omitempty"`
	Runtime string       `json:"runtime,omitempty"`
	// Dockerfile overrides the Dockerfile filename for runtime=dockerfile
	// builds, relative to repo.path. Empty = "Dockerfile". Lets a monorepo
	// service build from e.g. "apps/web/Dockerfile.dev". Ignored for
	// non-dockerfile runtimes.
	Dockerfile string `json:"dockerfile,omitempty"`
	// WatchPaths gates GitHub push-triggered builds: glob patterns
	// relative to the repo root (`apps/web/**`, `packages/ui/**`). A push
	// builds this service only when a changed file matches one. Empty =
	// every push builds it. Manual triggers and PR previews ignore it.
	WatchPaths []string `json:"watchPaths,omitempty"`
	Command    []string `json:"command,omitempty"`
	// FromService — for runtime=worker, the sibling service whose
	// image to reuse. Empty = the worker has its own repo + builds.
	FromService string       `json:"fromService,omitempty"`
	Port        int32        `json:"port,omitempty"`
	Domains     []KusoDomain `json:"domains,omitempty"`
	EnvVars     []KusoEnvVar `json:"envVars,omitempty"`
	// SharedEnvKeys is the per-service opt-in list of keys to inherit
	// from project-shared + instance-shared secrets. Empty list +
	// nil are distinct: nil means "legacy, mount all keys" (preserved
	// for pre-v0.16.10 services on upgrade); a non-nil empty list
	// means "inherit nothing." Operator chart renders one env entry
	// per key (with valueFrom.secretKeyRef) rather than an envFrom
	// blanket mount, so adding a new key to the shared secret does
	// not silently leak into services that didn't subscribe.
	//
	// Wire: kuso env share/unshare commands; dashboard chip toggle
	// in the Variables tab. Migration: on first reconcile after
	// upgrade, the server populates this list with whatever keys the
	// service's most recent build's env-detect scan saw, falling back
	// to "all current project-shared keys" when the build never ran
	// env-detect (zero-pod-restart safe).
	//
	// NOTE: NO omitempty. nil and []string{} are semantically distinct
	// (nil = legacy mount-all, empty = inherit-nothing), and omitempty
	// would drop a non-nil empty slice on the wire — collapsing empty
	// back to nil and silently re-subscribing the service to every key.
	// That broke `kuso env unshare`-to-zero. Keep it explicit.
	SharedEnvKeys []string `json:"sharedEnvKeys"`
	// SubscribedAddons is the per-service opt-in list of project addon
	// short names whose <addon>-conn secret gets mounted into this
	// service's pods. nil = legacy (every project addon auto-mounted,
	// pre-v0.16.23 behavior); non-nil = explicit subscription, the
	// operator only mounts the listed addons.
	//
	// Solves the over-sharing problem where a frontend pod had
	// DATABASE_URL/REDIS_URL/NATS_URL leaked into its env even though
	// the frontend code never reads them. Migration seeds existing
	// services with every project addon so the upgrade is zero-churn.
	// Wire: future kuso addon subscribe/unsubscribe commands +
	// dashboard chip toggle alongside the SharedEnvKeys chips.
	//
	// NO omitempty, same reason as SharedEnvKeys: an empty list must
	// survive the wire so "subscribe to no addons" (e.g. a public
	// frontend that must not hold DATABASE_URL) doesn't collapse to nil
	// and re-mount every addon.
	SubscribedAddons []string       `json:"subscribedAddons"`
	Scale            *KusoScaleSpec `json:"scale,omitempty"`
	// RequestLimits caps what this service may ask of the shared ingress.
	// Unset fields fall back to the project's, then the chart default.
	RequestLimits *KusoRequestLimits `json:"requestLimits,omitempty"`
	Sleep         *KusoServiceSleep  `json:"sleep,omitempty"`
	// Healthcheck, when its Path is set, makes the env render an HTTP
	// readiness AND liveness probe against it. Propagated onto every
	// owned KusoEnvironment. Nil/empty Path = default TCP probes, no
	// liveness (the pre-v0.18.x behaviour).
	Healthcheck *KusoHealthcheck `json:"healthcheck,omitempty"`
	// StopGraceSeconds is how long a pod may finish its work after SIGTERM.
	// 0 = the Kubernetes default, 30. Copied to every env.
	StopGraceSeconds int `json:"stopGraceSeconds,omitempty"`
	// TCPLiveness adds a TCP liveness probe (and a 5s instead of 60s
	// readiness failure window) to the default TCP probes, so a process
	// whose listener died is restarted. Set on services created from
	// v0.42.5; existing services opt in via PATCH, since turning it on
	// rolls the service's pods. No effect when Healthcheck.Path is set.
	TCPLiveness bool `json:"tcpLiveness,omitempty"`
	// Resources is the pod CPU/memory requests+limits, shaped exactly
	// like a k8s ResourceRequirements ({"requests":{...},"limits":{...}}).
	// Free-form map so the chart's `toYaml .Values.resources` renders it
	// verbatim. Propagated onto every owned KusoEnvironment (the env
	// chart already consumes .Values.resources). Nil = chart default.
	Resources map[string]any `json:"resources,omitempty"`
	// SecurityContext opts a service into extra Linux capabilities and/or
	// privilege escalation. Nil keeps kuso's default (drop ALL, no
	// escalation). Propagated onto every owned KusoEnvironment.
	SecurityContext *KusoSecurityContext `json:"securityContext,omitempty"`
	Static          *KusoStaticSpec      `json:"static,omitempty"`
	Buildpacks      *KusoBuildpacksSpec  `json:"buildpacks,omitempty"`
	// BuildArgs is the supported NON-SECRET build-time value channel. Each
	// KEY=VALUE is passed to the image build (dockerfile: `--build-arg
	// KEY=VAL` consumed by a matching `ARG KEY`; nixpacks: injected as an
	// `ENV KEY VALUE` line in the generated Dockerfile; static: exported into
	// the build command's env) — true build-time
	// constants, identical across every environment. Distinct from EnvVars,
	// which are the service's RUNTIME env (only literal, non-secret EnvVars
	// additionally reach the build via BuildEnv). BuildArgs values are plain
	// user-authored strings: a secretKeyRef can NEVER be expressed here (the
	// API only writes a string map, never a valueFrom), so these values are
	// safe to persist in the published image. Keys must be POSIX env-var
	// identifiers (validated on write); a secret-ref-shaped value is defensively
	// dropped at render. The buildpacks strategy does not consume BuildArgs
	// (it has its own project-descriptor arg mechanism).
	BuildArgs map[string]string `json:"buildArgs,omitempty"`
	// PublicEnv names env vars baked as __KUSO_RUNTIME_<KEY>__ sentinels at
	// build. The pod gets KUSO_PUBLIC_ENV listing them; the image's own
	// entrypoint does the substitution at start (kuso ships no wrapper).
	PublicEnv []string `json:"publicEnv,omitempty"`
	// Image is set on runtime=image services to point at an existing
	// registry image. The propagation step copies this onto every
	// KusoEnvironment so the chart pulls the image directly without a
	// build. Other runtimes leave this nil; the build poller writes
	// the env's Image after a successful kaniko run.
	Image *KusoImage `json:"image,omitempty"`
	// Placement overrides the project-level placement for this
	// service. Nil falls through to the project's placement; empty
	// (non-nil) explicitly clears it.
	Placement *KusoPlacement `json:"placement,omitempty"`
	// Files are mounted into every pod at their own path.
	Files []KusoFile `json:"files,omitempty"`
	// Volumes are the persistent disks mounted into every pod. The
	// operator chart turns each into a PVC + a volumeMount under the
	// requested mountPath. Drives nothing on its own — the user
	// must configure their app to write to the mountPath.
	Volumes []KusoVolume `json:"volumes,omitempty"`
	// Github stamps the GitHub App installation that owns this
	// service's repo. Mirrors KusoProjectGithubSpec but per-service
	// so different services can attach to different installations
	// (different orgs, accounts, etc).
	Github *KusoServiceGithubSpec `json:"github,omitempty"`
	// Previews lets a service opt out of PR previews even when the
	// project-level toggle is on. Useful for shared workers, crons,
	// internal-only services that don't make sense as throwaway URLs.
	// Nil = inherit project setting.
	Previews *KusoServicePreviews `json:"previews,omitempty"`
	// DependencyUpdates overrides the project's dependency-bump settings
	// for this service. Nil = inherit.
	DependencyUpdates *KusoDependencyUpdates `json:"dependencyUpdates,omitempty"`
	// Release configures a release hook that runs as a Job BEFORE
	// the new image is promoted onto the env's deployment. Heroku-
	// style: typically `./bin/migrate` or `npx prisma migrate deploy`.
	// On non-zero exit the build is marked release-failed and the
	// env's image tag is NOT patched — existing pods keep running
	// on the previous image. Mirrored onto every owned env so the
	// build poller can read it off either CR.
	Release *KusoReleaseSpec `json:"release,omitempty"`
	// SnapshotBeforeDeploy, when true, snapshots the service's subscribed
	// postgres addon(s) BEFORE the release hook (migration) runs, so a bad
	// migration has a one-click restore. Only fires when a release hook is
	// also present. Mirrored onto every owned env.
	SnapshotBeforeDeploy bool `json:"snapshotBeforeDeploy,omitempty"`
	// WaitForCI holds webhook-triggered builds (push + PR preview) queued
	// until the commit's GitHub checks/statuses, excluding kuso's own
	// kuso/* contexts, are green. Read by builds.create + the poller's
	// CI gate; service-level only (not mirrored onto envs).
	WaitForCI bool `json:"waitForCI,omitempty"`
	// StrictBuildSecrets stops Dockerfile builds from receiving
	// credential-bearing build env (builds.IsBuildSecretLiteral) as
	// build-args; they then arrive only as BuildKit secrets. Off keeps the
	// legacy build-arg path so existing `ARG DATABASE_URL` Dockerfiles build.
	StrictBuildSecrets bool `json:"strictBuildSecrets,omitempty"`
	// AutoDeployPaused stops GitHub pushes from building this service.
	// Manual deploys, deploy hooks and PR previews still run.
	AutoDeployPaused bool `json:"autoDeployPaused,omitempty"`
	// Uptime holds the uptime-check opt-out and path. nil = checked at
	// the default path.
	Uptime *KusoServiceUptime `json:"uptime,omitempty"`
	// Verify holds the deploy check settings: watch window, guard, checks.
	Verify *KusoServiceVerify `json:"verify,omitempty"`
}

// RegistryImage reports a service that runs an image from a registry instead
// of building one: runtime=image, or a worker given its own image rather than
// a sibling's.
func (s *KusoServiceSpec) RegistryImage() bool {
	if s.Runtime == "image" {
		return true
	}
	return s.Runtime == "worker" && s.FromService == "" && s.Image != nil && s.Image.Repository != ""
}

// KusoReleaseSpec configures a release hook. The Job uses the new
// build's image, the env's effective envVars + envFromSecrets, and
// runs Command. TimeoutSeconds caps the Job; on timeout it's marked
// release-failed and the deployment never rolls. Empty Command means
// "no release hook" — the field's presence with empty Command is
// equivalent to the field being absent.
type KusoReleaseSpec struct {
	Command        []string `json:"command,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	// Rehearse holds a production deploy until the hook has passed on a
	// throwaway copy of production's Postgres (internal/rehearsal).
	Rehearse bool `json:"rehearse,omitempty"`
}

const (
	defaultReleaseTimeoutSeconds = 900
	// MaxReleaseTimeoutSeconds is the longest a release hook may run. What
	// waits for one is bounded above it.
	MaxReleaseTimeoutSeconds = 2 * 60 * 60
)

// Timeout is how long the hook may run.
func (r *KusoReleaseSpec) Timeout() time.Duration {
	if r == nil || r.TimeoutSeconds <= 0 {
		return defaultReleaseTimeoutSeconds * time.Second
	}
	return time.Duration(r.TimeoutSeconds) * time.Second
}

type KusoDependencyUpdates struct {
	// Enabled nil = inherit (project level: on).
	Enabled *bool `json:"enabled,omitempty"`
	// Automerge is minor | all | off; "" = inherit.
	Automerge string `json:"automerge,omitempty"`
}

// KusoServicePreviews carries the per-service preview opt-out + the
// reviewer-facing flags that turn a preview into a client-review URL.
// Disabled / ReviewURL are explicit user toggles; nil pointer = all
// defaults. We don't model "Enabled" here because the source of truth
// for ON is the project-level toggle — services can only OFF themselves
// out of it.
type KusoServicePreviews struct {
	Disabled bool `json:"disabled,omitempty"`
	// Seed is an optional shell command run as a one-shot Job after
	// the preview's addons reach Ready, before the reviewer URL goes
	// live. Runs in a clone of the build image with the same env vars
	// the runtime pod would see. Use it to populate a fresh DB:
	//   previews: { seed: "npm run db:seed" }
	// Failure surfaces on the reviewer page as "seed failed — retry?"
	// rather than crashlooping the app.
	Seed string `json:"seed,omitempty"`
}

// KusoServiceGithubSpec is the per-service variant of the project-
// level GH spec. Same wire shape — installationId is what the
// builder uses to mint clone tokens.
type KusoServiceGithubSpec struct {
	InstallationID int64 `json:"installationId,omitempty"`
}

// KusoVolume mounts a persistent disk into the service's pods.
// SizeGi defaults to 1 when zero. StorageClass empty = use the
// cluster default. ReadWriteOnce single-node access by default;
// ReadWriteMany is opt-in for clusters that have a CSI driver
// supporting it (k3s/Hetzner local-path doesn't).
type KusoVolume struct {
	Name         string `json:"name"`
	MountPath    string `json:"mountPath"`
	SizeGi       int    `json:"sizeGi,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	AccessMode   string `json:"accessMode,omitempty"` // RWO|RWX, default RWO
	// Backup schedules backups of the volume's contents. Only the
	// production env carries it (VolumesForEnv).
	Backup *KusoVolumeBackup `json:"backup,omitempty"`
}

// KusoVolumeBackup schedules encrypted backups of one service volume.
type KusoVolumeBackup struct {
	Enabled bool `json:"enabled"`
	// Schedule is a 5-field cron expression in UTC.
	Schedule string `json:"schedule,omitempty"`
	// RetentionDays prunes older backups; 0 keeps them forever, nil is 14.
	RetentionDays *int `json:"retentionDays,omitempty"`
	// StopDuring stops the service while its volume is copied.
	StopDuring bool `json:"stopDuring,omitempty"`
}

// VolumesForEnv is what an env CR carries of its service's volumes. A
// schedule belongs to production: a preview or an env clone would back up
// throwaway data on a schedule nobody asked for.
func VolumesForEnv(vols []KusoVolume, production bool) []KusoVolume {
	if production || len(vols) == 0 {
		return vols
	}
	out := make([]KusoVolume, len(vols))
	for i, v := range vols {
		v.Backup = nil
		out[i] = v
	}
	return out
}

// AnnVolumeHold is set on an env while kuso keeps it stopped for a volume
// backup or restore. spec.stopped then is the pause, not the user's choice.
const AnnVolumeHold = "kuso.sislelabs.com/volume-hold"

// IsProductionEnv reports whether e is its service's production env. Env
// group clones also carry kind=production, so the env label decides. An env
// with neither label nor kind counts as production, so production's guards
// apply to it.
func IsProductionEnv(e *KusoEnvironment) bool {
	if g := e.Labels[LabelEnv]; g != "" {
		return g == "production"
	}
	return !IsPreviewEnv(e) && e.Spec.Kind != "custom"
}

type KusoDomain struct {
	Host string `json:"host,omitempty"`
	// TLS is whether the host is served over HTTPS. Not omitempty: the CRD
	// defaults a missing value to true.
	TLS bool `json:"tls"`
	// TLSSecret names a pre-provisioned TLS secret for this host.
	// Set for wildcard hosts ("*.example.com"): cert-manager can't
	// HTTP-01 a wildcard, so the operator provisions one DNS-01 cert
	// out of band and the chart serves it directly (no per-host LE
	// issuance for covered subdomains).
	TLSSecret       string `json:"tlsSecret,omitempty"`
	KusoDomainRules `json:",inline"`
}

// KusoDomainRules is how one exact host is routed beyond "everything on
// this host goes to the service". Set on KusoService.spec.domains and
// carried to the environment as spec.domainRoutes.
type KusoDomainRules struct {
	// Path limits the domain to a path and everything under it
	// ("/api"); empty = the whole host. Another service of the same
	// project may serve other paths of the host.
	Path string `json:"path,omitempty" yaml:"path,omitempty"`
	// StripPath removes Path before the request reaches the app.
	StripPath bool `json:"stripPath,omitempty" yaml:"stripPath,omitempty"`
	// RedirectTo is a hostname every request is redirected to (path and
	// query kept) instead of reaching the app.
	RedirectTo string `json:"redirectTo,omitempty" yaml:"redirectTo,omitempty"`
	// Headers are set on every response.
	Headers map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
}

// IsZero reports whether the domain is routed plainly.
func (r KusoDomainRules) IsZero() bool {
	return r.Path == "" && !r.StripPath && r.RedirectTo == "" && len(r.Headers) == 0
}

// Equal compares two rule sets; nil and empty headers are the same.
func (r KusoDomainRules) Equal(o KusoDomainRules) bool {
	return r.Path == o.Path && r.StripPath == o.StripPath && r.RedirectTo == o.RedirectTo && maps.Equal(r.Headers, o.Headers)
}

// KusoDomainRoute is the rules of one of an environment's hosts.
type KusoDomainRoute struct {
	Host            string `json:"host"`
	KusoDomainRules `json:",inline"`
}

// PublicDomain is the domain a service's public URL is built from: the
// first that serves the whole host, else the first that serves the app
// at all. A redirect is never it.
func PublicDomain(ds []KusoDomain) (KusoDomain, bool) {
	var found KusoDomain
	for _, d := range ds {
		if d.Host == "" || d.RedirectTo != "" {
			continue
		}
		if d.Path == "" {
			return d, true
		}
		if found.Host == "" {
			found = d
		}
	}
	return found, found.Host != ""
}

// KusoWildcardDomain is one wildcard host served by an env with a
// pre-provisioned TLS secret. Rendered by the kusoenvironment chart as
// a separate Ingress WITHOUT the cert-manager annotation: routing for
// every matching subdomain, TLS from the named secret, zero per-host
// certificates. This is what lifts the Let's Encrypt ~50 certs/week
// ceiling for platforms hosting many tenant subdomains.
type KusoWildcardDomain struct {
	Host string `json:"host"`
	// omitempty (MED-8): without it a full-PUT round-trip materializes
	// "tlsSecret":"" on the CR, and the chart's unconditional
	// `secretName: {{ .tlsSecret | quote }}` then emits a present-but-empty
	// TLS ref — an invalid Ingress that never serves certs. omitempty drops
	// the field when unset so the chart's `with`/`if` guard sees it absent.
	TLSSecret string `json:"tlsSecret,omitempty"`
}

// KusoEnvVar is intentionally permissive (preserve-unknown-fields on items)
// so we can round-trip whatever envFrom shapes the operator produces.
// Name + Value cover the common case; everything else lands in Extra.
type KusoEnvVar struct {
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"`
	// ValueFrom is left as a free-form map so we don't lose
	// secretKeyRef/configMapKeyRef on round-trip until the consumer needs
	// them.
	ValueFrom map[string]any `json:"valueFrom,omitempty"`
	// Source is a read-only, server-set hint for the UI/CLI. Empty for
	// normal spec.envVars entries. "managed-secret" marks an entry that
	// was NOT in spec.envVars but enumerated from the kuso-managed
	// <service>-secrets envFrom mount, so the editor renders it as an
	// editable secret value. Never persisted onto the CR (json omitempty
	// + the reconcile/propagate paths only ever copy Name/Value/ValueFrom).
	Source string `json:"source,omitempty"`
	// Addon is the short addon name for Source="addon-secret" entries —
	// the addon whose conn Secret supplies this key. Read-only hint.
	Addon string `json:"addon,omitempty"`
}

type KusoScaleSpec struct {
	// Min: scale.min replicas. Pointer so JSON marshal includes the
	// field even when zero (omitempty would drop min=0, causing the
	// CRD's `default: 1` to kick in and silently clobber the user's
	// scale-to-zero intent). All readers handle nil as "use the
	// CRD default" so existing callers keep working.
	Min       *int `json:"min,omitempty"`
	Max       int  `json:"max,omitempty"`
	TargetCPU int  `json:"targetCPU,omitempty"`
	// HPA speed overrides. Unset = the env chart's conservative defaults
	// (120s scale-up window, +1 pod per 60s, 300s scale-down window). The
	// windows are pointers because 0 ("react immediately") is a real
	// setting, not "unset". ScaleUpPercent adds a second policy next to
	// the pods one; the HPA applies whichever allows more.
	ScaleUpStabilizationSeconds   *int `json:"scaleUpStabilizationSeconds,omitempty"`
	ScaleUpPods                   int  `json:"scaleUpPods,omitempty"`
	ScaleUpPercent                int  `json:"scaleUpPercent,omitempty"`
	ScaleDownStabilizationSeconds *int `json:"scaleDownStabilizationSeconds,omitempty"`
}

// KusoHealthcheck configures an optional HTTP health check. When Path is
// set the env chart renders an HTTP readiness AND liveness probe against
// it (so a hung-but-listening process is restarted instead of reading
// healthy). Empty Path = default TCP readiness/startup probes, no liveness.
// Port falls back to the service port; the timing fields fall back to the
// CRD defaults (5/10/2/3) when zero.
type KusoHealthcheck struct {
	Path                string `json:"path,omitempty"`
	Port                int32  `json:"port,omitempty"`
	InitialDelaySeconds int32  `json:"initialDelaySeconds,omitempty"`
	PeriodSeconds       int32  `json:"periodSeconds,omitempty"`
	TimeoutSeconds      int32  `json:"timeoutSeconds,omitempty"`
	FailureThreshold    int32  `json:"failureThreshold,omitempty"`
	// LivenessPath is the path whose failure restarts the pod, Path when
	// empty. LivenessFailureThreshold is FailureThreshold for it.
	LivenessPath             string `json:"livenessPath,omitempty"`
	LivenessFailureThreshold int32  `json:"livenessFailureThreshold,omitempty"`
}

// KusoCapabilities lists Linux capabilities to ADD to the container.
// kuso always drops ALL by default; entries here are added back on top.
// Names are the k8s short form without CAP_ (e.g. "SETUID", "SETGID").
type KusoCapabilities struct {
	Add []string `json:"add,omitempty"`
}

// KusoSecurityContext is the narrow, opt-in escape hatch for images that
// self-drop root at runtime (setpriv/gosu/su-exec). Nil = kuso's default
// hardened context (drop ALL, allowPrivilegeEscalation false). Only the
// fields set here relax that default.
type KusoSecurityContext struct {
	Capabilities             *KusoCapabilities `json:"capabilities,omitempty"`
	AllowPrivilegeEscalation *bool             `json:"allowPrivilegeEscalation,omitempty"`
	// HostUsers=false runs every pod of the service in a Kubernetes user
	// namespace (pod spec hostUsers: false), so in-container root maps to
	// an unprivileged host UID. Unlike the fields above it tightens the
	// default. nil or true = no user namespace.
	HostUsers *bool `json:"hostUsers,omitempty"`
}

// IsDefault reports whether c changes nothing (nil, no added capabilities,
// no escalation, no user namespace) and so renders the same as the
// hardened default.
func (c *KusoSecurityContext) IsDefault() bool {
	return c == nil ||
		((c.AllowPrivilegeEscalation == nil || !*c.AllowPrivilegeEscalation) &&
			(c.Capabilities == nil || len(c.Capabilities.Add) == 0) &&
			c.PodHostUsers() == nil)
}

// PodHostUsers is the value for a pod spec's hostUsers field: false when
// the service opted into a user namespace, otherwise nil so the pod spec
// stays exactly what it was before the field existed.
func (c *KusoSecurityContext) PodHostUsers() *bool {
	if c == nil || c.HostUsers == nil || *c.HostUsers {
		return nil
	}
	f := false
	return &f
}

// allowedAddCapabilities is the server-side allowlist of Linux
// capabilities a user may add via spec.securityContext. It is a small,
// deliberately safe set — the capabilities a normal service entrypoint
// legitimately needs (bind low ports, drop privileges, fix file
// ownership). Escape-equivalent capabilities (SYS_ADMIN, SYS_PTRACE,
// SYS_MODULE, NET_ADMIN, NET_RAW, …) are NOT here and are rejected.
//
// This is defense-in-depth that does NOT rely on the namespace
// PodSecurity `restricted` label: that label is applied as a
// non-clobbering patch and operators are explicitly invited to downgrade
// it per-namespace. The moment a namespace is relaxed to baseline, PSA
// stops blocking added caps — so the app layer must enforce its own
// allowlist on a field it fully controls.
var allowedAddCapabilities = map[string]struct{}{
	"NET_BIND_SERVICE": {}, // bind ports < 1024
	"CHOWN":            {}, // chown files at startup
	"DAC_OVERRIDE":     {}, // bypass file perms (common in entrypoints)
	"FOWNER":           {},
	"SETUID":           {}, // drop root via setuid
	"SETGID":           {},
	"SETPCAP":          {}, // needed by setpriv/gosu to narrow caps
	"KILL":             {},
}

// ValidateSecurityContext rejects a client-supplied securityContext that
// would grant a dangerous capability. Returns a non-nil error naming the
// offending capability; callers map it to HTTP 400. Nil ctx / nil
// capabilities are valid (they mean "use the hardened default").
func ValidateSecurityContext(sc *KusoSecurityContext) error {
	if sc == nil || sc.Capabilities == nil {
		return nil
	}
	for _, c := range sc.Capabilities.Add {
		name := strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(c)), "CAP_")))
		if name == "" {
			continue
		}
		if name == "ALL" {
			return fmt.Errorf("capability %q is not permitted; add only specific capabilities from the allowlist", c)
		}
		if _, ok := allowedAddCapabilities[name]; !ok {
			return fmt.Errorf("capability %q is not permitted (allowed: NET_BIND_SERVICE, CHOWN, DAC_OVERRIDE, FOWNER, SETUID, SETGID, SETPCAP, KILL)", c)
		}
	}
	return nil
}

// KusoRequestLimits bounds one service's use of the shared ingress
// (kusoenvironment/templates/ingress-limits.yaml). Counts are per
// Traefik replica and per Host. Zero means "not set here": the field is
// omitted from the CR so the next level's value, and finally the chart
// default, applies.
type KusoRequestLimits struct {
	// MaxConcurrent is the number of requests in flight at once; past it
	// the service answers 429. -1 = no cap.
	MaxConcurrent int `json:"maxConcurrent,omitempty"`
	// RatePerSecond is the sustained request rate; -1 = no rate limit
	// (overrides a project default).
	RatePerSecond int `json:"ratePerSecond,omitempty"`
	// Burst is how many requests may exceed the rate at once; unset =
	// RatePerSecond.
	Burst int `json:"burst,omitempty"`
}

// ResolveRequestLimits layers a service's limits over its project's,
// field by field. nil when neither sets anything.
func ResolveRequestLimits(project, service *KusoRequestLimits) *KusoRequestLimits {
	out := KusoRequestLimits{}
	for _, l := range []*KusoRequestLimits{project, service} {
		if l == nil {
			continue
		}
		if l.MaxConcurrent != 0 {
			out.MaxConcurrent = l.MaxConcurrent
		}
		if l.RatePerSecond != 0 {
			out.RatePerSecond = l.RatePerSecond
		}
		if l.Burst != 0 {
			out.Burst = l.Burst
		}
	}
	if out == (KusoRequestLimits{}) {
		return nil
	}
	return &out
}

// MinValue returns scale.Min as an int, falling back to the CRD default
// of 1 when the pointer is nil. All hot-path code reads through this
// helper so a nil/0 ambiguity can never produce the wrong replicaCount.
func (s *KusoScaleSpec) MinValue() int {
	if s == nil || s.Min == nil {
		return 1
	}
	return *s.Min
}

// SetMin sets scale.Min via the pointer. Convenience for callers that
// don't want to allocate the int themselves.
func (s *KusoScaleSpec) SetMin(v int) {
	s.Min = &v
}

// KusoServiceSleep: Enabled governs the PRODUCTION env only. Every
// non-production env (named envs like staging, env-group clones, PR
// previews) sleeps by default; NonProduction="off" opts the service out.
type KusoServiceSleep struct {
	Enabled      bool             `json:"enabled,omitempty"`
	AfterMinutes int              `json:"afterMinutes,omitempty"`
	WakeOn       *KusoServiceWake `json:"wakeOn,omitempty"`
	// NonProduction: "" or "on" = non-production envs sleep when idle
	// (the default); "off" = they never sleep.
	NonProduction string `json:"nonProduction,omitempty"`
	// ServeStale: while an env wakes, the activator answers anonymous
	// GET/HEAD with the last cacheable 200 it proxied for that URL.
	ServeStale bool `json:"serveStale,omitempty"`
}

// SleepNonProductionOff is the KusoServiceSleep.NonProduction value that
// opts a service's non-production envs out of default sleep.
const SleepNonProductionOff = "off"

// KusoServiceWake configures wake-on signals that should keep the
// deployment warm even when sleep would otherwise idle it. v1 ships
// ExcludePaths only: if any path on the service must always be reachable
// (third-party webhooks, payment callbacks), set it here and the whole
// deployment stays at min replicas. We can't route per-path inside a
// single deployment without extra ingress complexity, so the semantic
// is "if any path matters, the deployment stays warm." For per-path
// isolation, split into two services.
type KusoServiceWake struct {
	ExcludePaths []string `json:"excludePaths,omitempty"`
}

// ---- KusoEnvironment -----------------------------------------------------

// KusoEnvironment mirrors application.kuso.sislelabs.com_kusoenvironments.yaml.
type KusoEnvironment struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KusoEnvironmentSpec `json:"spec,omitempty"`
	Status map[string]any      `json:"status,omitempty"`
}

// KusoIPAllowList is a Traefik ipAllowList in front of one env.
type KusoIPAllowList struct {
	Ranges []string `json:"ranges,omitempty"`
	// BehindProxy takes the client from the last X-Forwarded-For entry.
	BehindProxy bool `json:"behindProxy,omitempty"`
}

// KusoMaintenance answers an env's ingress traffic with a 503 page while
// its pods keep running.
type KusoMaintenance struct {
	Enabled           bool   `json:"enabled,omitempty"`
	Message           string `json:"message,omitempty"`
	RetryAfterSeconds int    `json:"retryAfterSeconds,omitempty"`
}

// InMaintenance reports whether the env's maintenance page is on.
func (s *KusoEnvironmentSpec) InMaintenance() bool {
	return s.Maintenance != nil && s.Maintenance.Enabled
}

type KusoEnvironmentSpec struct {
	Project string `json:"project"`
	Service string `json:"service"`
	Kind    string `json:"kind,omitempty"`
	// EnvScope mirrors the CR's LabelEnv so the chart (which only sees
	// spec) can stamp it on pods for the env-isolation NetworkPolicies.
	// Never set by hand: toUnstructured derives it on every write.
	EnvScope string `json:"envScope,omitempty"`
	// DisableServiceLinks drops the Docker-link env vars kubelet injects
	// for every Service in the namespace (ISO-13). Set on env CRs created
	// since it exists (CreateKusoEnvironment), so no running pod rolls.
	DisableServiceLinks bool `json:"disableServiceLinks,omitempty"`
	// EphemeralStorageLimit caps the app container's writable layer, logs
	// and emptyDirs, so one app can't fill the node's disk. Set on env CRs
	// created since it exists; resources.limits["ephemeral-storage"] wins.
	EphemeralStorageLimit string `json:"ephemeralStorageLimit,omitempty"`
	// WaitScript picks the wait-for-addons script. Set to
	// CurrentWaitScript on new envs and together with a new image, so no
	// pod restarts for it.
	WaitScript int `json:"waitScript,omitempty"`
	// BasicAuthSecret puts a Traefik basicAuth middleware (htpasswd
	// lines under key "users") in front of the env's ingress. Set on
	// previews from the project's previews.basicAuthSecret, and on other
	// envs to IngressAuthSecretName by SetEnvPassword.
	BasicAuthSecret string `json:"basicAuthSecret,omitempty"`
	// BasicAuthMarker is the random suffix of the header the middleware
	// sets on authenticated requests (IngressAuthHeader).
	BasicAuthMarker string `json:"basicAuthMarker,omitempty"`
	// IPAllowList limits the env's public hosts to these client addresses.
	// Per-env like Maintenance. BasicAuthMarker marks requests that passed.
	IPAllowList *KusoIPAllowList `json:"ipAllowList,omitempty"`
	// Maintenance is per-env: no service field mirrors it and nothing
	// propagates or clones it.
	Maintenance *KusoMaintenance `json:"maintenance,omitempty"`
	Branch      string           `json:"branch,omitempty"`
	PullRequest *KusoPullRequest `json:"pullRequest,omitempty"`
	TTL         *KusoTTL         `json:"ttl,omitempty"`
	Image       *KusoImage       `json:"image,omitempty"`
	// PendingImage holds a runtime=image target that is NOT YET LIVE
	// because the service has a release hook that must run first. The
	// imagerelease watcher runs the release Job against this image and,
	// on success, moves it to Image (promote) + clears PendingImage. The
	// chart renders no pod while Image is empty (0 replicas hold), so the
	// un-migrated image never serves. Nil for services with no release
	// hook (Image is set directly) and for built runtimes.
	PendingImage *KusoImage `json:"pendingImage,omitempty"`
	Port         int32      `json:"port,omitempty"`
	// Healthcheck: resolved HTTP health check propagated from the
	// service. When set, the chart renders HTTP readiness + liveness
	// probes instead of the default TCP readiness/startup probes.
	Healthcheck *KusoHealthcheck `json:"healthcheck,omitempty"`
	// StopGraceSeconds mirrors KusoServiceSpec.StopGraceSeconds.
	StopGraceSeconds int `json:"stopGraceSeconds,omitempty"`
	// TCPLiveness mirrors KusoServiceSpec.TCPLiveness.
	TCPLiveness bool `json:"tcpLiveness,omitempty"`
	// ReplicaCount: pointer so JSON marshal includes the field even at
	// zero (omitempty would drop replicaCount=0, causing the CRD's
	// `default: 1` to silently clobber scale-to-zero on env writes).
	// Use Spec.ReplicaCountValue() to read with the nil→1 fallback.
	ReplicaCount *int             `json:"replicaCount,omitempty"`
	Autoscaling  *KusoAutoscaling `json:"autoscaling,omitempty"`
	// RequestLimits is the resolved (service over project) ingress limit
	// block the chart renders; nil = chart defaults.
	RequestLimits *KusoRequestLimits `json:"requestLimits,omitempty"`
	// SpreadPolicy controls how multi-replica pods are placed across
	// nodes: "hard" → topologySpreadConstraints whenUnsatisfiable=
	// DoNotSchedule (replicas guaranteed on distinct nodes, so a node
	// reboot can't take all replicas down); "soft"/"" → ScheduleAnyway
	// (best-effort spread, needed on single-node clusters so the 2nd
	// replica still schedules). The chart renders neither below a floor of
	// two, so an autoscaled env with minReplicas 1 only prefers different
	// nodes (the scheduler's default). Server-managed: set from the live
	// schedulable-node count by resolveSpreadPolicy at env-write time.
	SpreadPolicy string        `json:"spreadPolicy,omitempty"`
	Sleep        *KusoEnvSleep `json:"sleep,omitempty"`
	// AutoSleep routes the env's Ingress through kuso-activator because
	// the non-production default-sleep policy applies to it. Written ONLY
	// by the scaledown watcher (never by service propagation, which owns
	// Sleep), so the two writers can't fight over one field.
	AutoSleep bool `json:"autoSleep,omitempty"`
	// ActivatorBypass routes an env that can sleep straight to its pods
	// while kuso-activator is down (scaledown.Failover, its only writer).
	ActivatorBypass bool   `json:"activatorBypass,omitempty"`
	Host            string `json:"host,omitempty"`
	// AdditionalHosts mirrors KusoService.spec.domains[].host onto the
	// env CR so the kusoenvironment chart's Ingress template can emit
	// one rule per host (the chart reads ONLY the env CR — there's no
	// merge step that pulls service-level domains in). Server-managed
	// via propagateDomainsToEnvs; user edits flow through PatchService.
	AdditionalHosts []string `json:"additionalHosts,omitempty"`
	// TLSHosts is the subset of {Host, AdditionalHosts...} that the
	// server has flagged as eligible for a Let's Encrypt cert (real
	// FQDN, not a reserved suffix, optionally DNS-resolves to the
	// cluster). The chart's Ingress template reads ONLY this — hosts
	// that aren't listed here get an HTTP-only rule. Empty = no tls
	// block at all.
	TLSHosts []string `json:"tlsHosts,omitempty"`
	// WildcardDomains are wildcard hosts ("*.example.com") served with
	// a pre-provisioned TLS secret each. Rendered as a SEPARATE Ingress
	// without the cert-manager annotation (see the kusoenvironment
	// chart) so ingress-shim never tries to issue for them. Never
	// included in TLSHosts. Managed via the domains API with tlsSecret.
	WildcardDomains []KusoWildcardDomain `json:"wildcardDomains,omitempty"`
	// DomainRoutes holds the routing rules of the hosts above that have
	// any. An entry for a host the env no longer serves is ignored.
	DomainRoutes []KusoDomainRoute `json:"domainRoutes,omitempty"`
	// Internal=true mirrors KusoService.spec.internal so the chart can
	// gate Ingress emission off the env CR alone (chart never reads
	// the service spec). Propagated via propagateInternalToEnvs.
	Internal bool `json:"internal,omitempty"`
	// PrivateEgress mirrors KusoService.spec.privateEgress so the
	// kusoenvironment chart (which reads only the env CR) can gate the
	// public-egress pod label. Server-managed: propagated from the
	// service spec by propagateChangedToEnvs.
	PrivateEgress bool `json:"privateEgress,omitempty"`
	// PlatformAPIEgress mirrors KusoService.spec.platformApiEgress so
	// the chart can stamp the platform-api egress pod label. Server-
	// managed: propagated from the service spec by propagateChangedToEnvs.
	PlatformAPIEgress bool `json:"platformApiEgress,omitempty"`
	// Stopped mirrors KusoService.spec.stopped. The kusoenvironment chart
	// pins replicas:0 when set, and the activator refuses to wake a stopped
	// env (serving a "service stopped" 503 instead). Server-managed:
	// propagated from the service spec by propagateChangedToEnvs.
	Stopped          bool         `json:"stopped,omitempty"`
	TLSEnabled       bool         `json:"tlsEnabled,omitempty"`
	ClusterIssuer    string       `json:"clusterIssuer,omitempty"`
	IngressClassName string       `json:"ingressClassName,omitempty"`
	EnvVars          []KusoEnvVar `json:"envVars,omitempty"`
	// EnvOverrides is the set of env-var NAMES the user deliberately
	// pinned to THIS env via the per-env scoped editor (SetEnvScopedVar).
	// It is the explicit marker that distinguishes a deliberate per-env
	// override from an inherited seed: propagation re-stamps every
	// service-owned var from the service spec EXCEPT the names listed
	// here, which keep their env-local value.
	//
	// Why a marker instead of value-comparison: AddService seeds the
	// production env's EnvVars with a full copy of the service's vars.
	// Once the service value later changes, the seeded copy "differs"
	// from the service — indistinguishable from a deliberate override by
	// value alone. The old value-diff heuristic therefore treated every
	// drifted seed as an override and permanently shadowed the service
	// (the issue-board "redirects to the wrong host" bug). The marker
	// removes the guessing: only names the user actually pinned survive.
	//
	// nil/empty = no deliberate overrides on this env (the common case
	// for auto-seeded production envs and every env created before this
	// field existed). omitempty is fine: nil and [] are semantically the
	// same here ("nothing pinned"), unlike SharedEnvKeys.
	EnvOverrides   []string `json:"envOverrides,omitempty"`
	EnvFromSecrets []string `json:"envFromSecrets,omitempty"`
	// PublicEnv names env vars baked as __KUSO_RUNTIME_<KEY>__ sentinels
	// at build; the env chart exposes them as KUSO_PUBLIC_ENV so the image's
	// entrypoint can substitute the real runtime values at pod start. Propagated from the
	// service's spec.publicEnv. nil/empty = no substitution step.
	PublicEnv []string `json:"publicEnv,omitempty"`
	// SharedEnvKeys mirrors KusoService.spec.sharedEnvKeys so the
	// kusoenvironment chart can render per-key env entries (one
	// secretKeyRef per subscribed key) instead of the legacy blanket
	// envFromSecrets mount of project/instance shared secrets.
	// nil = legacy (chart keeps blanket mount); non-nil = explicit
	// subscription.
	//
	// NO omitempty: an empty subscription must round-trip as []string{}
	// (subscribe-nothing), not collapse to nil (legacy mount-all). See
	// KusoServiceSpec.SharedEnvKeys.
	SharedEnvKeys []string `json:"sharedEnvKeys"`
	// SubscribedAddons mirrors KusoService.spec.subscribedAddons so
	// the kusoenvironment chart's envFromSecrets list contains only
	// the addon-conn secrets the service actually wants. nil = legacy
	// auto-mount-all; non-nil = explicit subscription.
	//
	// NO omitempty, same empty≠nil reason as above.
	SubscribedAddons []string `json:"subscribedAddons"`
	SecretsRev       string   `json:"secretsRev,omitempty"`
	// ServiceConfig is the ServiceConfigHash of the service config this env
	// was last written from.
	ServiceConfig   string               `json:"serviceConfig,omitempty"`
	Resources       map[string]any       `json:"resources,omitempty"`
	SecurityContext *KusoSecurityContext `json:"securityContext,omitempty"`
	// Placement is the resolved (effective) placement for this env,
	// computed as: env > service > project. The operator's helm chart
	// reads it directly to render nodeSelector/affinity/tolerations.
	Placement *KusoPlacement `json:"placement,omitempty"`
	// Files are the service's files resolved for this env (Client.EnvFiles).
	Files []KusoEnvFile `json:"files,omitempty"`
	// Volumes mirror KusoServiceSpec.Volumes. The server propagates
	// them onto every env owned by the service so the chart can
	// render PVCs without having to look up the parent service.
	Volumes []KusoVolume `json:"volumes,omitempty"`
	// Runtime is mirrored from KusoServiceSpec.Runtime so the env
	// helm chart can branch on it. "worker" skips Service+Ingress+
	// probes; everything else is web.
	Runtime string `json:"runtime,omitempty"`
	// Command is the argv override for worker runtimes. Ignored
	// when runtime != "worker".
	Command []string `json:"command,omitempty"`
	// Release mirrors KusoServiceSpec.Release so the build poller
	// can read the hook config off the env CR (which it already has
	// loaded for the image-patch step) without a second GET. Server-
	// managed: propagated from the service spec.
	Release *KusoReleaseSpec `json:"release,omitempty"`
	// SnapshotBeforeDeploy mirrors KusoServiceSpec.SnapshotBeforeDeploy so
	// the build poller can read it off the env CR. Server-managed.
	SnapshotBeforeDeploy bool `json:"snapshotBeforeDeploy,omitempty"`
	// MinReadySeconds and RevisionHistoryLimit are hand-set chart
	// overrides; nil leaves the chart defaults (10 and 3).
	MinReadySeconds      *int32 `json:"minReadySeconds,omitempty"`
	RevisionHistoryLimit *int32 `json:"revisionHistoryLimit,omitempty"`
	// Overrides are what this env keeps as its own instead of following
	// its service. Server-managed; the chart does not render it.
	Overrides *KusoEnvOverrides `json:"overrides,omitempty"`
	// WorkloadLabels pins the pod-template labels the chart derives from
	// Service and Kind. Set only by a migration that re-points them.
	WorkloadLabels *KusoWorkloadLabels `json:"workloadLabels,omitempty"`
}

// KusoEnvOverrides lists what an env does not inherit from its service.
type KusoEnvOverrides struct {
	// Fields are field groups (OverrideField*) propagation leaves alone.
	Fields []string `json:"fields,omitempty"`
	// VarsUnset are service variables this env does not get.
	VarsUnset []string `json:"varsUnset,omitempty"`
	// BuildArgs are merged over the service's build args for builds made
	// for this env.
	BuildArgs map[string]string `json:"buildArgs,omitempty"`
}

// HasField reports whether the field group f is overridden.
func (o *KusoEnvOverrides) HasField(f string) bool {
	return o != nil && slices.Contains(o.Fields, f)
}

// KusoWorkloadLabels pins the chart's service and env-kind pod labels.
type KusoWorkloadLabels struct {
	Service string `json:"service,omitempty"`
	Kind    string `json:"kind,omitempty"`
}

// KusoProjectEnvironment is one non-production environment of a project.
type KusoProjectEnvironment struct {
	Name            string                    `json:"name"`
	Kind            string                    `json:"kind,omitempty"`
	Branch          string                    `json:"branch,omitempty"`
	JoinNewServices bool                      `json:"joinNewServices,omitempty"`
	Isolation       *KusoEnvironmentIsolation `json:"isolation,omitempty"`
	SeedFrom        string                    `json:"seedFrom,omitempty"`
	TTL             *KusoEnvironmentTTL       `json:"ttl,omitempty"`
	CreatedAt       string                    `json:"createdAt,omitempty"`
	Layout          string                    `json:"layout,omitempty"`
	Migration       map[string]any            `json:"migration,omitempty"`
}

// KusoEnvironmentIsolation is what an environment shares with production.
type KusoEnvironmentIsolation struct {
	// Addons maps a short addon name to "own" or "shared".
	Addons map[string]string `json:"addons,omitempty"`
	// SharedKeys is "inherit" or "none".
	SharedKeys string `json:"sharedKeys,omitempty"`
	// ServiceSecrets is "inherit" or "copy".
	ServiceSecrets string `json:"serviceSecrets,omitempty"`
	S3ReadWrite    bool   `json:"s3ReadWrite,omitempty"`
}

// KusoEnvironmentTTL bounds how long an environment lives.
type KusoEnvironmentTTL struct {
	ExpiresAt string `json:"expiresAt,omitempty"`
	IdleAfter string `json:"idleAfter,omitempty"`
}

// ReplicaCountValue returns spec.ReplicaCount as an int, falling back
// to the CRD default of 1 when the pointer is nil.
func (s *KusoEnvironmentSpec) ReplicaCountValue() int {
	if s == nil || s.ReplicaCount == nil {
		return 1
	}
	return *s.ReplicaCount
}

// SetReplicaCount sets spec.ReplicaCount via the pointer.
func (s *KusoEnvironmentSpec) SetReplicaCount(v int) {
	s.ReplicaCount = &v
}

type KusoPullRequest struct {
	Number  int    `json:"number,omitempty"`
	HeadRef string `json:"headRef,omitempty"`
}

type KusoTTL struct {
	ExpiresAt string `json:"expiresAt,omitempty"`
}

type KusoImage struct {
	Repository string `json:"repository,omitempty"`
	Tag        string `json:"tag,omitempty"`
	PullPolicy string `json:"pullPolicy,omitempty"`
	// PullSecret names a kubernetes.io/dockerconfigjson Secret (a project
	// registry credential, see internal/registrycreds) in the project
	// namespace. The env/cron/run charts and the release Job render it
	// as imagePullSecrets. Rides along wherever KusoImage is copied
	// (service → env → cron/run). Empty = anonymous pull.
	PullSecret string `json:"pullSecret,omitempty"`
	// Digest pins the image to the manifest a build pushed, so a later
	// re-push of the tag can't swap what the env runs (BLOB-1). It only
	// applies while DigestRef still equals "<repository>:<tag>": writers
	// that merge-patch repository/tag (rollback, preview sync) leave a
	// stale digest behind, and the mismatch makes it inert. Set by build
	// promotion only; empty = run by tag.
	Digest    string `json:"digest,omitempty"`
	DigestRef string `json:"digestRef,omitempty"`
	// Archs are the CPU architectures the image was built for, in Go's
	// names (amd64, arm64). The charts require a node with one of them.
	// Like Digest, it applies only while ArchRef names the current
	// "<repository>:<tag>"; unknown = the pod may land anywhere.
	Archs   []string `json:"archs,omitempty"`
	ArchRef string   `json:"archRef,omitempty"`
}

// SetArchs records what the image's current repository:tag runs on.
func (i *KusoImage) SetArchs(archs []string) {
	i.Archs, i.ArchRef = archs, ""
	if len(archs) > 0 {
		i.ArchRef = i.TagRef()
	}
}

// RunsOn returns the architectures known for the current repository:tag,
// nil when unknown.
func (i *KusoImage) RunsOn() []string {
	if i == nil || i.ArchRef != i.TagRef() {
		return nil
	}
	return i.Archs
}

// TagRef is "<repository>:<tag>" with the chart's "latest" default.
func (i *KusoImage) TagRef() string {
	tag := i.Tag
	if tag == "" {
		tag = "latest"
	}
	return i.Repository + ":" + tag
}

// Ref is the image reference the kusoenvironment chart renders:
// TagRef, plus "@<digest>" when Digest is pinned to the current
// repository and tag. Keep in sync with templates/deployment.yaml.
func (i *KusoImage) Ref() string {
	ref := i.TagRef()
	if i.Digest != "" && i.DigestRef == ref {
		return ref + "@" + i.Digest
	}
	return ref
}

type KusoAutoscaling struct {
	Enabled                        bool `json:"enabled,omitempty"`
	MinReplicas                    int  `json:"minReplicas,omitempty"`
	MaxReplicas                    int  `json:"maxReplicas,omitempty"`
	TargetCPUUtilizationPercentage int  `json:"targetCPUUtilizationPercentage,omitempty"`
	// Copied from KusoScaleSpec; see there.
	ScaleUpStabilizationSeconds   *int `json:"scaleUpStabilizationSeconds,omitempty"`
	ScaleUpPods                   int  `json:"scaleUpPods,omitempty"`
	ScaleUpPercent                int  `json:"scaleUpPercent,omitempty"`
	ScaleDownStabilizationSeconds *int `json:"scaleDownStabilizationSeconds,omitempty"`
}

type KusoEnvSleep struct {
	Enabled    bool `json:"enabled,omitempty"`
	ServeStale bool `json:"serveStale,omitempty"`
}

// ---- KusoAddon -----------------------------------------------------------

// KusoAddon mirrors application.kuso.sislelabs.com_kusoaddons.yaml.
type KusoAddon struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KusoAddonSpec  `json:"spec,omitempty"`
	Status map[string]any `json:"status,omitempty"`
}

type KusoAddonSpec struct {
	Project string `json:"project"`
	Kind    string `json:"kind"`
	Version string `json:"version,omitempty"`
	Size    string `json:"size,omitempty"`
	HA      bool   `json:"ha,omitempty"`
	// SingleNode is only honoured when HA=true on a kind=postgres
	// addon. It relaxes the CNPG pod anti-affinity so the 3 replicas
	// may colocate on one kube node — accepts the SPOF in exchange
	// for HA-shaped replication on a single-node cluster (dev /
	// staging). Default false: replicas land on different nodes.
	SingleNode  bool           `json:"singleNode,omitempty"`
	StorageSize string         `json:"storageSize,omitempty"`
	Resources   map[string]any `json:"resources,omitempty"`
	// PasswordSecret is a SecretKeyRef escape hatch for bringing
	// your own password. The user creates a Secret in the addon's
	// namespace out-of-band; the helm chart looks it up at render
	// time and feeds the value through to the addon as its initial
	// password. When unset, the chart generates a random password
	// on first install and persists it as the conn-secret. The
	// legacy inline spec.password field was removed because it
	// persisted plaintext credentials in etcd.
	PasswordSecret *KusoSecretKeyRef `json:"passwordSecret,omitempty"`
	Database       string            `json:"database,omitempty"`
	Backup         *KusoBackup       `json:"backup,omitempty"`
	// Placement pins the addon's StatefulSet to a subset of nodes.
	// Same shape as KusoServiceSpec.Placement — empty = schedule
	// anywhere. The addon helm chart reads this to render nodeSelector
	// + required nodeAffinity; the kuso server validates that at
	// least one cluster node matches the labels at save time.
	Placement *KusoPlacement `json:"placement,omitempty"`
	// External connects-to-existing instead of provisioning. The
	// kuso server mirrors the user-provided Secret as the addon's
	// <name>-conn so services see DATABASE_URL/etc. the same way
	// they would with a native addon, but no StatefulSet/PVC is
	// created. Set External XOR set the native fields above.
	External *KusoAddonExternal `json:"external,omitempty"`
	// PodHardening drops the SA token from addon pods. Set at
	// create (kube.CreateKusoAddon, addons.createAddon): turning it on
	// for a live addon changes its pod template and restarts the DB.
	PodHardening bool `json:"podHardening,omitempty"`
	// EnvScope is the non-production env (staging, qa, preview-pr-N) an
	// env clone belongs to; empty for a project's own addon. Set only at
	// create (StampAddonEnvScope). The chart admits production pods to an
	// addon only when it is empty (ISO-4), so older clones keep their
	// reachability.
	EnvScope string `json:"envScope,omitempty"`
	// AppRole (native postgres/mysql) gives apps a non-superuser conn user
	// and keeps the superuser password in <name>-admin. It only takes effect
	// when the database initialises, so it is set only at create
	// (addons.Service.Add); the chart refuses it on an existing StatefulSet.
	AppRole bool `json:"appRole,omitempty"`
	// UseInstanceAddon points at an instance-shared database server
	// registered by an admin (Model 2). The kuso server creates an
	// isolated database on the shared server for this project and
	// writes the per-project DSN into <addon>-conn. No StatefulSet
	// is rendered.
	//
	// The admin registers a shared server by setting an instance
	// secret keyed INSTANCE_ADDON_<UPPER_NAME>_DSN_ADMIN whose
	// value is a superuser DSN that can CREATE DATABASE.
	UseInstanceAddon string `json:"useInstanceAddon,omitempty"`
	// Pooler enables an opt-in PgBouncer connection pooler in front
	// of a kind=postgres addon. Nil or {Enabled:false} = no pooler.
	// Single-node addons get a self-managed PgBouncer Deployment; HA
	// addons get a CNPG-native Pooler. Consumers reach it via the
	// additive POOLER_HOST/POOLER_PORT/POOLER_URL keys in <name>-conn;
	// DATABASE_URL stays direct. See operator/helm-charts/kusoaddon
	// templates postgres-pooler.yaml and postgres-ha.yaml.
	Pooler *KusoAddonPooler `json:"pooler,omitempty"`
	// PublicTCP enables an opt-in public TCP endpoint for the addon.
	// When enabled and the cluster has a Traefik TCP entrypoint pool,
	// kuso allocates one port from the pool and renders a Traefik
	// IngressRouteTCP that exposes the addon on the cluster's public
	// IP. Admin-only — a public database is a real attack surface.
	PublicTCP *KusoAddonPublicTCP `json:"publicTCP,omitempty"`
	// WebUI exposes the addon's built-in web console (mailpit's mail
	// viewer, NATS monitor, ...) through the kuso server as an
	// authenticated reverse proxy. No new ingress, no per-UI password
	// — access is gated by the caller's kuso session. Kinds without
	// a known UI port silently ignore the flag.
	WebUI *KusoAddonWebUI `json:"webUI,omitempty"`
	// TLS controls in-cluster wire TLS for a native kind=postgres
	// addon. "" / "disable" (default) = plaintext, conn advertises
	// sslmode=disable — works for every driver with zero config.
	// "require" = the StatefulSet serves TLS via a self-signed cert
	// and the conn advertises sslmode=require — for apps that mandate
	// encrypted DB connections in production (Go/pgx, Rails, strict
	// production-mode checks). Note: default node-postgres rejects a
	// self-signed cert under sslmode=require, so only opt into this
	// when your app's driver accepts an unverified chain or you pin
	// the CA. See operator/helm-charts/kusoaddon/templates/postgres.yaml.
	TLS string `json:"tls,omitempty"`
	// SyncReplication makes a commit on an HA postgres wait for a standby:
	// "off" (default), "preferred" (skipped while no standby is up) or
	// "required" (writes wait until one is).
	SyncReplication string `json:"syncReplication,omitempty"`
	// ImagePin pins the main container to a digest of the tag the chart
	// renders. The chart applies it only while Image still equals that
	// tag, so a version change drops a stale pin by itself. Stamped by
	// the addon image updater (vulnscan.AddonUpdater).
	ImagePin *KusoAddonImagePin `json:"imagePin,omitempty"`
	// Variant picks a single-node postgres image with an extension
	// preinstalled: "pgvector" or "postgis". Create-time only.
	Variant string `json:"variant,omitempty"`
	// Stopped scales the addon's workloads to zero and suspends its
	// backups, keeping its data and conn Secret. Set while the addon is in
	// the recycle bin (internal/trash).
	Stopped bool `json:"stopped,omitempty"`
	// ProjectNetworkPolicy mirrors the project's networkPolicy.enabled.
	// Only an explicit false skips the addon NetworkPolicies; the
	// envisolation syncer keeps it in step.
	ProjectNetworkPolicy *bool `json:"projectNetworkPolicy,omitempty"`
	// RestoreFrom marks an addon created by a point-in-time restore. Such an
	// addon is never auto-mounted: it publishes the same keys as its source.
	RestoreFrom *KusoAddonRestoreFrom `json:"restoreFrom,omitempty"`
}

// KusoAddonImagePin is spec.imagePin: Image is the tag reference the
// chart renders ("postgres:16"), Digest the index digest to run.
type KusoAddonImagePin struct {
	Image  string `json:"image"`
	Digest string `json:"digest"`
}

// KusoAddonPooler is the opt-in connection-pooler block on
// KusoAddonSpec. Only meaningful for kind=postgres.
type KusoAddonPooler struct {
	Enabled bool `json:"enabled,omitempty"`
	// AuthMode selects how PgBouncer authenticates clients. "" / "userlist"
	// (default) renders a static userlist from the addon's single conn-secret
	// role — the dedicated single-addon pooler. "query" uses auth_query
	// against the backend's pg_shadow via a privileged auth user — required
	// for the shared cluster-DB pooler, which fronts many per-project roles
	// that are created/rotated dynamically (no pooler restart on opt-in).
	AuthMode string `json:"authMode,omitempty"`
	// InstancePooler marks this as the shared pooler for the cluster
	// (instance) Postgres. The cluster PG addon CR doesn't set
	// useInstanceAddon (it IS the server, not a consumer), so this flag lets
	// the chart render the pooler for it without tripping the
	// useInstanceAddon bypass that dedicated consumers rely on.
	InstancePooler bool `json:"instancePooler,omitempty"`
	// ExternalBackend pools an external managed database (spec.external)
	// rather than an in-cluster addon pod. Opt-in: a pooler restart drops
	// connections to a backend kuso doesn't operate. Its point is providers
	// with a low connection cap, where multiplexing is the only way to run
	// more than a couple of app pods.
	ExternalBackend bool `json:"externalBackend,omitempty"`
	// Host/Port are the external provider's endpoint. Required when
	// ExternalBackend is set — the chart can't read them out of the user's
	// Secret at render time. Ignored for in-cluster backends, which always
	// target the addon's own Service.
	Host string `json:"host,omitempty"`
	Port int32  `json:"port,omitempty"`
	// PoolSize is PgBouncer's default_pool_size — backend connections per
	// user/db. 0 = chart default (25, sized for the in-cluster chart). Set it
	// below an external provider's usable cap, or the pooler itself exhausts
	// the backend under load.
	PoolSize int32 `json:"poolSize,omitempty"`
	// MaxUserConnections / MaxDbConnections are PgBouncer's global backend
	// caps per user / per database across all pools. 0 = no cap. Changing
	// either restarts the pooler.
	MaxUserConnections int32  `json:"maxUserConnections,omitempty"`
	MaxDbConnections   int32  `json:"maxDbConnections,omitempty"`
	ServerTLSSslmode   string `json:"serverTLSSslmode,omitempty"`
	// Direct publishes the database's own address under the POOLER_* keys and
	// runs no PgBouncer. Set on a single-node copy of an HA tls=require addon:
	// the single-node pooler has no TLS, and an empty POOLER_URL breaks the app.
	Direct bool `json:"direct,omitempty"`
}

// KusoAddonPublicTCP is the opt-in public-TCP block on KusoAddonSpec.
// Enabled, SourceRanges and MaxConnections are user-settable; Port is
// stamped by the kuso server's port allocator.
type KusoAddonPublicTCP struct {
	Enabled bool `json:"enabled,omitempty"`
	// Port, when stamped by the allocator, is the public TCP port the
	// addon is reachable on. The helm chart reads this to render the
	// matching Traefik entrypoint binding. Zero = unallocated.
	Port int32 `json:"port,omitempty"`
	// SourceRanges limits the route to these client CIDRs via a Traefik
	// MiddlewareTCP ipAllowList. Empty = reachable from anywhere.
	SourceRanges []string `json:"sourceRanges,omitempty"`
	// MaxConnections caps concurrent connections per client IP via a
	// MiddlewareTCP inFlightConn. Zero = no cap.
	MaxConnections int32 `json:"maxConnections,omitempty"`
}

// KusoAddonWebUI is the opt-in web-console block on KusoAddonSpec.
// When Enabled the kuso server reverse-proxies the addon's built-in
// HTTP UI (kind-specific: mailpit → :8025, nats → :8222) at
// /api/projects/<p>/addons/<a>/webui/. No new ingress, no separate
// password — the existing session auth gates access. Kinds without
// a known UI port silently no-op.
type KusoAddonWebUI struct {
	Enabled bool `json:"enabled,omitempty"`
}

// KusoAddonExternal points at an existing Secret in the project
// namespace. SecretKeys is an optional allowlist; empty = mirror
// every key.
type KusoAddonExternal struct {
	SecretName string   `json:"secretName,omitempty"`
	SecretKeys []string `json:"secretKeys,omitempty"`
}

// KusoSecretKeyRef is the same shape as kube's SecretKeySelector but
// scoped to the local namespace. Used by KusoAddonSpec.PasswordSecret
// and any future BYO-credential paths.
type KusoSecretKeyRef struct {
	Name string `json:"name,omitempty"`
	Key  string `json:"key,omitempty"`
}

type KusoBackup struct {
	Schedule string `json:"schedule,omitempty"`
	// RetentionDays is serialized even when 0: 0 means "keep forever", and
	// omitempty used to drop it so the CRD default (14) silently applied.
	// Absent (nil Backup, or a CR written before this) still defaults to 14.
	RetentionDays int `json:"retentionDays"`
	// Bucket overrides the instance-wide backup bucket for this addon.
	// Empty means "use the bucket from the kuso-backup-s3 Secret". The
	// endpoint/region/credentials always come from that Secret — only
	// the bucket name is per-addon, so the override needs no extra
	// credential plumbing and the same IAM principal must be able to
	// write both. Every read path (list/download/restore/snapshot)
	// resolves through BackupBucket() so a dump written here is never
	// listed or restored from the instance bucket.
	Bucket string `json:"bucket,omitempty"`
	// Image and ScratchSizeLimit are hand-set overrides the chart reads;
	// declared so a server read-modify-write keeps them.
	Image            string `json:"image,omitempty"`
	ScratchSizeLimit string `json:"scratchSizeLimit,omitempty"`
	// PITR is continuous WAL archiving (single-node postgres). Never carried
	// into a clone, an export or a restored copy: two databases archiving
	// under one addon's settings would be two histories.
	PITR *KusoBackupPITR `json:"pitr,omitempty"`
	// Exempt says the addon's data needs no backup (scratch, a test
	// database, rebuildable analytics): backup health stops listing it as
	// a coverage gap. It does not stop a schedule that is set.
	Exempt bool `json:"exempt,omitempty"`
}

type KusoBackupPITR struct {
	Enabled bool `json:"enabled"`
}

// AnnotationStandby marks an addon no service gets unless it asks: the copy
// an upgrade is being made into, and after the switch the old one.
const AnnotationStandby = "kuso.sislelabs.com/standby"

// AnnotationMountOnRequest, on an addon no service gets unless it subscribes,
// says what already provides the variables it would have brought.
const AnnotationMountOnRequest = "kuso.sislelabs.com/mount-on-request"

// AnnotationFrozenFor, on a Postgres addon, names the addon its database is
// read-only for while services move there (internal/pgupgrade).
const AnnotationFrozenFor = "kuso.sislelabs.com/pg-upgrade-frozen-for"

// AnnotationPGUpgrade, on the addon an upgrade copies into, holds the
// upgrade's state (internal/pgupgrade).
const AnnotationPGUpgrade = "kuso.sislelabs.com/pg-upgrade"

// AutoMounts reports whether a service without a subscription list mounts
// the addon. A copy of another addon publishes the same keys as its source,
// so mounting it unasked would repoint running services at other data.
func (a *KusoAddon) AutoMounts() bool {
	return a.Spec.RestoreFrom == nil && a.Annotations[AnnotationStandby] == "" && a.Annotations[AnnotationMountOnRequest] == ""
}

// PITREnabled reports whether continuous WAL archiving is on.
func (a *KusoAddon) PITREnabled() bool {
	return a != nil && a.Spec.Backup != nil && a.Spec.Backup.PITR != nil && a.Spec.Backup.PITR.Enabled
}

// KusoAddonRestoreFrom is the one-shot point-in-time restore an addon was
// created with. Everything the pod template needs is stamped here so later
// releases or settings changes never edit a restored database's template.
type KusoAddonRestoreFrom struct {
	ID          string `json:"id"`
	SourceAddon string `json:"sourceAddon"`
	Prefix      string `json:"prefix"`
	Generation  string `json:"generation"`
	Base        string `json:"base"`
	TargetTime  string `json:"targetTime"`
	Bucket      string `json:"bucket,omitempty"`
	Image       string `json:"image"`
	KeySecret   string `json:"keySecret"`
	S3Secret    string `json:"s3Secret"`
	// Finished is set once the restore is done. The one spec change a
	// restored database ever sees: it restarts without internet egress.
	Finished bool `json:"finished,omitempty"`
}

// BackupBucket returns the effective bucket for an addon: its own
// override when set, otherwise the instance-wide fallback. Centralised
// so list, download, restore, snapshot and the CronJob can never
// disagree about where an artifact lives.
func (a *KusoAddon) BackupBucket(instanceBucket string) string {
	if a != nil && a.Spec.Backup != nil && a.Spec.Backup.Bucket != "" {
		return a.Spec.Backup.Bucket
	}
	return instanceBucket
}

// ---- KusoBuild -----------------------------------------------------------

// KusoBuild mirrors application.kuso.sislelabs.com_kusobuilds.yaml.
type KusoBuild struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KusoBuildSpec  `json:"spec,omitempty"`
	Status map[string]any `json:"status,omitempty"`
}

type KusoBuildSpec struct {
	Project              string       `json:"project"`
	Service              string       `json:"service"`
	Repo                 *KusoRepoRef `json:"repo,omitempty"`
	Ref                  string       `json:"ref"`
	Branch               string       `json:"branch,omitempty"`
	GithubInstallationID int64        `json:"githubInstallationId,omitempty"`
	Strategy             string       `json:"strategy,omitempty"`
	// Dockerfile overrides the Dockerfile filename (relative to repo.path)
	// for strategy=dockerfile builds. Empty = "Dockerfile". Mirrored from
	// KusoServiceSpec.Dockerfile by builds.Create.
	Dockerfile string `json:"dockerfile,omitempty"`
	// BuildEnv carries the service's env vars for build time. Literal values
	// pass through verbatim (apps that read env during `npm run build` —
	// Prisma, Next.js NEXT_PUBLIC_* — need this). secretKeyRef-sourced vars
	// are stamped as kuso-secret-ref://<secret>/<key> references, never
	// plaintext: the CR must not persist secrets, and dockerfile builds get
	// them only via buildkit secret mounts (RUN --mount=type=secret) so they
	// never land in image layers. See builds.BuildEnvSecretRef.
	BuildEnv map[string]string `json:"buildEnv,omitempty"`
	// BuildArgs is the supported NON-SECRET build-time value channel,
	// mirrored verbatim from the service's BuildArgs by builds.Create. The
	// buildcontroller renders each entry as a KUSO_BA_<KEY> container env var
	// plus a KUSO_BUILDARG_KEYS list; the buildkit script forwards them as
	// `--opt build-arg:KEY=VAL` (dockerfile) and the nixpacks-plan script
	// bakes them as `ENV KEY VALUE` (nixpacks). Unlike secret-sourced BuildEnv
	// (kuso-secret-ref://, forwarded only as non-persisting buildkit secret
	// mounts), BuildArgs values ARE meant to persist in the image — they are
	// non-secret build-time constants by construction (a secretKeyRef can't be
	// expressed in this plain string map). A secret-ref-shaped value is
	// defensively dropped at render (see buildArgsContainerVars).
	BuildArgs map[string]string `json:"buildArgs,omitempty"`
	// PublicEnv names vars baked as __KUSO_RUNTIME_<KEY>__ sentinels at
	// build and substituted at pod start. Mirrored from the service.
	PublicEnv  []string            `json:"publicEnv,omitempty"`
	Image      *KusoImage          `json:"image,omitempty"`
	Static     *KusoStaticSpec     `json:"static,omitempty"`
	Buildpacks *KusoBuildpacksSpec `json:"buildpacks,omitempty"`
	Cache      *KusoBuildCache     `json:"cache,omitempty"`
	Resources  *KusoBuildResources `json:"resources,omitempty"`
	Auth       *KusoBuildAuth      `json:"auth,omitempty"`
	Registry   *KusoBuildRegistry  `json:"registry,omitempty"`
	// Done is the chart's no-op gate. When true, the kusobuild chart
	// renders zero objects — even if helm-operator's initial cache
	// sync (which ignores the build-state=done watch selector) tries
	// to reinstall the release. Server stamps it true on every
	// terminal transition (succeeded / failed / cancelled). Required
	// after the operator was observed resurrecting cancelled builds
	// post-restart and OOMKilling the host with two parallel nixpacks
	// rebuilds.
	Done bool `json:"done,omitempty"`
	// DryRun runs the build pipeline through compile + image-layer
	// assembly but skips the registry push AND the env promotion.
	// Use for "does this PR even build" feedback without burning
	// registry storage or rolling production. The poller treats a
	// DryRun build's success as terminal — no Deployment patch, no
	// image tag stamp on the env CR. Failed dry-runs surface the
	// failure reason the same as a regular failed build.
	DryRun bool `json:"dryRun,omitempty"`
	// StrictBuildSecrets mirrors KusoServiceSpec.StrictBuildSecrets.
	StrictBuildSecrets bool `json:"strictBuildSecrets,omitempty"`
}

// KusoBuildAuth points the build pod at registry credentials. The
// referenced Secret must contain:
//   - `.dockerconfigjson` (kaniko mounts it at /kaniko/.docker/)
//   - `cnb_registry_auth` (CNB lifecycle reads it as the
//     CNB_REGISTRY_AUTH env JSON).
//
// When SecretName is empty, the build pushes anonymously — the only
// supported case is the in-cluster kuso-registry which doesn't require
// auth. External registries (GHCR, Docker Hub) MUST set SecretName.
type KusoBuildAuth struct {
	SecretName string `json:"secretName,omitempty"`
	Registry   string `json:"registry,omitempty"`
}

// KusoBuildRegistry tunes the registry transport. AllowInsecure=true
// lets kaniko push over plain HTTP (the in-cluster registry default);
// MUST be false for external registries. CacheRepo overrides the
// default `<repository>/.cache` cache target — useful when the
// registry doesn't allow nested paths.
type KusoBuildRegistry struct {
	AllowInsecure bool   `json:"allowInsecure,omitempty"`
	CacheRepo     string `json:"cacheRepo,omitempty"`
}

// KusoBuildResources mirrors the Kubernetes ResourceRequirements
// shape so the kusobuild chart can read .Values.resources from the
// build CR. Server-go fills these from the live admin Settings on
// CR create, falling back to the chart's default values.yaml when
// unset. The fields are quantity strings (e.g. "1500m", "2Gi") so
// the chart can splat them into the Job pod spec without further
// validation.
type KusoBuildResources struct {
	Requests *KusoResourceQty `json:"requests,omitempty"`
	Limits   *KusoResourceQty `json:"limits,omitempty"`
}

// KusoResourceQty is the cpu+memory pair for a request or limit
// stanza on a build pod.
type KusoResourceQty struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// KusoBuildCache toggles the persistent build cache on a per-build
// basis. When PVCName is non-empty, the kusobuild chart mounts that
// PVC into the build pod at /cache and the nixpacks-plan / kaniko
// containers consume:
//   - /cache/nix       → /nix          (persistent nix store)
//   - /cache/deps/npm  → ~/.npm
//   - /cache/deps/go   → ~/go/pkg/mod
//   - /cache/deps/pip  → ~/.cache/pip
//   - /cache/deps/cargo → ~/.cargo/registry
//
// First build of a service: cold cache, normal speed. Subsequent
// builds: 2-10× faster because nix derivations + lang deps aren't
// recomputed. The PVC is owned by the parent KusoService so it
// cascade-deletes with the service.
type KusoBuildCache struct {
	PVCName string `json:"pvcName,omitempty"`
}

// KusoStaticSpec configures the static-strategy build. All fields are
// optional; the chart applies defaults when empty.
type KusoStaticSpec struct {
	BuilderImage string `json:"builderImage,omitempty"`
	RuntimeImage string `json:"runtimeImage,omitempty"`
	BuildCmd     string `json:"buildCmd,omitempty"`
	OutputDir    string `json:"outputDir,omitempty"`
}

// KusoBuildpacksSpec configures the buildpacks-strategy build. All
// fields are optional; the chart applies defaults when empty.
type KusoBuildpacksSpec struct {
	BuilderImage   string `json:"builderImage,omitempty"`
	LifecycleImage string `json:"lifecycleImage,omitempty"`
}

// ---- KusoCron ------------------------------------------------------------

// KusoCron schedules a recurring job that runs the parent service's
// image with a custom command. Helm chart renders to a kube CronJob
// reusing the service's envFromSecrets so the job runs in the same
// world as the service pod (same DATABASE_URL, same REDIS_URL, etc.).
type KusoCron struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KusoCronSpec   `json:"spec,omitempty"`
	Status map[string]any `json:"status,omitempty"`
}

type KusoCronSpec struct {
	Project string `json:"project"`
	// Kind disambiguates the three flavours a KusoCron can take:
	//   "service"  — runs the parent Service's image with a custom
	//                command (legacy default; Service must be set).
	//   "http"     — curl a URL on schedule, fail on non-2xx. No
	//                Service or image required; URL field is used.
	//   "command"  — run a user-supplied image with a user-supplied
	//                argv. Image must be set; Service is unused.
	// Empty defaults to "service" for back-compat with crons created
	// before v0.8 (they all had Service set).
	Kind string `json:"kind,omitempty"`
	// Service is the parent service for kind=service crons. Empty for
	// kind=http and kind=command — those run as project-scoped jobs
	// independent of any service.
	Service string `json:"service,omitempty"`
	// URL is the HTTP target for kind=http crons. The runtime image
	// (kuso-backup, which has curl) hits this URL and exits non-zero
	// on a non-2xx response. Ignored for other kinds.
	URL      string `json:"url,omitempty"`
	Schedule string `json:"schedule"`
	// Command's interpretation depends on Kind:
	//   service / command → argv for the container.
	//   http              → unused; the chart synthesises curl args.
	Command                    []string `json:"command,omitempty"`
	Suspend                    bool     `json:"suspend,omitempty"`
	ConcurrencyPolicy          string   `json:"concurrencyPolicy,omitempty"`
	SuccessfulJobsHistoryLimit int      `json:"successfulJobsHistoryLimit,omitempty"`
	FailedJobsHistoryLimit     int      `json:"failedJobsHistoryLimit,omitempty"`
	ActiveDeadlineSeconds      int      `json:"activeDeadlineSeconds,omitempty"`
	// StartingDeadlineSeconds bounds the missed-schedule lookback so a
	// CronJob that falls >100 schedules behind self-heals rather than
	// wedging forever. 0 = unset (kube default: unbounded).
	StartingDeadlineSeconds int            `json:"startingDeadlineSeconds,omitempty"`
	Resources               map[string]any `json:"resources,omitempty"`
	// Image + envFromSecrets:
	//   kind=service → server populates from the parent service's
	//                  production env at create time / sync.
	//   kind=command → user supplies the image; envFromSecrets is
	//                  optional (project-shared secrets always
	//                  attach via the chart anyway).
	//   kind=http    → server uses the kuso-backup image (it has
	//                  curl pre-installed).
	// PinImage freezes spec.image against build promotion. Default
	// false = the cron FOLLOWS its parent service and every successful
	// build repoints it (builds.promoteToCrons). Set true when a job
	// must run a known-good image rather than whatever shipped that day
	// — but note a pinned tag is only safe because registry GC treats
	// cron-referenced images as in-use; without that a pin rots into
	// ImagePullBackOff once GC reaps the tag.
	PinImage       bool           `json:"pinImage,omitempty"`
	Image          *KusoImage     `json:"image,omitempty"`
	EnvFromSecrets []string       `json:"envFromSecrets,omitempty"`
	Placement      *KusoPlacement `json:"placement,omitempty"`
	// Env is the owning env's resolved envVars (plain values and ${{ }}
	// aliases as secretKeyRef/configMapKeyRef), same shape as
	// KusoRunSpec.Env. kind=service only.
	Env []KusoRunEnv `json:"env,omitempty"`
	// EnvScope is the env label of the env the cron runs as (its owning
	// env's spec.envScope). The chart stamps it plus addon-subscriber
	// labels on the pod for env isolation (ISO-3). Empty = legacy.
	EnvScope string `json:"envScope,omitempty"`
	// DisplayName lets the canvas show a friendly label. Optional;
	// UI falls back to the cron's short name when empty.
	DisplayName string `json:"displayName,omitempty"`
	// OnFailure configures an HTTPS webhook that fires when a
	// scheduled Job exits non-zero. The cronwatch.Watcher polls
	// Jobs labeled kuso.sislelabs.com/cron, detects new failures,
	// and POSTs a signed payload to WebhookURL.
	OnFailure *KusoCronOnFailure `json:"onFailure,omitempty"`
	// PrivateEgress / PlatformAPIEgress mirror the owning service's spec
	// so the kusocron chart can stamp the same NetworkPolicy egress pod
	// labels the service's pods get. Project-scoped crons (no service)
	// leave both false: public egress, no platform API.
	PrivateEgress     bool `json:"privateEgress,omitempty"`
	PlatformAPIEgress bool `json:"platformApiEgress,omitempty"`
	// SecurityContext is the owning env's opt-in relaxation, so a cron of
	// a setpriv/gosu image runs the way its pods do. kind=service only.
	SecurityContext *KusoSecurityContext `json:"securityContext,omitempty"`
}

// InheritsService reports whether the cron runs its parent service's image
// with the service's env and secrets. Only admins pick such a cron's
// command. An http or command cron belongs to editors, who pick its image
// and command, so it must hold no secrets (S-1).
func (s *KusoCronSpec) InheritsService() bool {
	return s.Kind == "" || s.Kind == "service"
}

// DropInheritedEnv clears everything only a service cron may carry and
// reports whether there was any. Every cron write passes through it.
func (s *KusoCronSpec) DropInheritedEnv() bool {
	if s.InheritsService() {
		return false
	}
	had := len(s.EnvFromSecrets) > 0 || len(s.Env) > 0 || s.SecurityContext != nil || s.PlatformAPIEgress
	s.EnvFromSecrets, s.Env, s.SecurityContext, s.PlatformAPIEgress = nil, nil, nil, false
	return had
}

// KusoCronOnFailure is the wire shape for the cron failure webhook.
// SecretRef is optional — when set the body is HMAC-SHA256 signed
// with the resolved secret value under X-Kuso-Signature: sha256=<hex>.
type KusoCronOnFailure struct {
	WebhookURL string            `json:"webhookURL,omitempty"`
	SecretRef  *KusoSecretKeyRef `json:"secretRef,omitempty"`
}

// ---- KusoRun -------------------------------------------------------------

// KusoRun is a one-shot task pod bound to a service's most-recent
// built image + env. Closes the "kuso doesn't have a kubectl exec
// for migrations" gap: `python manage.py migrate`, `rake db:seed`,
// `bundle exec rails console`, etc.
//
// Lifetime: terminal by design. Once the Job exits the CR stays for
// audit trail (phase=succeeded/failed/cancelled) but spawns no
// further pods. Re-running = create a new KusoRun. The helm chart
// renders to a single kube Job with the service's image +
// envFromSecrets; the run-phase annotation is the source of truth
// for status (same convention KusoBuild uses).
type KusoRun struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KusoRunSpec    `json:"spec,omitempty"`
	Status map[string]any `json:"status,omitempty"`
}

type KusoRunSpec struct {
	Project string `json:"project"`
	// Service whose latest succeeded build image + resolved env
	// this run inherits. CR-name shape: <project>-<service>.
	Service string `json:"service"`
	// Command is the container argv. Same shape as a Pod
	// container's command field — argv as a list, no shell.
	// Use ["sh","-c","my command"] when you need shell expansion.
	Command []string `json:"command"`
	// Env overlays on top of the service's resolved env so an
	// operator can flip a one-off MIGRATE=true without forking the
	// service spec.
	Env []KusoRunEnv `json:"env,omitempty"`
	// WaitScript is KusoEnvironmentSpec.WaitScript for a run.
	WaitScript int `json:"waitScript,omitempty"`
	// Image is the parent service's most-recent succeeded build
	// image, snapshotted at create time. Doing this at create
	// time (not reconcile time) means a build that lands while
	// the run is in-flight doesn't switch the run to a new image
	// mid-migration.
	Image *KusoImage `json:"image,omitempty"`
	// EnvFromSecrets is the parent service's resolved
	// envFromSecrets list so the run inherits DATABASE_URL,
	// REDIS_URL, etc. without re-specifying them.
	EnvFromSecrets []string `json:"envFromSecrets,omitempty"`
	// Placement inherits from the parent service so a run lands
	// on the same node pool.
	Placement *KusoPlacement `json:"placement,omitempty"`
	// PrivateEgress / PlatformAPIEgress are snapshotted from the parent
	// service so the run pod gets the same NetworkPolicy egress labels.
	PrivateEgress     bool `json:"privateEgress,omitempty"`
	PlatformAPIEgress bool `json:"platformApiEgress,omitempty"`
	// SecurityContext: see KusoCronSpec.SecurityContext.
	SecurityContext *KusoSecurityContext `json:"securityContext,omitempty"`
	// EnvScope: see KusoCronSpec.EnvScope.
	EnvScope string `json:"envScope,omitempty"`
	// Resources overrides the run container's requests/limits
	// (ResourceRequirements shape). nil = chart default.
	Resources map[string]any `json:"resources,omitempty"`
	// TimeoutSeconds bounds the Pod via the Job's
	// activeDeadlineSeconds. Past it the Pod is killed and the
	// run goes phase=failed reason=DeadlineExceeded.
	// Default 1800 (30 min) at create time; the chart's default
	// matches.
	TimeoutSeconds int `json:"timeoutSeconds,omitempty"`
	// TriggeredBy + TriggeredByUser are stamped from request
	// context for the audit trail. Treated as immutable post-create.
	TriggeredBy     string `json:"triggeredBy,omitempty"`
	TriggeredByUser string `json:"triggeredByUser,omitempty"`
	// Done is the chart's no-op gate — same shape as
	// KusoBuild.spec.done. Set to true on terminal transition so
	// an operator restart's initial cache sync can't resurrect a
	// finished Job.
	Done bool `json:"done,omitempty"`
	// Mode "sandbox" keeps the pod alive (Command is a sleep) for
	// exec until it expires; empty is a one-shot run.
	Mode    string          `json:"mode,omitempty"`
	Sandbox *KusoRunSandbox `json:"sandbox,omitempty"`
}

// RunModeSandbox is KusoRunSpec.Mode of a disposable sandbox.
const RunModeSandbox = "sandbox"

// IsSandbox reports whether r is a sandbox rather than a one-shot run.
func (r *KusoRun) IsSandbox() bool { return r != nil && r.Spec.Mode == RunModeSandbox }

// KusoRunSandbox is what a sandbox has beyond a run.
type KusoRunSandbox struct {
	// Storage caps the /workspace emptyDir and the container's
	// ephemeral storage.
	Storage string `json:"storage,omitempty"`
	// Size is the pod-size preset its resources came from.
	Size string `json:"size,omitempty"`
	// ProductionData: a project admin asked for production's secrets
	// and addons, which are otherwise withheld.
	ProductionData bool `json:"productionData,omitempty"`
	// Withheld names the secrets and variables of the environment that
	// were left out.
	Withheld []string `json:"withheld,omitempty"`
	// Repo is checked out into /workspace/src before the pod starts.
	Repo *KusoRunSandboxRepo `json:"repo,omitempty"`
}

// KusoRunSandboxRepo is the checkout of a sandbox. A private repository is
// cloned with the token in the <run>-git-token Secret.
type KusoRunSandboxRepo struct {
	URL     string `json:"url"`
	Ref     string `json:"ref"`
	Private bool   `json:"private,omitempty"`
	// User is the HTTP user name the token goes with: x-access-token
	// (GitHub) or oauth2 (GitLab).
	User string `json:"user,omitempty"`
}

// KusoRunEnv is a single env var for the run. Usually a plain key/value
// overlay, but it also carries ValueFrom so a service's ${{ }} aliases
// (secretKeyRef/configMapKeyRef — e.g. DATABASE_URI: ${{ db.DATABASE_URL }})
// reach the run pod. Those refs resolve against the same Secrets the run
// mounts via EnvFromSecrets, so a run sees the SAME resolved env the real
// pods do. Value and ValueFrom are mutually exclusive per var (kube rule).
type KusoRunEnv struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
	// ValueFrom mirrors KusoEnvVar.ValueFrom — a free-form map so
	// secretKeyRef/configMapKeyRef survive the CR round-trip into the
	// job helm chart, which renders it verbatim.
	ValueFrom map[string]any `json:"valueFrom,omitempty"`
}

// ---- Kuso (config CRD) ---------------------------------------------------

// Kuso mirrors application.kuso.sislelabs.com_kusoes.yaml. The spec is
// preserve-unknown-fields, so we keep it as a free-form map and let the
// config package extract typed fields as needed.
type Kuso struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   map[string]any `json:"spec,omitempty"`
	Status map[string]any `json:"status,omitempty"`
}
