package handlers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
	"gopkg.in/yaml.v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/config"
	"kuso/server/internal/db"
	"kuso/server/internal/imagecheck"
	"kuso/server/internal/kube"
	"kuso/server/internal/podusage"
	"kuso/server/internal/projects"
	"kuso/server/internal/redact"
	"kuso/server/internal/snapshot"
	"kuso/server/internal/spec"
	"kuso/server/internal/trash"
	"kuso/server/internal/updater"
)

// apiv1CreateToDomain narrows the shared wire DTO down to the
// internal projects.CreateProjectRequest shape. Keeping the wire
// type in apiv1 lets the CLI + future clients share JSON tags
// (the source of truth for the API contract) without forcing every
// internal service to import the apiv1 module.
//
// When a field exists on both sides we copy it. When only one side
// has it (today: nothing — they're in sync), this function is where
// the divergence gets reconciled. If apiv1 ever adds a field the
// domain doesn't carry, this is the discard point.
func apiv1CreateToDomain(in apiv1.CreateProjectRequest) projects.CreateProjectRequest {
	out := projects.CreateProjectRequest{
		Name:        in.Name,
		Description: in.Description,
		BaseDomain:  in.BaseDomain,
		Namespace:   in.Namespace,
	}
	if in.DefaultRepo != nil {
		out.DefaultRepo = &projects.CreateProjectRepoSpec{
			URL:           in.DefaultRepo.URL,
			DefaultBranch: in.DefaultRepo.DefaultBranch,
			Path:          in.DefaultRepo.Path,
		}
	}
	if in.GitHub != nil {
		out.GitHub = &projects.CreateProjectGithubSpec{InstallationID: in.GitHub.InstallationID}
	}
	if in.Previews != nil {
		out.Previews = &projects.CreateProjectPreviewsSpec{
			Enabled:          in.Previews.Enabled,
			TTLDays:          in.Previews.TTLDays,
			BaseDomain:       in.Previews.BaseDomain,
			BranchEnvs:       apiv1BranchEnvs(in.Previews.BranchEnvs),
			ReclaimAfterDays: in.Previews.ReclaimAfterDays,
		}
	}
	return out
}

func apiv1BranchEnvs(in *apiv1.BranchEnvsSettings) *projects.BranchEnvsRequest {
	if in == nil {
		return nil
	}
	return &projects.BranchEnvsRequest{Pattern: in.Pattern, TTL: in.TTL, Max: in.Max}
}

// apiv1CreateServiceToDomain converts the wire shape for POST
// /api/projects/{p}/services to the internal request. apiv1 owns
// the JSON contract; the domain struct is purely internal now.
func apiv1CreateServiceToDomain(in apiv1.CreateServiceRequest) projects.CreateServiceRequest {
	out := projects.CreateServiceRequest{
		Name:        in.Name,
		DisplayName: in.DisplayName,
		Runtime:     in.Runtime,
		Dockerfile:  in.Dockerfile,
		Command:     in.Command,
		Port:        in.Port,
		// FromService is required for runtime=worker (sibling service
		// whose image the worker reuses). Pre-fix this field was
		// silently dropped during apiv1 → domain conversion, so every
		// `kuso project service add ... --runtime worker --from-service
		// X` request hit the server's "fromService required" check
		// because the field never crossed the wire. Worker creation
		// has been broken via the API since the apiv1 split.
		FromService: in.FromService,
	}
	if in.Repo != nil {
		out.Repo = &projects.CreateServiceRepo{URL: in.Repo.URL, Path: in.Repo.Path, Provider: in.Repo.Provider, DefaultBranch: in.Repo.DefaultBranch, Token: in.Repo.Token}
	}
	if len(in.Domains) > 0 {
		out.Domains = make([]projects.ServiceDomain, len(in.Domains))
		for i, d := range in.Domains {
			out.Domains[i] = projects.ServiceDomain{Host: d.Host, TLS: d.TLS, TLSSecret: d.TLSSecret, KusoDomainRules: kube.KusoDomainRules(d.DomainRules)}
		}
	}
	if len(in.EnvVars) > 0 {
		out.EnvVars = apiv1EnvVarsToDomain(in.EnvVars)
	}
	if in.Scale != nil {
		out.Scale = &projects.ServiceScale{
			Min: in.Scale.Min, Max: in.Scale.Max, TargetCPU: in.Scale.TargetCPU,
			ScaleUpStabilizationSeconds: in.Scale.ScaleUpStabilizationSeconds, ScaleUpPods: in.Scale.ScaleUpPods,
			ScaleUpPercent: in.Scale.ScaleUpPercent, ScaleDownStabilizationSeconds: in.Scale.ScaleDownStabilizationSeconds,
		}
	}
	if in.Sleep != nil {
		out.Sleep = &projects.ServiceSleep{Enabled: in.Sleep.Enabled, AfterMinutes: in.Sleep.AfterMinutes, NonProduction: in.Sleep.NonProduction, ServeStale: in.Sleep.ServeStale}
	}
	if in.Static != nil {
		out.Static = &projects.ServiceStaticSpec{
			BuilderImage: in.Static.BuilderImage,
			RuntimeImage: in.Static.RuntimeImage,
			BuildCmd:     in.Static.BuildCmd,
			OutputDir:    in.Static.OutputDir,
		}
	}
	if in.Buildpacks != nil {
		out.Buildpacks = &projects.ServiceBuildpacksSpec{
			BuilderImage:   in.Buildpacks.BuilderImage,
			LifecycleImage: in.Buildpacks.LifecycleImage,
		}
	}
	if in.GitHub != nil && in.GitHub.InstallationID > 0 {
		out.GitHub = &projects.CreateProjectGithubSpec{InstallationID: in.GitHub.InstallationID}
	}
	if in.Image != nil {
		out.Image = &projects.ServiceImageSpec{Repository: in.Image.Repository, Tag: in.Image.Tag}
		if in.Image.PullSecret != "" {
			ps := in.Image.PullSecret
			out.Image.PullSecret = &ps
		}
	}
	// Release hook, build args, public env, and security context were
	// silently DROPPED by this conversion before — the wire DTO didn't
	// carry them, so callers sending them got 201 with the config
	// missing. Map them through 1:1 with the internal create shape.
	if in.Release != nil {
		out.Release = &projects.PatchReleaseRequest{
			Command:        in.Release.Command,
			TimeoutSeconds: in.Release.TimeoutSeconds,
			Rehearse:       &in.Release.Rehearse,
		}
	}
	out.SnapshotBeforeDeploy = in.SnapshotBeforeDeploy
	out.BuildArgs = in.BuildArgs
	out.PublicEnv = in.PublicEnv
	if in.SecurityContext != nil {
		sc := &kube.KusoSecurityContext{
			AllowPrivilegeEscalation: in.SecurityContext.AllowPrivilegeEscalation,
		}
		if in.SecurityContext.Capabilities != nil {
			sc.Capabilities = &kube.KusoCapabilities{Add: in.SecurityContext.Capabilities.Add}
		}
		out.SecurityContext = sc
	}
	out.Resources = in.Resources
	for _, v := range in.EnvValues {
		out.EnvValues = append(out.EnvValues, projects.EnvValue{Name: v.Name, Value: v.Value})
	}
	out.SubscribedAddons = in.SubscribedAddons
	return out
}

// apiv1EnvVarsToDomain converts the wire env-var slice to the
// domain shape. Same fields, separate type — kept distinct so
// rotating one doesn't accidentally rotate the other.
func apiv1EnvVarsToDomain(in []apiv1.EnvVar) []projects.EnvVar {
	out := make([]projects.EnvVar, len(in))
	for i, v := range in {
		out[i] = projects.EnvVar{Name: v.Name, Value: v.Value, ValueFrom: v.ValueFrom}
	}
	return out
}

// apiv1UpdateToDomain converts the wire PATCH shape to the internal
// one. Pointer semantics are preserved end-to-end: nil = leave alone,
// non-nil = apply (even when the dereferenced value is zero).
func apiv1UpdateToDomain(in apiv1.UpdateProjectRequest) projects.UpdateProjectRequest {
	out := projects.UpdateProjectRequest{
		Description:        in.Description,
		BaseDomain:         in.BaseDomain,
		AlwaysOn:           in.AlwaysOn,
		IncidentMonitoring: in.IncidentMonitoring,
		ClearDefaultRepo:   in.ClearDefaultRepo,
		DependencyUpdates:  in.DependencyUpdates,
	}
	if in.DefaultRepo != nil {
		out.DefaultRepo = &projects.CreateProjectRepoSpec{
			URL:           in.DefaultRepo.URL,
			DefaultBranch: in.DefaultRepo.DefaultBranch,
			Path:          in.DefaultRepo.Path,
		}
	}
	if in.GitHub != nil {
		out.GitHub = &projects.CreateProjectGithubSpec{InstallationID: in.GitHub.InstallationID}
	}
	if in.Previews != nil {
		out.Previews = &projects.UpdateProjectPreviewsSpec{
			Enabled:          in.Previews.Enabled,
			TTLDays:          in.Previews.TTLDays,
			BaseDomain:       in.Previews.BaseDomain,
			BasicAuthSecret:  in.Previews.BasicAuthSecret,
			SkipDrafts:       in.Previews.SkipDrafts,
			RequireLabel:     in.Previews.RequireLabel,
			BranchEnvs:       apiv1BranchEnvs(in.Previews.BranchEnvs),
			ReclaimAfterDays: in.Previews.ReclaimAfterDays,
		}
	}
	if in.Uptime != nil {
		out.Uptime = &projects.UpdateUptimeSpec{Disabled: in.Uptime.Disabled, Path: in.Uptime.Path}
	}
	if in.ConfigAsCode != nil {
		out.ConfigAsCode = &projects.UpdateConfigAsCodeSpec{Enabled: in.ConfigAsCode.Enabled, AllowPrune: in.ConfigAsCode.AllowPrune}
	}
	if in.RequestLimits != nil {
		out.RequestLimits = &projects.PatchRequestLimits{
			MaxConcurrent: in.RequestLimits.MaxConcurrent,
			RatePerSecond: in.RequestLimits.RatePerSecond,
			Burst:         in.RequestLimits.Burst,
		}
	}
	return out
}

// ProjectsHandler wires HTTP routes onto the projects domain service.
// Svc is a ProjectsAPI (interface, not concrete) so tests can stand
// up a fake without the full projects.Service machinery. The
// Kube/Namespace/Reconciler fields back the config-as-code endpoint
// (POST /api/projects/{p}/apply); they're optional and the handler
// returns 503 when nil.
type ProjectsHandler struct {
	Svc        ProjectsAPI
	Logger     *slog.Logger
	Kube       *kube.Client
	Namespace  string
	Reconciler *spec.Reconciler
	// Usage is the podusage history behind /api/insights CPU and memory.
	// Optional: nil leaves those series empty.
	Usage *podusage.Store
	// DB is used for the tenancy filter on /api/projects (admins
	// bypass; everyone else sees only projects they belong to).
	// Optional: when nil the filter no-ops, preserving the
	// pre-tenancy "everyone sees everything" behaviour.
	DB *db.DB
	// summaries holds the dashboard cards every viewer shares.
	summaries summaryCache
	fleetOnce sync.Once
	fleetEnvs *fleetCache[[]fleetEnv]
	crsOnce   sync.Once
	fleetCRs  *fleetCache[fleetCRs]
	// Audit logs sensitive mutations (env-var writes, secret writes,
	// service deletes, role grants). Optional — when nil the audit
	// calls no-op so an audit-disabled deploy still works.
	Audit *audit.Service
	// AddonReverter replays a stored addon-patch snapshot (the
	// revisions revert path for kind=addon). Optional — when nil,
	// addon revert returns 501. Satisfied by *addons.Service.
	AddonReverter AddonReverter
	// Addons puts each project's addon state on its dashboard card. Nil
	// leaves the field null. Satisfied by *addons.Service.
	Addons SummaryAddons
	// Bin keeps deleted services, environments and projects for a while.
	// Nil or off deletes right away.
	Bin *trash.Service
	// FirstBuildTrigger kicks the initial build for a newly created
	// repo-backed service. Optional — when nil, service creation
	// behaves as before (the service waits for the next git push).
	// Satisfied by *builds.Service.
	//
	// Why this lives on the SERVER: AddService creates the CR and its
	// production env but never built anything, so a new service sat at
	// 0/0 until someone pushed a commit. The web wizard papered over it
	// by calling POST .../builds itself, which meant `kuso project
	// service add` and the MCP add_service tool — the two surfaces an
	// agent uses — still dead-ended silently. Triggering here fixes all
	// three at once.
	FirstBuildTrigger FirstBuildTrigger

	// domainStatus caches GetEnvDomainsStatus responses for 30s.
	domainStatus domainStatusCache

	fleetDomainsOnce sync.Once
	fleetDomains     *fleetCache[fleetDomainsResponse]

	// insightsCerts caches the cluster's Certificates for /api/insights.
	insightsCerts certCache

	// ImageChecker answers image-check; nil uses the public-only default.
	ImageChecker *imagecheck.Checker

	// Cfg holds the cost rates; nil reports resource amounts only.
	Cfg *config.Service
	// Updater reports a pending kuso update on the "Needs you" list.
	Updater *updater.Service
	// Dispatch is the whole router: fixes run as the API calls they stand
	// for, through it, with the caller's own credentials.
	Dispatch http.Handler
	// PromByService runs a PromQL instant query and returns value by the
	// Traefik "service" label. Nil uses the in-cluster Prometheus.
	PromByService func(ctx context.Context, q string) (map[string]float64, error)
	needsOnce     sync.Once
	needsSnap     *snapshot.Cache[needsSnapshot]
}

// SummaryAddons is the slice of addons.Service the projects summary needs.
type SummaryAddons interface {
	List(ctx context.Context, project string) ([]kube.KusoAddon, error)
	WithLiveStatus(list []kube.KusoAddon) []kube.KusoAddon
}

// AddonReverter is the slice of addons.Service the revisions revert
// handler needs — kept as an interface so the projects handler doesn't
// import the addons package wholesale.
type AddonReverter interface {
	RevertAddon(ctx context.Context, project, name string, patch json.RawMessage) error
	RevertMoves(ctx context.Context, project, name string, patch json.RawMessage) (pooler, bucket bool, err error)
}

// FirstBuildTrigger is the slice of builds.Service needed to start a
// service's first build. Interface-typed so the projects handler
// doesn't take a hard dependency on the builds package.
type FirstBuildTrigger interface {
	CreateForService(ctx context.Context, project, service, branch string) error
}

// Mount registers all /api/projects/* routes onto the given router.
func (h *ProjectsHandler) Mount(r chi.Router) {
	r.Get("/api/projects", h.List)
	r.Post("/api/projects", h.Create)
	// Batched dashboard rollup: describe + metrics for every project the
	// caller can access, in ONE request. Replaces the web dashboard's
	// 2-requests-per-card fan-out (a describe + a metrics poll per
	// project). Static segment, so chi resolves it ahead of {project};
	// "summary" is a reserved project name (see projects.reservedRouteNames).
	r.Get("/api/projects/summary", h.Summary)
	r.Get("/api/domains/status", h.FleetDomainsStatus)
	r.Get("/api/projects/pulse", h.Pulse)
	r.Get("/api/insights", h.Insights)
	r.Get("/api/projects/{project}", h.Describe)
	r.Patch("/api/projects/{project}", h.Update)
	r.Delete("/api/projects/{project}", h.Delete)
	// Project-wide hard stop / start (all services at once).
	r.Post("/api/projects/{project}/stop", h.StopProject)
	r.Post("/api/projects/{project}/start", h.StartProject)

	r.Get("/api/projects/{project}/services", h.ListServices)
	r.Post("/api/projects/{project}/services", h.AddService)
	r.Get("/api/projects/{project}/services/{service}", h.GetService)
	r.Patch("/api/projects/{project}/services/{service}", h.PatchService)
	r.Delete("/api/projects/{project}/services/{service}", h.DeleteService)
	// Delta operations on the most-edited fields. PatchService takes a
	// whole-list replacement which last-write-wins under concurrent
	// edits; these endpoints serialise per (project, service) so two
	// simultaneous "add this domain" / "set this env var" calls both
	// land. See server-go/internal/projects/services_deltas.go.
	r.Post("/api/projects/{project}/services/{service}/domains", h.AddDomain)
	r.Delete("/api/projects/{project}/services/{service}/domains/{host}", h.RemoveDomain)
	r.Put("/api/projects/{project}/services/{service}/env-vars/{name}", h.SetEnvVar)
	r.Delete("/api/projects/{project}/services/{service}/env-vars/{name}", h.UnsetEnvVar)
	// Staged changes: variable writes/removals plus a spec patch applied
	// together, so each env CR is written (and rolled) once.
	r.Post("/api/projects/{project}/services/{service}/changes", h.ApplyServiceChanges)
	// The same edits before they're applied, kept on the server so they
	// survive a closed tab and teammates see them (staged.go).
	r.Get("/api/projects/{project}/staged", h.ListStagedChanges)
	r.Delete("/api/projects/{project}/staged", h.DeleteStagedChanges)
	r.Put("/api/projects/{project}/staged/{service}", h.PutStagedChange)
	r.Delete("/api/projects/{project}/staged/{service}", h.DeleteStagedChanges)
	// Rename is a separate endpoint because it's clone-then-delete
	// rather than a normal patch — the URL the new resource lives
	// at is different from the one the request came in on, and
	// callers need to know the cost (brief downtime + DNS cutover).
	r.Post("/api/projects/{project}/services/{service}/rename", h.RenameService)
	// Config-as-code: plan/apply a kuso.yml against the project. Body
	// is the raw YAML; ?dryRun=1 returns the plan without writing.
	r.Post("/api/projects/{project}/apply", h.Apply)
	// Config-as-code: export the project's live state as a kuso.yaml
	// document. The result re-planned against the cluster is a no-op.
	r.Get("/api/projects/{project}/spec", h.Spec)
	r.Get("/api/projects/{project}/services/{service}/env", h.GetEnv)
	r.Post("/api/projects/{project}/services/{service}/env", h.SetEnv)
	// Env-var detection from the most recent build's source-scan
	// (env-detect init container). Returns the names + the timestamp
	// of the build that produced them — UI flags any name that's
	// referenced in source but missing from the saved env.
	r.Get("/api/projects/{project}/services/{service}/env/detected", h.GetDetectedEnv)
	// Per-service shared-secret subscription (v0.16.10). GET returns
	// the available keys grouped by source secret + the current
	// subscription. PUT replaces the subscription list outright.
	r.Get("/api/projects/{project}/services/{service}/shared-env-keys", h.GetSharedEnvKeys)
	r.Put("/api/projects/{project}/services/{service}/shared-env-keys", h.SetSharedEnvKeys)
	// Per-service addon-conn subscription (v0.16.23).
	r.Get("/api/projects/{project}/services/{service}/subscribed-addons", h.GetSubscribedAddons)
	r.Put("/api/projects/{project}/services/{service}/subscribed-addons", h.SetSubscribedAddons)
	// Per-env custom domains (v0.16.19). Edits are scoped to the
	// addressed env; no propagation to sibling envs.
	r.Put("/api/projects/{project}/services/{service}/envs/{env}/domains", h.SetEnvDomains)
	r.Post("/api/projects/{project}/services/{service}/envs/{env}/domains", h.AddEnvDomain)
	r.Delete("/api/projects/{project}/services/{service}/envs/{env}/domains/{host}", h.RemoveEnvDomain)
	// Read-only DNS + TLS status per env host (cached 30s).
	r.Get("/api/projects/{project}/services/{service}/envs/{env}/domains/status", h.GetEnvDomainsStatus)
	// Per-env env-var overrides — write a value onto ONE env CR's envVars
	// that wins over the service-level value for that key (e.g. staging's
	// NEXT_PUBLIC_ENVIRONMENT=staging vs production's =production).
	r.Get("/api/projects/{project}/services/{service}/envs/{env}/access", h.GetEnvAccess)
	r.Get("/api/projects/{project}/services/{service}/envs/{env}/overrides", h.GetEnvOverrides)
	r.Patch("/api/projects/{project}/services/{service}/envs/{env}/overrides", h.PatchEnvOverrides)
	r.Get("/api/projects/{project}/services/{service}/files", h.ListFiles)
	r.Put("/api/projects/{project}/services/{service}/files", h.SetFile)
	r.Delete("/api/projects/{project}/services/{service}/files", h.DeleteFile)
	r.Put("/api/projects/{project}/services/{service}/envs/{env}/image", h.DeployEnvImage)
	r.Delete("/api/projects/{project}/services/{service}/envs/{env}/image", h.FollowServiceImage)
	r.Post("/api/projects/{project}/services/{service}/promote", h.PromoteImage)
	r.Get("/api/projects/{project}/services/{service}/envs/{env}/serving-revert", h.PreviewServingRevert)
	r.Post("/api/projects/{project}/services/{service}/envs/{env}/serving-revert", h.ApplyServingRevert)
	r.Get("/api/projects/{project}/services/{service}/envs/{env}/resolved", h.GetResolvedEnv)
	r.Put("/api/projects/{project}/services/{service}/envs/{env}/password", h.SetEnvPassword)
	r.Delete("/api/projects/{project}/services/{service}/envs/{env}/password", h.ClearEnvPassword)
	r.Put("/api/projects/{project}/services/{service}/envs/{env}/ip-allowlist", h.SetEnvIPAllowList)
	r.Delete("/api/projects/{project}/services/{service}/envs/{env}/ip-allowlist", h.ClearEnvIPAllowList)
	r.Get("/api/projects/{project}/previews/password", h.GetPreviewPassword)
	r.Put("/api/projects/{project}/previews/password", h.SetPreviewPassword)
	r.Delete("/api/projects/{project}/previews/password", h.ClearPreviewPassword)
	r.Put("/api/projects/{project}/services/{service}/envs/{env}/maintenance", h.SetEnvMaintenance)
	r.Put("/api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}", h.SetEnvScopedVar)
	r.Delete("/api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}", h.UnsetEnvScopedVar)
	// Drift report — pending-changes surface for the service overlay.
	// Returns the list of fields that differ between the saved
	// service spec and the running env CR, plus a boolean for
	// helm-operator's reconcile lag.
	r.Get("/api/projects/{project}/services/{service}/drift", h.GetDrift)
	// Custom environments: POST .../envs creates a non-prod, non-preview
	// env (e.g. staging on a branch). Production auto-creates with the
	// service; preview envs come from the GH PR webhook.
	r.Post("/api/projects/{project}/services/{service}/envs", h.AddEnvironment)
	r.Post("/api/projects/{project}/services/{service}/wake", h.Wake)
	// Hard stop / start: pin to 0 replicas with no wake-on-traffic
	// (stop), then restore (start). Distinct from sleep + wake.
	r.Post("/api/projects/{project}/services/{service}/stop", h.Stop)
	r.Post("/api/projects/{project}/services/{service}/start", h.Start)
	// Pods lookup for a service+env. Used by `kuso shell` to resolve
	// a target pod for kubectl exec, and by future shell tab in the
	// web UI. Slim summary — name, ready, container list.
	r.Get("/api/projects/{project}/services/{service}/pods", h.ListPods)
	// The env's latest container crash: exit reason, the dead run's log
	// tail and its classification (?env=, default production).
	r.Get("/api/projects/{project}/services/{service}/crash", h.CrashReport)
	// Does repository:tag exist in its registry? Asked before an image
	// deploy (?repository=&tag=); anonymous, so private images read unknown.
	r.Get("/api/projects/{project}/services/{service}/image-check", h.ImageCheck)
	// Recent kube events for the env's pods + Deployment (?env=, default
	// production). Viewer-gated; explains a stuck rollout inline.
	r.Get("/api/projects/{project}/services/{service}/events", h.ListPodEvents)
	// Health-check "Test path": GET one path on one of the service's own
	// ready pods, from the server. Editor-gated like the settings it tests.
	r.Post("/api/projects/{project}/services/{service}/healthcheck/test", h.TestHealthcheck)

	r.Get("/api/projects/{project}/envs", h.ListEnvironments)
	// PR previews and branch envs, one entry each, with their addresses
	// and when they go away.
	r.Get("/api/projects/{project}/previews", h.ListPreviews)
	r.Get("/api/projects/{project}/envs/{env}", h.GetEnvironment)
	r.Delete("/api/projects/{project}/envs/{env}", h.DeleteEnvironment)

	// Project-level env groups. An "env group" is the user-facing
	// "production" / "staging" / "client-demo" concept — a name that
	// spans every service + (optionally fresh) addon in the project.
	// Backed by per-service KusoEnvironment CRs labelled with
	// kuso.sislelabs.com/env=<group-name>; production is the default.
	r.Get("/api/projects/{project}/env-groups", h.ListEnvGroups)
	r.Post("/api/projects/{project}/env-groups", h.CreateEnvGroup)
	r.Get("/api/projects/{project}/env-groups/{name}", h.GetEnvGroup)
	r.Delete("/api/projects/{project}/env-groups/{name}", h.DeleteEnvGroup)
	// Per-service branch override inside a non-production env. Lets
	// the user point one service at a different branch in their
	// staging env without affecting production.
	r.Patch(
		"/api/projects/{project}/env-groups/{name}/services/{service}/branch",
		h.SetEnvGroupServiceBranch,
	)
	// Revision history. Read endpoints list/show; revert is a POST so
	// a bookmark/refresh doesn't accidentally re-apply. Kind is
	// "service" | "addon" | "environment"; name is the SHORT name.
	r.Get("/api/projects/{project}/revisions/{kind}/{name}", h.ListRevisions)
	r.Get("/api/projects/{project}/revisions/{id}", h.GetRevision)
	r.Post("/api/projects/{project}/revisions/{id}/revert", h.RevertRevision)
}

// projectDeleteBudget bounds the whole project-delete fan-out.
const projectDeleteBudget = 2 * time.Minute

// structuralCtx is for a call that makes or removes several objects: it has
// time for them all, and a client that hangs up doesn't leave half of them.
func structuralCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), projectDeleteBudget)
}

// projectCtx pulls a 5-second timeout context from the request. Same
// budget as the auth handler — kube round-trips against the live cluster
// can occasionally stall and the caller is on a synchronous HTTP request.
func projectCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// maskKusoEnvVars replaces every literal env-var Value with the mask
// sentinel, in place. Names + valueFrom refs survive so the editor UI
// still shows which keys exist. Mirrors maskEnvValues (which operates on
// the projects.EnvVar wire shape) for the raw kube.KusoEnvVar carried on
// Service/Environment CRs.
func maskKusoEnvVars(vars []kube.KusoEnvVar) {
	for i := range vars {
		if vars[i].Value != "" {
			vars[i].Value = envMaskSentinel
		}
	}
}

// shortServiceName strips the "<project>-" prefix from a KusoService CR
// name to recover the user-facing short name. Service CRs are named
// <project>-<service>; the short form is what the domain enrichment
// methods (and every /services/{service} route) address.
func shortServiceName(project, crName string) string {
	prefix := project + "-"
	if strings.HasPrefix(crName, prefix) {
		return strings.TrimPrefix(crName, prefix)
	}
	return crName
}

// enrichServicesWithManagedSecretKeys surfaces managed-secret keys on
// every service in a list before the mask runs. Per-service short name is
// recovered from the CR name. Best-effort inside the domain call.
func enrichServicesWithManagedSecretKeys(ctx context.Context, svc ProjectsAPI, project string, svcs []kube.KusoService) {
	for i := range svcs {
		svc.EnrichServiceWithManagedSecretKeys(ctx, project, shortServiceName(project, svcs[i].Name), &svcs[i])
	}
}

// enrichEnvsWithManagedSecretKeys is the slice form for env lists.
func enrichEnvsWithManagedSecretKeys(ctx context.Context, svc ProjectsAPI, project string, envs []kube.KusoEnvironment) {
	for i := range envs {
		svc.EnrichEnvWithManagedSecretKeys(ctx, project, &envs[i])
	}
}

// maskServiceEnvIfNeeded masks the env-var VALUES on a service CR unless
// the caller may read secrets. Env values are admin-only (secrets:read);
// every endpoint that serializes a KusoService to the client MUST route
// it through here so the admin-only mask can't regress per-handler. The
// mutation is in place on the passed copy — callers must hand it a fresh
// decode (the domain service returns one per call), never a cached CR.
func maskServiceEnvIfNeeded(ctx context.Context, dbConn *db.DB, project string, svc *kube.KusoService) {
	if svc == nil || callerCanReadSecrets(ctx, dbConn, project) {
		return
	}
	maskServiceSpec(&svc.Spec)
}

// maskServicesEnvIfNeeded is the slice form of maskServiceEnvIfNeeded for
// list endpoints. The secret-read gate is resolved once (it's the same
// answer for every service in one project) and applied across the slice.
func maskServicesEnvIfNeeded(ctx context.Context, dbConn *db.DB, project string, svcs []kube.KusoService) {
	if len(svcs) == 0 || callerCanReadSecrets(ctx, dbConn, project) {
		return
	}
	for i := range svcs {
		maskServiceSpec(&svcs[i].Spec)
	}
}

func maskServiceSpec(s *kube.KusoServiceSpec) {
	maskKusoEnvVars(s.EnvVars)
	projects.MaskFiles(s.Files)
	projects.MaskBuildArgs(s.BuildArgs)
}

func maskEnvSpec(s *kube.KusoEnvironmentSpec) {
	maskKusoEnvVars(s.EnvVars)
	projects.MaskEnvFiles(s.Files)
	if s.Overrides != nil {
		projects.MaskBuildArgs(s.Overrides.BuildArgs)
	}
}

// maskEnvIfNeeded masks the env-var VALUES on a KusoEnvironment CR unless
// the caller may read secrets. Same admin-only gate as the service form —
// an env CR carries a resolved copy of the service's env vars, so leaking
// it plaintext is the same disclosure.
func maskEnvIfNeeded(ctx context.Context, dbConn *db.DB, project string, env *kube.KusoEnvironment) {
	if env == nil || callerCanReadSecrets(ctx, dbConn, project) {
		return
	}
	maskEnvSpec(&env.Spec)
}

// maskEnvsIfNeeded is the slice form of maskEnvIfNeeded for list endpoints.
func maskEnvsIfNeeded(ctx context.Context, dbConn *db.DB, project string, envs []kube.KusoEnvironment) {
	if len(envs) == 0 || callerCanReadSecrets(ctx, dbConn, project) {
		return
	}
	for i := range envs {
		maskEnvSpec(&envs[i].Spec)
	}
}

// redactRepoRefCreds returns a clone of ref with embedded URL
// credentials removed, or ref itself when there's nothing to strip.
// Clone (not in-place mutate) because the ref pointer may be shared
// with a fresh decode the caller still owns elsewhere.
func redactRepoRefCreds(ref *kube.KusoRepoRef) *kube.KusoRepoRef {
	if ref == nil || !kube.RepoURLHasCredentials(ref.URL) {
		return ref
	}
	cp := *ref
	cp.URL = kube.StripRepoURLCredentials(ref.URL)
	return &cp
}

// redactProjectRepoIfNeeded strips credentials from a project's
// defaultRepo URL for EVERY caller, secrets:read holders included.
// Deploy-token URLs (https://user:gldt-xxx@gitlab.com/…) are working
// clone credentials and no client needs them back: project Update and
// PatchService keep the stored userinfo when a redacted URL is echoed
// (kube.RepoURLEchoesRedacted). Every endpoint serializing a KusoProject
// must route through here. ctx/dbConn are kept so call sites stay stable.
func redactProjectRepoIfNeeded(_ context.Context, _ *db.DB, p *kube.KusoProject) {
	if p == nil {
		return
	}
	p.Spec.DefaultRepo = redactRepoRefCreds(p.Spec.DefaultRepo)
}

// redactServicesRepoIfNeeded is the service-slice form.
func redactServicesRepoIfNeeded(_ context.Context, _ *db.DB, _ string, svcs []kube.KusoService) {
	for i := range svcs {
		svcs[i].Spec.Repo = redactRepoRefCreds(svcs[i].Spec.Repo)
	}
}

// redactServiceRepoIfNeeded is the single-service form.
func redactServiceRepoIfNeeded(_ context.Context, _ *db.DB, _ string, svc *kube.KusoService) {
	if svc == nil {
		return
	}
	svc.Spec.Repo = redactRepoRefCreds(svc.Spec.Repo)
}

// filterProjectsForCaller applies the /api/projects tenancy filter to a
// full CR list: non-admins only see projects they have a
// ProjectMembership on; admins (settings:admin) bypass with the full
// list. Pending users get an empty slice — they're auth'd but invisible
// to the rest of the system. Shared by List and Summary so the batched
// dashboard endpoint can never disclose more than the list it batches.
//
// On a tenancy-resolution error the response is already written (500)
// and ok=false is returned — fail CLOSED: skipping the filter would
// hand a non-admin the full project list (names + specs). A 500 is
// honest and retryable; the silent full-list disclosure is neither.
func (h *ProjectsHandler) filterProjectsForCaller(ctx context.Context, w http.ResponseWriter, all []kube.KusoProject) ([]kube.KusoProject, bool) {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok || auth.CallerIsInstanceAdmin(claims) || (h.DB == nil && claims.Scope == nil) {
		return all, true
	}
	if h.DB == nil {
		return nil, true
	}
	tenancy, terr := h.DB.ListUserTenancyCached(ctx, claims.UserID)
	if terr != nil {
		h.Logger.Error("list projects: tenancy filter unavailable", "user", claims.UserID, "err", terr)
		writeErr(w, http.StatusInternalServerError, "internal")
		return nil, false
	}
	filtered := all[:0]
	for _, p := range all {
		if auth.CallerProjectRole(claims, tenancy, p.Name) != "" {
			filtered = append(filtered, p)
		}
	}
	return filtered, true
}

func (h *ProjectsHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	out, err := h.Svc.List(ctx)
	if err != nil {
		h.fail(w, "list projects", err)
		return
	}
	out, ok := h.filterProjectsForCaller(ctx, w, out)
	if !ok {
		return
	}
	// Strip repo-URL credentials per project (the gate differs per
	// project: a caller can be admin on one and viewer on another).
	// Tenancy is cached, so this is N map lookups, not N queries.
	for i := range out {
		redactProjectRepoIfNeeded(ctx, h.DB, &out[i])
	}
	// The informer-backed list comes back in map order; sort so raw API
	// callers get a stable order.
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, out)
}

func (h *ProjectsHandler) Create(w http.ResponseWriter, r *http.Request) {
	// Project creation is an instance-level action: project:write is a
	// per-PROJECT perm not present in any JWT, and there is no project
	// to be a member of yet. Gate on projects:create — carried by
	// instance ADMINS and instance EDITORS (self-serve; they become
	// project-admin of what they create via the grant below). The
	// settings:admin alternative keeps pre-resolver admin tokens
	// working on wiring that has no PermissionResolver installed.
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !auth.HasAny(claims.Permissions, auth.PermProjectsCreate, auth.PermSettingsAdmin) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return
	}
	var wire apiv1.CreateProjectRequest
	if err := decodeStrict(r.Body, &wire); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	req := apiv1CreateToDomain(wire)
	// Re-creating a deleted project's name re-attaches whatever its
	// non-purge delete kept (addon volumes + credentials), and the
	// creator becomes project admin of it. Only an instance admin may
	// adopt that data.
	if !auth.Has(claims.Permissions, auth.PermSettingsAdmin) {
		retained, rerr := h.Svc.RetainedData(ctx, req)
		if rerr != nil {
			h.fail(w, "create project", rerr)
			return
		}
		if len(retained) > 0 {
			if it := heldInBin(ctx, h.Bin, trash.KindProject, req.Name, isName(req.Name)); it != nil {
				h.fail(w, "create project", binHeldErr(projects.ErrConflict, it))
				return
			}
			// The volume names stay out: the namespace asked for may be
			// another, live project's, which this caller can't see.
			writeErr(w, http.StatusConflict, fmt.Sprintf(
				"project %q can't be created there: its namespace already holds kuso data; ask an instance admin, or pick another name",
				req.Name))
			return
		}
	}
	out, err := h.Svc.Create(ctx, req)
	if err != nil {
		err = binHolds(ctx, h.Bin, err, projects.ErrConflict, trash.KindProject, req.Name, isName(req.Name))
		h.fail(w, "create project", err)
		return
	}
	// Self-grant: a non-admin creator gets project-admin on the project
	// they just created — otherwise it would be invisible to them (no
	// grant → ProjectRoleFor returns ""). Instance admins skip this;
	// they're implicitly admin-on-every-project. Best-effort: a failed
	// grant leaves a project only admins can see, which the error nudges
	// the operator to fix; it must not roll back the created project.
	if h.DB != nil && !auth.Has(claims.Permissions, auth.PermSettingsAdmin) {
		if _, gerr := h.DB.AddProjectGrant(ctx, out.Name, claims.UserID, "", db.ProjectRoleAdmin); gerr != nil {
			h.Logger.Error("create project: self-grant failed — project visible to admins only",
				"project", out.Name, "user", claims.UserID, "err", gerr)
		} else {
			h.DB.EvictUserTenancy(claims.UserID)
		}
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: "info", Action: "project.create", Pipeline: out.Name,
			Resource: "project/" + out.Name, Message: "created project " + out.Name,
		})
	}
	// The creator is normally project-admin (self-grant above) so this
	// is a no-op for them; it matters when the self-grant failed.
	redactProjectRepoIfNeeded(ctx, h.DB, out)
	writeJSON(w, http.StatusCreated, out)
}

func (h *ProjectsHandler) Describe(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleViewer) {
		return
	}
	project := chi.URLParam(r, "project")
	out, err := h.Svc.Describe(ctx, project)
	if err != nil {
		h.fail(w, "describe project", err)
		return
	}
	describeNotInBin(out)
	// The rollup embeds full Service + Environment CRs, both carrying
	// env-var VALUES. Mask them for callers who can't read secrets — the
	// same admin-only gate GetService/GetEnv enforce.
	if out != nil {
		// Surface managed-secret keys as name-only entries BEFORE masking
		// so they list alongside literal env vars (masked uniformly).
		enrichServicesWithManagedSecretKeys(ctx, h.Svc, project, out.Services)
		enrichEnvsWithManagedSecretKeys(ctx, h.Svc, project, out.Environments)
		maskServicesEnvIfNeeded(ctx, h.DB, project, out.Services)
		maskEnvsIfNeeded(ctx, h.DB, project, out.Environments)
		redactProjectRepoIfNeeded(ctx, h.DB, out.Project)
		redactServicesRepoIfNeeded(ctx, h.DB, project, out.Services)
	}
	writeJSON(w, http.StatusOK, out)
}

// projectSummaryItem is one dashboard card's worth of data in the
// batched GET /api/projects/summary response. Services and Environments
// are slim views (summaryService/summaryEnvironment) carrying only what
// the cards, health rollup, palette and top bar read; the full CRs stay
// on GET /api/projects/{project}. Shipping full CRs here grew linearly
// with the fleet on a 30s poll per tab (SCL-2). Keep web
// KusoServiceSummary/KusoEnvironmentSummary in sync with these.
type projectSummaryItem struct {
	Project      *kube.KusoProject      `json:"project"`
	Services     []summaryService       `json:"services"`
	Environments []summaryEnvironment   `json:"environments"`
	Addons       []summaryAddon         `json:"addons"` // null: couldn't be read
	Metrics      projectMetricsResponse `json:"metrics"`
}

type summaryMeta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace,omitempty"`
	UID               string            `json:"uid,omitempty"`
	CreationTimestamp string            `json:"creationTimestamp,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	Annotations       map[string]string `json:"annotations,omitempty"`
}

// summaryEnvVar is a name only: env values never ride the summary, so it
// needs no secrets:read mask.
type summaryEnvVar struct {
	Name string `json:"name,omitempty"`
}

type summaryServiceSpec struct {
	Project     string            `json:"project"`
	DisplayName string            `json:"displayName,omitempty"`
	Repo        *kube.KusoRepoRef `json:"repo,omitempty"`
	Runtime     string            `json:"runtime,omitempty"`
	Port        int32             `json:"port,omitempty"`
	Domains     []kube.KusoDomain `json:"domains,omitempty"`
	Stopped     bool              `json:"stopped,omitempty"`
	Internal    bool              `json:"internal,omitempty"`
	EnvVars     []summaryEnvVar   `json:"envVars,omitempty"`
}

type summaryService struct {
	Metadata summaryMeta        `json:"metadata"`
	Spec     summaryServiceSpec `json:"spec"`
	// FailedBuild is the newest build of what production deploys, when it
	// failed. Clients that don't know it ignore it.
	FailedBuild *summaryBuild `json:"failedBuild,omitempty"`
}

type summaryBuild struct {
	ID     string `json:"id"`
	Branch string `json:"branch,omitempty"`
	Status string `json:"status"`
}

type summaryImage struct {
	Tag string `json:"tag,omitempty"`
}

type summaryEnvSpec struct {
	Project         string                 `json:"project"`
	Service         string                 `json:"service"`
	Kind            string                 `json:"kind,omitempty"`
	Branch          string                 `json:"branch,omitempty"`
	Host            string                 `json:"host,omitempty"`
	AdditionalHosts []string               `json:"additionalHosts,omitempty"`
	DomainRoutes    []kube.KusoDomainRoute `json:"domainRoutes,omitempty"`
	TLSEnabled      bool                   `json:"tlsEnabled,omitempty"`
	EnvFromSecrets  []string               `json:"envFromSecrets,omitempty"`
	Image           *summaryImage          `json:"image,omitempty"`
	// Maintenance is set only while it's on.
	Maintenance *kube.KusoMaintenance `json:"maintenance,omitempty"`
}

type summaryEnvironment struct {
	Metadata summaryMeta    `json:"metadata"`
	Spec     summaryEnvSpec `json:"spec"`
	Status   map[string]any `json:"status,omitempty"`
}

type summaryAddonSpec struct {
	Project  string         `json:"project"`
	Kind     string         `json:"kind"`
	External map[string]any `json:"external,omitempty"`
	Pooler   map[string]any `json:"pooler,omitempty"`
}

// summaryAddon is what the status of an addon is read from; the full CR
// stays on GET /api/projects/{project}/addons.
type summaryAddon struct {
	Metadata summaryMeta      `json:"metadata"`
	Spec     summaryAddonSpec `json:"spec"`
	Status   map[string]any   `json:"status,omitempty"`
}

func toSummaryAddons(list []kube.KusoAddon) []summaryAddon {
	out := make([]summaryAddon, len(list))
	for i := range list {
		a := &list[i]
		keys := []string{"state", "stateDetail", "pods"}
		if _, ok := a.Status["state"]; !ok {
			// Cold pod cache: clients read the helm conditions instead.
			keys = []string{"conditions"}
		}
		st := map[string]any{}
		for _, k := range keys {
			if v, ok := a.Status[k]; ok {
				st[k] = v
			}
		}
		spec := summaryAddonSpec{Project: a.Spec.Project, Kind: a.Spec.Kind}
		if a.Spec.External != nil {
			spec.External = map[string]any{}
		}
		if a.Spec.Pooler != nil && a.Spec.Pooler.Enabled {
			spec.Pooler = map[string]any{"enabled": true}
		}
		out[i] = summaryAddon{Metadata: toSummaryMeta(&a.ObjectMeta), Spec: spec, Status: st}
	}
	return out
}

// summaryAddons reads the project's addons from the informer caches; nil
// when that failed.
func (h *ProjectsHandler) summaryAddons(ctx context.Context, project string) []summaryAddon {
	if h.Addons == nil {
		return nil
	}
	list, err := h.Addons.List(ctx, project)
	if err != nil {
		h.Logger.Warn("projects summary: list addons", "project", project, "err", err)
		return nil
	}
	return toSummaryAddons(h.Addons.WithLiveStatus(notInBin(list)))
}

func toSummaryMeta(m *metav1.ObjectMeta, keepAnnotations ...string) summaryMeta {
	out := summaryMeta{Name: m.Name, Namespace: m.Namespace, UID: string(m.UID), Labels: m.Labels}
	if !m.CreationTimestamp.IsZero() {
		out.CreationTimestamp = m.CreationTimestamp.UTC().Format(time.RFC3339)
	}
	for _, k := range keepAnnotations {
		if v, ok := m.Annotations[k]; ok {
			if out.Annotations == nil {
				out.Annotations = map[string]string{}
			}
			out.Annotations[k] = v
		}
	}
	return out
}

func toSummaryServices(svcs []kube.KusoService) []summaryService {
	out := make([]summaryService, len(svcs))
	for i := range svcs {
		s := &svcs[i]
		var vars []summaryEnvVar
		for _, v := range s.Spec.EnvVars {
			vars = append(vars, summaryEnvVar{Name: v.Name})
		}
		out[i] = summaryService{
			Metadata: toSummaryMeta(&s.ObjectMeta),
			Spec: summaryServiceSpec{
				Project: s.Spec.Project, DisplayName: s.Spec.DisplayName, Repo: s.Spec.Repo,
				Runtime: s.Spec.Runtime, Port: s.Spec.Port, Domains: s.Spec.Domains,
				Stopped: s.Spec.Stopped, Internal: s.Spec.Internal, EnvVars: vars,
			},
		}
	}
	return out
}

// summaryEnvStatusDropped are env status keys no summary consumer reads:
// helm conditions and the deployed-release record.
var summaryEnvStatusDropped = []string{"conditions", "deployedRelease"}

func toSummaryEnvironments(envs []kube.KusoEnvironment) []summaryEnvironment {
	out := make([]summaryEnvironment, len(envs))
	for i := range envs {
		e := &envs[i]
		var st map[string]any
		if len(e.Status) > 0 {
			st = make(map[string]any, len(e.Status))
			for k, v := range e.Status {
				if !slices.Contains(summaryEnvStatusDropped, k) {
					st[k] = v
				}
			}
		}
		var img *summaryImage
		if e.Spec.Image != nil && e.Spec.Image.Tag != "" {
			img = &summaryImage{Tag: e.Spec.Image.Tag}
		}
		var maint *kube.KusoMaintenance
		if e.Spec.InMaintenance() {
			maint = e.Spec.Maintenance
		}
		out[i] = summaryEnvironment{
			Metadata: toSummaryMeta(&e.ObjectMeta, kube.AnnPromotedAt),
			Spec: summaryEnvSpec{
				Project: e.Spec.Project, Service: e.Spec.Service, Kind: e.Spec.Kind, Branch: e.Spec.Branch,
				Host: e.Spec.Host, AdditionalHosts: e.Spec.AdditionalHosts, DomainRoutes: e.Spec.DomainRoutes, TLSEnabled: e.Spec.TLSEnabled,
				EnvFromSecrets: e.Spec.EnvFromSecrets, Image: img, Maintenance: maint,
			},
			Status: st,
		}
	}
	return out
}

// Summary is GET /api/projects/summary — the batched projects-dashboard
// endpoint. One item per project the caller can access (same tenancy
// filter as List, same fail-closed contract). Per-project describes ride
// the informer-cached CR lists and the metrics rollup rides the shared
// singleflight+TTL pod-metrics cache (metrics_cache.go), so the whole
// response costs roughly ONE describe + one metrics fetch per involved
// namespace — not 2N HTTP round-trips from the browser.
func (h *ProjectsHandler) Summary(w http.ResponseWriter, r *http.Request) {
	// Bigger budget than the single-project 5s projectCtx: the loop
	// below touches every accessible project. Describes are cache-served
	// so this is generous, not load-bearing.
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	all, err := h.Svc.List(ctx)
	if err != nil {
		h.fail(w, "projects summary", err)
		return
	}
	visible, ok := h.filterProjectsForCaller(ctx, w, all)
	if !ok {
		return
	}
	// Only a card that has to be built needs the metrics.
	podMetrics := sync.OnceValue(func() func(ns string) ([]unstructured.Unstructured, bool) {
		return h.summaryPodMetrics(context.WithoutCancel(ctx), visible)
	})
	lookup := func(ns string) ([]unstructured.Unstructured, bool) { return podMetrics()(ns) }
	failedBuilds := sync.OnceValue(func() map[string][]db.BuildRecord { return h.failedProductionBuilds(context.WithoutCancel(ctx)) })
	cards := make([]summaryCard, len(visible))
	// Bounded fan-out: a card is a cache-served describe. Serial, a few
	// hundred projects ran past the 15s budget.
	sem := make(chan struct{}, summaryWorkers)
	var wg sync.WaitGroup
	for i := range visible {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer func() { <-sem; wg.Done() }()
			p := &visible[i]
			cards[i] = h.summaries.card(ctx, p.Name, summaryStamp(h.Kube, h.Namespace, p), func(ctx context.Context) (projectSummaryItem, bool) {
				return h.summaryItem(projects.WithPodMetrics(ctx, lookup), p, lookup, failedBuilds)
			})
		}(i)
	}
	wg.Wait()
	h.summaries.write(w, r, cards)
}

// summaryWorkers bounds the Summary fan-out.
const summaryWorkers = 8

func (h *ProjectsHandler) summaryItem(ctx context.Context, proj *kube.KusoProject, podMetrics func(ns string) ([]unstructured.Unstructured, bool), failedBuilds func() map[string][]db.BuildRecord) (item projectSummaryItem, whole bool) {
	name := proj.Name
	// The project comes from this request's own List (decoded copies, one
	// per worker), so describe skips the read and may redact it in place.
	d, derr := h.Svc.DescribeProject(ctx, proj)
	if derr != nil || d == nil {
		// Best-effort per card: one broken project must not blank the
		// whole dashboard. The card renders name-only (same as a
		// failed per-card describe today); the miss is logged so it
		// doesn't hide.
		h.Logger.Warn("projects summary: describe failed; card degraded",
			"project", name, "err", derr)
		p := *proj
		redactProjectRepoIfNeeded(ctx, h.DB, &p)
		return projectSummaryItem{
			Project: &p,
			Metrics: projectMetricsResponse{Project: name},
		}, false
	}
	describeNotInBin(d)
	// Managed-secret keys join the env-var names the palette searches.
	// Values are never serialized here, so there is nothing to mask;
	// repo URLs still lose their credentials.
	enrichServicesWithManagedSecretKeys(ctx, h.Svc, name, d.Services)
	redactProjectRepoIfNeeded(ctx, h.DB, d.Project)
	redactServicesRepoIfNeeded(ctx, h.DB, name, d.Services)
	ns := proj.Spec.Namespace
	if ns == "" {
		ns = h.Namespace
	}
	addons := h.summaryAddons(ctx, name)
	services := toSummaryServices(d.Services)
	h.stampFailedBuilds(ctx, name, ns, services, d.Environments, failedBuilds()[name])
	return projectSummaryItem{
		Project:      d.Project,
		Services:     services,
		Environments: toSummaryEnvironments(d.Environments),
		Addons:       addons,
		Metrics:      h.summaryMetrics(ctx, name, ns, d.Environments, podMetrics),
	}, addons != nil || h.Addons == nil
}

// failedProductionBuilds groups the newest failed build of every service's
// branch by project, in one query for the whole fleet. Previews, builds for
// another environment and dependency checks don't deploy to production.
func (h *ProjectsHandler) failedProductionBuilds(ctx context.Context) map[string][]db.BuildRecord {
	if h.DB == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	recs, _, err := h.DB.ListLatestUnsucceededBuilds(ctx, time.Now().Add(-buildLookBack))
	if err != nil {
		h.Logger.Warn("projects summary: list failed builds", "err", err)
		return nil
	}
	out := map[string][]db.BuildRecord{}
	for _, r := range recs {
		if r.Status != "failed" && r.Status != "release-failed" {
			continue
		}
		if r.PreviewEnv != "" || (r.TargetEnv != "" && r.TargetEnv != "production") || (r.BuildCheck != nil && *r.BuildCheck) {
			continue
		}
		out[r.Project] = append(out[r.Project], r)
	}
	return out
}

// stampFailedBuilds sets FailedBuild on each service whose production branch's
// newest build failed. A build is archived only when it ends, so one still
// running is looked up in the cluster.
func (h *ProjectsHandler) stampFailedBuilds(ctx context.Context, project, ns string, services []summaryService, envs []kube.KusoEnvironment, failed []db.BuildRecord) {
	if len(failed) == 0 {
		return
	}
	var running []kube.KusoBuild
	if h.Kube != nil {
		var err error
		if running, err = h.Kube.ListKusoBuildsFiltered(ctx, ns, kube.LabelProject+"="+project+","+builds.LabelBuildState+"!=done", nil); err != nil {
			h.Logger.Warn("projects summary: list builds", "project", project, "err", err)
		}
	}
	short := func(s string) string { return strings.TrimPrefix(s, project+"-") }
	for _, e := range envs {
		if e.Labels[kube.LabelEnv] != "production" {
			continue
		}
		i := slices.IndexFunc(services, func(s summaryService) bool { return s.Metadata.Name == e.Spec.Service })
		j := slices.IndexFunc(failed, func(r db.BuildRecord) bool {
			return short(r.Service) == short(e.Spec.Service) && r.Branch == e.Spec.Branch
		})
		if i < 0 || j < 0 {
			continue
		}
		rec := failed[j]
		if slices.ContainsFunc(running, func(b kube.KusoBuild) bool {
			target := b.Annotations[builds.AnnTargetEnv]
			return b.Name != rec.BuildName && short(b.Spec.Service) == short(rec.Service) && b.Spec.Branch == rec.Branch &&
				(target == "" || target == "production")
		}) {
			continue
		}
		services[i].FailedBuild = &summaryBuild{ID: rec.BuildName, Branch: rec.Branch, Status: rec.Status}
	}
}

// summaryPodMetrics returns a per-namespace pod-metrics lookup for one
// summary call. Projects default to their own namespace, so with more
// than one namespace a single cluster-wide LIST (cached like the
// per-namespace one) replaces one aggregated-API LIST per project.
func (h *ProjectsHandler) summaryPodMetrics(ctx context.Context, projects []kube.KusoProject) func(ns string) ([]unstructured.Unstructured, bool) {
	nss := map[string]struct{}{}
	for i := range projects {
		ns := projects[i].Spec.Namespace
		if ns == "" {
			ns = h.Namespace
		}
		nss[ns] = struct{}{}
	}
	if len(nss) <= 1 {
		for ns := range nss {
			items, ok := listPodMetricsCached(ctx, h.Kube, ns)
			return func(string) ([]unstructured.Unstructured, bool) { return items, ok }
		}
		return func(string) ([]unstructured.Unstructured, bool) { return nil, false }
	}
	all, ok := listPodMetricsCached(ctx, h.Kube, metav1.NamespaceAll)
	byNS := map[string][]unstructured.Unstructured{}
	for i := range all {
		byNS[all[i].GetNamespace()] = append(byNS[all[i].GetNamespace()], all[i])
	}
	return func(ns string) ([]unstructured.Unstructured, bool) {
		return byNS[ns], ok
	}
}

// summaryMetrics computes the per-project CPU/mem rollup for the summary
// endpoint from the envs the describe already fetched — same semantics
// as KubernetesHandler.ProjectMetrics (production env-group only, so
// previews coming and going don't jitter the card numbers) and the same
// cached namespace-wide pod-metrics fetch, so a dashboard poll costs one
// upstream metrics-server query per namespace, not one per project.
func (h *ProjectsHandler) summaryMetrics(ctx context.Context, project, ns string, envs []kube.KusoEnvironment, podMetrics func(ns string) ([]unstructured.Unstructured, bool)) projectMetricsResponse {
	out := projectMetricsResponse{Project: project}
	// Scope to the PRODUCTION env-GROUP via the env label. spec.kind=
	// "production" is also set on staging clones, so keying on it would
	// inflate the prod card with clone metrics (mirrors ProjectMetrics).
	prod := make(map[string]struct{})
	for i := range envs {
		if envs[i].Labels[kube.LabelEnv] == "production" {
			prod[envs[i].Name] = struct{}{}
		}
	}
	out.Envs = len(prod)
	if len(prod) == 0 || h.Kube == nil {
		return out
	}
	items, ok := podMetrics(ns)
	if !ok {
		// metrics-server missing or transient outage — zeros, the card
		// renders its "—" state. Same graceful fall-through as the
		// per-project metrics endpoint.
		return out
	}
	for i := range items {
		if _, mine := prod[podMetricsInstance(items[i])]; !mine {
			continue
		}
		if sumPodMetricsUsage(items[i], &out.CPUm, &out.MemBytes) {
			out.Pods++
		}
	}
	return out
}

// Update is PATCH /api/projects/{project}. Body is a partial spec —
// see projects.UpdateProjectRequest. Pointer fields distinguish unset
// from set-to-zero so callers can explicitly toggle previews.enabled.
func (h *ProjectsHandler) Update(w http.ResponseWriter, r *http.Request) {
	var wire apiv1.UpdateProjectRequest
	if err := decodeStrict(r.Body, &wire); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	upd := apiv1UpdateToDomain(wire)
	// configAsCode decides whether anyone with push access can rewrite
	// (or, with allowPrune, delete) project resources.
	if upd.ConfigAsCode != nil && !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleAdmin) {
		return
	}
	var updURLs []string
	var updInsts []int64
	if upd.DefaultRepo != nil {
		updURLs = append(updURLs, upd.DefaultRepo.URL)
	}
	if upd.GitHub != nil {
		updInsts = append(updInsts, upd.GitHub.InstallationID)
	}
	project := chi.URLParam(r, "project")
	if !h.requireRepoBound(ctx, w, project, updURLs, updInsts) {
		return
	}
	var before []byte
	gated := (upd.DefaultRepo != nil || upd.ClearDefaultRepo) && !callerCanReadSecrets(ctx, h.DB, project)
	if gated || h.Audit != nil {
		cur, err := h.Svc.Get(ctx, project)
		if err != nil {
			h.fail(w, "update project", err)
			return
		}
		if gated {
			if f := projects.ExecProjectFields(cur.Spec.DefaultRepo, upd); len(f) > 0 {
				refuseExecFields(w, f)
				return
			}
		}
		before, _ = json.Marshal(cur.Spec)
	}
	out, err := h.Svc.Update(ctx, project, upd)
	if err != nil {
		h.fail(w, "update project", err)
		return
	}
	if h.Audit != nil {
		after, _ := json.Marshal(out.Spec)
		if changes := specChanges(before, after); len(changes) > 0 {
			h.Audit.Log(ctx, audit.Entry{
				User:     auditUser(ctx),
				Severity: "warn",
				Action:   "project.update",
				Pipeline: project,
				Resource: "project/" + project,
				Message:  clipMessage("changed " + strings.Join(changes, "; ")),
			})
		}
	}
	redactProjectRepoIfNeeded(ctx, h.DB, out)
	writeJSON(w, http.StatusOK, out)
}

// specChanges lists what differs between two JSON-encoded specs as
// "path: old -> new", with credentials stripped from URLs.
func specChanges(before, after []byte) []string {
	var b, a map[string]any
	if json.Unmarshal(before, &b) != nil || json.Unmarshal(after, &a) != nil {
		return nil
	}
	old, cur := map[string]string{}, map[string]string{}
	flattenSpec("", b, old)
	flattenSpec("", a, cur)
	var out []string
	for k, v := range cur {
		if o, ok := old[k]; !ok {
			out = append(out, k+": (none) -> "+v)
		} else if o != v {
			out = append(out, k+": "+o+" -> "+v)
		}
	}
	for k, v := range old {
		if _, ok := cur[k]; !ok {
			out = append(out, k+": "+v+" -> (none)")
		}
	}
	slices.Sort(out)
	return out
}

func flattenSpec(prefix string, v any, out map[string]string) {
	if m, ok := v.(map[string]any); ok {
		for k, c := range m {
			if prefix != "" {
				k = prefix + "." + k
			}
			flattenSpec(k, c, out)
		}
		return
	}
	if s, ok := v.(string); ok {
		out[prefix] = kube.StripRepoURLCredentials(s)
		return
	}
	b, _ := json.Marshal(v)
	out[prefix] = string(b)
}

func clipMessage(s string) string {
	const limit = 1000
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "…"
}

func (h *ProjectsHandler) Delete(w http.ResponseWriter, r *http.Request) {
	// The fan-out (DB drops, envs, addons, builds, secrets) outlives the
	// 5s projectCtx on a big project and left it half-deleted with a 500.
	// Detached so a client disconnect doesn't abort it midway either.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), projectDeleteBudget)
	defer cancel()
	project := chi.URLParam(r, "project")
	// Admin, not editor: this is the single most destructive op in the
	// API (fans out to every service/env/addon/build/secret, and
	// ?purgeData=true takes the PVCs). Editors deploy and configure;
	// removing the whole project — data included — is an owner-level
	// decision. Project creators hold admin via the create self-grant,
	// so self-serve delete of your own project still works.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleAdmin) {
		return
	}
	// ?purgeData=true also wipes every PVC labeled with this
	// project — addons keep their PVCs on uninstall by default
	// (resource-policy: keep) so accidental project delete doesn't
	// turn into accidental data loss. Caller has to opt in
	// explicitly with ?purgeData=true; in the UI this maps to the
	// "delete data too" toggle in the confirm dialog.
	opts := projects.DeleteProjectOptions{
		PurgeData: r.URL.Query().Get("purgeData") == "true",
	}
	// A delete that left leftovers still deleted the project: fall
	// through so the DB cleanup below runs (a stale grant would re-attach
	// to a project reborn under this name) and report them as warnings.
	var warnings []string
	if moveToBin(ctx, w, r, h.Bin, h.Audit, trash.KindProject, project, "", opts.PurgeData) {
		return
	}
	if err := h.Svc.DeleteWithOptions(ctx, project, opts); err != nil {
		if !errors.Is(err, projects.ErrCleanupOrphans) {
			h.fail(w, "delete project", err)
			return
		}
		h.Logger.Warn("delete project: deleted with leftovers", "project", project, "err", err)
		warnings = append(warnings, err.Error())
	}
	// DB state scoped to the project dies with it. Grants especially:
	// a stale ProjectGrant row resurrects its holder as project-admin
	// the moment anyone recreates a project under this name (the
	// create-time self-grant makes stale rows the default, not the
	// exception). Best-effort — the kube delete already happened, so
	// log-and-continue beats failing the request. Fresh context: a
	// slow fan-out delete can eat most of the request's 5s budget,
	// and running the cleanup on the dregs would silently re-open the
	// stale-grant window on exactly the big projects where it hurts.
	if h.DB != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = PurgeProjectRows(ctx, h.DB, h.Logger, project)
	}
	if h.Audit != nil {
		// Project delete is the most destructive single op — it
		// fans out to every service, env, addon, build, and secret.
		// Critical-severity so an alert wired to high-severity audit
		// pages someone immediately.
		msg := fmt.Sprintf("deleted project %q", project)
		if opts.PurgeData {
			msg += " with its data"
		}
		if len(warnings) > 0 {
			msg += "; left behind: " + strings.Join(warnings, "; ")
		}
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "critical",
			Action:   "project.delete",
			Pipeline: project,
			Resource: "kusoproject",
			Message:  msg,
		})
	}
	left := h.Svc.StillTearingDown(context.WithoutCancel(ctx), project)
	if len(left) > 0 {
		warnings = append(warnings, fmt.Sprintf("still running until kuso-operator has removed it: %s. If that doesn't end within a minute, check that kuso-operator is up (kuso health)", strings.Join(left, ", ")))
	}
	if len(warnings) > 0 {
		writeJSON(w, http.StatusOK, map[string]any{"warnings": warnings, "pending": len(left) > 0})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PurgeProjectRows deletes what the database keeps about a deleted project.
// Best-effort: each failure is logged, and the first returned.
func PurgeProjectRows(ctx context.Context, d *db.DB, logger *slog.Logger, project string) error {
	var first error
	if n, gerr := d.RemoveProjectGrantsForProject(ctx, project); gerr != nil {
		logger.Error("delete project: removing grants failed — stale rows will re-attach to a reborn project name",
			"project", project, "err", gerr)
		first = gerr
	} else if n > 0 {
		logger.Info("delete project: removed grants", "project", project, "count", n)
	}
	if merr := d.ClearProjectNotificationMute(ctx, project); merr != nil {
		logger.Error("delete project: clearing notification mute failed — a reborn project name starts muted",
			"project", project, "err", merr)
		first = cmp.Or(first, merr)
	}
	// Alert rules, logs, error events, uptime state and build history
	// are keyed by project name too; left behind, a reborn project
	// inherits them.
	if perr := errors.Join(
		d.PurgeProjectState(ctx, project),
		d.DeleteBuildRecordsForProject(ctx, project),
		d.DeleteBuildLogsForProject(ctx, project),
	); perr != nil {
		logger.Error("delete project: purging project-scoped rows failed — a reborn project name inherits them",
			"project", project, "err", perr)
		first = cmp.Or(first, perr)
	}
	if n, terr := revokeProjectOnlyTokens(ctx, d, project); terr != nil {
		logger.Error("delete project: revoking its API tokens failed — a reborn project name would be reachable with them",
			"project", project, "err", terr)
		first = cmp.Or(first, terr)
	} else if n > 0 {
		logger.Info("delete project: revoked its API tokens", "project", project, "count", n)
	}
	return first
}

// revokeProjectOnlyTokens revokes the API tokens limited to project alone:
// with it gone they reach nothing, and a project made again under its name
// would match them.
func revokeProjectOnlyTokens(ctx context.Context, d *db.DB, project string) (int, error) {
	toks, err := d.ListAllTokens(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range toks {
		var s auth.TokenScope
		if t.Scope == "" || json.Unmarshal([]byte(t.Scope), &s) != nil || len(s.Projects) != 1 || s.Projects[0] != project {
			continue
		}
		if err := d.DeleteToken(ctx, t.ID); err != nil && !errors.Is(err, db.ErrNotFound) {
			return n, err
		}
		n++
	}
	return n, nil
}

func (h *ProjectsHandler) ListServices(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleViewer) {
		return
	}
	project := chi.URLParam(r, "project")
	out, err := h.Svc.ListServices(ctx, project)
	if err != nil {
		h.fail(w, "list services", err)
		return
	}
	out = notInBin(out)
	enrichServicesWithManagedSecretKeys(ctx, h.Svc, project, out)
	maskServicesEnvIfNeeded(ctx, h.DB, project, out)
	redactServicesRepoIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

func (h *ProjectsHandler) AddService(w http.ResponseWriter, r *http.Request) {
	var wire apiv1.CreateServiceRequest
	if err := decodeStrict(r.Body, &wire); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := structuralCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project := chi.URLParam(r, "project")
	addReq := apiv1CreateServiceToDomain(wire)
	var addURLs []string
	var addInsts []int64
	if addReq.Repo != nil {
		addURLs = append(addURLs, addReq.Repo.URL)
	}
	if addReq.GitHub != nil {
		addInsts = append(addInsts, addReq.GitHub.InstallationID)
	}
	if !h.requireRepoBound(ctx, w, project, addURLs, addInsts) {
		return
	}
	if !callerCanReadSecrets(ctx, h.DB, project) {
		proj, err := h.Svc.Get(ctx, project)
		if err != nil {
			h.fail(w, "add service", err)
			return
		}
		if f := projects.ExecCreateFields(addReq, proj.Spec.DefaultRepo); len(f) > 0 {
			refuseExecFields(w, f)
			return
		}
	}
	if h.refuseMissingImage(ctx, w, r, project, addReq.Name, addReq.Image) {
		return
	}
	out, err := h.Svc.AddService(ctx, project, addReq)
	if err != nil {
		err = binHolds(ctx, h.Bin, err, projects.ErrConflict, trash.KindService, project, isName(addReq.Name))
		h.fail(w, "add service", err)
		return
	}
	if out != nil {
		short := shortServiceName(project, out.Name)
		h.Svc.EnrichServiceWithManagedSecretKeys(ctx, project, short, out)
		if h.Audit != nil {
			h.Audit.Log(ctx, audit.Entry{
				User:     auditUser(ctx),
				Severity: "info",
				Action:   "service.create",
				Pipeline: project,
				App:      short,
				Resource: "kusoservice",
				Message:  fmt.Sprintf("created service %q in project %q", short, project),
			})
		}
	}
	firstBuild := h.triggerFirstBuild(ctx, project, out, wire.SkipFirstBuild)
	maskServiceEnvIfNeeded(ctx, h.DB, project, out)
	redactServiceRepoIfNeeded(ctx, h.DB, project, out)
	// Additive envelope: same KusoService fields as before, plus an
	// optional firstBuild block so the caller learns whether the
	// auto-triggered first build actually started (previously the
	// failure was server-log-only and the 201 carried no signal).
	if out == nil {
		// Preserve the pre-envelope "null" body for a nil service.
		writeJSON(w, http.StatusCreated, out)
		return
	}
	writeJSON(w, http.StatusCreated, createServiceResponse{
		KusoService: out,
		FirstBuild:  firstBuild,
	})
}

// createServiceResponse embeds the created service (inlined in JSON —
// wire-compatible with the pre-envelope response) and adds the
// optional first-build outcome. firstBuild is absent entirely when
// there was nothing to build (image/worker runtime, no repo).
type createServiceResponse struct {
	*kube.KusoService
	FirstBuild *firstBuildResult `json:"firstBuild,omitempty"`
}

type firstBuildResult struct {
	Triggered bool `json:"triggered"`
	// Skipped is true when the caller asked for no first build
	// (skipFirstBuild); clients must not start one on its behalf.
	Skipped bool   `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
}

// triggerFirstBuild kicks the initial build for a newly created
// repo-backed service so it actually deploys instead of sitting at 0/0
// until the next git push. See ProjectsHandler.FirstBuildTrigger.
//
// Skipped for runtimes with nothing to build:
//   - "image" deploys a pre-built tag straight from a registry.
//   - "worker" reuses its fromService sibling's image and has no repo
//     of its own (builds.Create rejects it outright).
//
// Also skipped when the service has no repo at all, which is the
// same "nothing to build from" condition expressed on the CR, and when
// the caller sent skipFirstBuild (reported as Skipped so clients know
// not to start one themselves).
//
// Best-effort by design: the service is already created and the 201 has
// to reflect that. A build that fails to start is logged AND surfaced
// on the create response's firstBuild field — the user can retry with
// `kuso build trigger`. Returns nil when there was nothing to build.
func (h *ProjectsHandler) triggerFirstBuild(ctx context.Context, project string, svc *kube.KusoService, skip bool) *firstBuildResult {
	if svc == nil {
		return nil
	}
	switch svc.Spec.Runtime {
	case "image", "worker":
		return nil
	}
	if svc.Spec.Repo == nil || svc.Spec.Repo.URL == "" {
		return nil
	}
	if skip {
		return &firstBuildResult{Skipped: true}
	}
	if h.FirstBuildTrigger == nil {
		return nil
	}
	branch := svc.Spec.Repo.DefaultBranch
	short := shortServiceName(project, svc.Name)
	if err := h.FirstBuildTrigger.CreateForService(ctx, project, short, branch); err != nil {
		if h.Logger != nil {
			h.Logger.Warn("first build for new service did not start (service was created; retry with `kuso build trigger`)",
				"project", project, "service", short, "branch", branch, "err", err)
		}
		return &firstBuildResult{Triggered: false, Error: err.Error()}
	}
	return &firstBuildResult{Triggered: true}
}

func (h *ProjectsHandler) GetService(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	service := chi.URLParam(r, "service")
	out, err := h.Svc.GetService(ctx, project, service)
	if err != nil {
		h.fail(w, "get service", err)
		return
	}
	// Surface managed-secret keys (name-only) BEFORE masking so orphaned
	// secret keys list as first-class env vars in the editor.
	h.Svc.EnrichServiceWithManagedSecretKeys(ctx, project, service, out)
	// The service spec carries env-var VALUES. Mask them for any caller
	// who can't read secrets (editor/viewer) — admin only sees the real
	// values. Mutates the returned CR copy in place; GetService returns a
	// fresh decode per call so this doesn't poison a cache.
	maskServiceEnvIfNeeded(ctx, h.DB, project, out)
	redactServiceRepoIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

// Apply ingests a kuso.yml body (POST /api/projects/{p}/apply), diffs
// it against the live project, and applies the resulting plan. With
// ?dryRun=1 we just return the plan without touching kube. The
// project URL param must match the YAML's `project:` field — we
// refuse cross-project applies so an accidental wrong-repo push
// can't wipe out another project.
func (h *ProjectsHandler) Apply(w http.ResponseWriter, r *http.Request) {
	if h.Reconciler == nil {
		writeErr(w, http.StatusServiceUnavailable, "config-as-code disabled (kube unavailable)")
		return
	}
	// 1 MiB hard cap. io.LimitReader honours r.Context() so a slow-
	// loris client can't camp on a goroutine for the full ReadTimeout
	// — the read unwinds the moment the context fires.
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read body")
		return
	}
	if len(body) >= 1<<20 {
		writeErr(w, http.StatusRequestEntityTooLarge, "kuso.yml too large (>1MiB)")
		return
	}
	f, err := spec.Parse(body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if f.Project != chi.URLParam(r, "project") {
		writeErr(w, http.StatusBadRequest, "project name in YAML doesn't match URL")
		return
	}
	// Long enough to create environments, which copies every service and
	// addon of the project.
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	applyURLs := make([]string, 0, len(f.Services))
	for _, s := range f.Services {
		applyURLs = append(applyURLs, s.Repo)
	}
	if !h.requireRepoBound(ctx, w, f.Project, applyURLs, nil) {
		return
	}

	proj, perr := h.Kube.GetKusoProject(ctx, h.Namespace, f.Project)
	if apierrors.IsNotFound(perr) {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("project %q does not exist; create it first: kuso project create %s", f.Project, f.Project))
		return
	}
	if perr == nil && proj != nil {
		f.DefaultRepo = proj.Spec.DefaultRepo
	}
	plan, err := h.Reconciler.Plan(ctx, h.Kube, spec.ExecNamespace(ctx, h.Kube, h.Namespace, f.Project), f)
	if err != nil {
		h.Logger.Error("apply: plan", "err", err)
		writeErr(w, http.StatusInternalServerError, "plan failed")
		return
	}
	if err := h.Reconciler.MarkRetained(ctx, plan, f.Project); err != nil {
		h.Logger.Warn("apply: kept addon data not checked", "project", f.Project, "err", err)
	}
	plan.Cost = h.planCost(ctx, spec.ExecNamespace(ctx, h.Kube, h.Namespace, f.Project), f, plan)
	if r.URL.Query().Get("dryRun") == "1" {
		writeJSON(w, http.StatusOK, plan)
		return
	}
	adopt := r.URL.Query().Get("adoptData") == "1"
	// Same bar as the reattach route: it exposes old data again.
	if adopt && len(plan.AddonsRetained) > 0 && !requireProjectAccess(ctx, w, h.DB, f.Project, db.ProjectRoleAdmin) {
		return
	}
	listed := func(changes []spec.ExecChange) string {
		parts := make([]string, 0, len(changes))
		for _, c := range changes {
			parts = append(parts, c.Resource+" ("+strings.Join(c.Fields, ", ")+")")
		}
		return strings.Join(parts, "; ")
	}
	if len(plan.AdminChanges) > 0 && !isInstanceAdmin(ctx) {
		writeErr(w, http.StatusForbidden, "forbidden: this kuso.yml changes "+listed(plan.AdminChanges)+", which needs an instance admin")
		return
	}
	if len(plan.ExecChanges) > 0 && !callerCanReadSecrets(ctx, h.DB, f.Project) {
		writeErr(w, http.StatusForbidden, "forbidden: this kuso.yml changes "+listed(plan.ExecChanges)+
			", which runs code with the service's secrets and requires the project admin role")
		return
	}
	// Log the plan before executing — if the 30s context fires
	// mid-apply, the post-apply log line never runs and we'd lose all
	// trace of what was attempted.
	h.Logger.Info("apply: planned", "project", f.Project, "plan", plan.Summary())
	// ?rotateSecrets=1 forces generated secrets to be re-minted (the
	// deliberate escape hatch); the default is generate-once.
	opts := spec.ApplyOpts{
		RotateSecrets:   r.URL.Query().Get("rotateSecrets") == "1",
		AdoptData:       adopt,
		InstanceAdmin:   isInstanceAdmin(ctx),
		WithholdSecrets: !callerCanReadSecrets(ctx, h.DB, f.Project),
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "project.apply",
			Pipeline: f.Project,
			Resource: "project/" + f.Project,
			Message:  clipMessage("applied kuso.yaml: " + plan.Summary()),
		})
	}
	if adopt {
		plan.DropRetainedWarnings()
	}
	res, err := h.Reconciler.Apply(ctx, plan, f, opts)
	if err != nil {
		h.Logger.Error("apply: execute", "err", err)
		writeErr(w, http.StatusInternalServerError, "apply failed")
		return
	}
	h.Logger.Info("apply", "project", f.Project, "plan", plan.Summary(), "errs", len(res.Errors))
	writeJSON(w, http.StatusOK, res)
}

// maskSpecEnv replaces the literal values of an exported env block.
func maskSpecEnv(env map[string]spec.EnvValue) {
	for k, ev := range env {
		if ev.Generate != "" {
			continue // a generator directive, not a value
		}
		// Skip ONLY a valid, fully-closed ${{ name.KEY }} reference —
		// that's a pointer, not a secret value. A literal that merely
		// STARTS with "${{" but isn't a closed ref (e.g. "${{ oops")
		// is a real value stored verbatim and MUST be masked; a bare
		// HasPrefix("${{") check would leak it. ParseVarRef returns
		// ok=true only for the closed pure-ref form.
		if _, isRef, _ := projects.ParseVarRef(strings.TrimSpace(ev.Value)); isRef {
			continue
		}
		if ev.Value != "" {
			ev.Value = envMaskSentinel
			env[k] = ev
		}
	}
}

// Spec returns the project's current state as a kuso.yaml document.
// GET /api/projects/{project}/spec
func (h *ProjectsHandler) Spec(w http.ResponseWriter, r *http.Request) {
	if h.Reconciler == nil {
		writeErr(w, http.StatusServiceUnavailable, "config-as-code disabled (kube unavailable)")
		return
	}
	project := chi.URLParam(r, "project")
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	f, err := spec.Export(ctx, h.Kube, h.Namespace, project)
	if err != nil {
		h.Logger.Error("spec export", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "export failed")
		return
	}
	// Mask literal env VALUES for callers who can't read secrets — the
	// same gate GetService/GetEnv enforce. Without this, the config-export
	// endpoint is a plaintext-secret read for any viewer, bypassing the
	// mask everywhere else. ${{ }} varrefs and {generate:} directives are
	// references, not values, so they stay verbatim (they leak nothing).
	if f != nil && !callerCanReadSecrets(ctx, h.DB, project) {
		for si := range f.Services {
			// Repo URLs can embed deploy-token credentials — same
			// admin-only disclosure as env values.
			f.Services[si].Repo = kube.StripRepoURLCredentials(f.Services[si].Repo)
			maskSpecEnv(f.Services[si].Env)
			projects.MaskBuildArgs(f.Services[si].BuildArgs)
			if list := f.Services[si].Crons; list != nil {
				for i := range *list {
					(*list)[i].Command = redact.Argv((*list)[i].Command)
				}
			}
			if files := f.Services[si].Files; files != nil {
				for i := range *files {
					if (*files)[i].Content != "" {
						(*files)[i].Content = envMaskSentinel
					}
				}
			}
		}
		for i := range f.Crons {
			f.Crons[i].Command = redact.Argv(f.Crons[i].Command)
			f.Crons[i].URL = redact.URL(f.Crons[i].URL)
			if f.Crons[i].OnFailure != nil {
				f.Crons[i].OnFailure.WebhookURL = envMaskSentinel
			}
		}
		for _, e := range f.Environments {
			for _, s := range e.Services {
				maskSpecEnv(s.Env)
			}
		}
	}
	out, err := yaml.Marshal(f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "marshal failed")
		return
	}
	w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(f.NotCarriedComment()))
	_, _ = w.Write(out)
}

// PatchService accepts a partial KusoService.spec update. Body shape
// matches projects.PatchServiceRequest — every field is optional.
func (h *ProjectsHandler) PatchService(w http.ResponseWriter, r *http.Request) {
	var req projects.PatchServiceRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	if !requireEnvScope(ctx, w, project, serviceTargets(h.Kube, h.Namespace, project, service)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if refuseConfinedPatch(ctx, w, project, &req) {
		return
	}
	if req.Repo != nil && !h.requireRepoBound(ctx, w, project, []string{req.Repo.URL}, []int64{req.Repo.InstallationID}) {
		return
	}
	if !mayExec(ctx, h.DB, project) {
		cur, err := h.Svc.GetService(ctx, project, service)
		if err != nil {
			h.fail(w, "patch service", err)
			return
		}
		proj, err := h.Svc.Get(ctx, project)
		if err != nil {
			h.fail(w, "patch service", err)
			return
		}
		f := append(projects.ExecPatchFields(&cur.Spec, proj.Spec.DefaultRepo, req), projects.VolumeExecFields(ctx, h.Kube, cur, req.Volumes)...)
		if len(f) > 0 {
			refuseExecFields(w, f)
			return
		}
	}
	if h.refuseMissingImage(ctx, w, r, project, service, req.Image) {
		return
	}
	out, err := h.Svc.PatchService(ctx, project, service, req)
	if err != nil {
		h.fail(w, "patch service", err)
		return
	}
	if req.SecurityContext != nil && h.Audit != nil {
		// Capabilities and the user namespace decide how much of the host
		// a container's root can touch.
		sc, _ := json.Marshal(req.SecurityContext)
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "service.securityContext",
			Pipeline: project,
			App:      service,
			Resource: "kusoservice",
			Message:  fmt.Sprintf("set securityContext on %s/%s to %s", project, service, sc),
		})
	}
	h.Svc.EnrichServiceWithManagedSecretKeys(ctx, project, service, out)
	maskServiceEnvIfNeeded(ctx, h.DB, project, out)
	redactServiceRepoIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

// AddDomain appends a single domain to a service's spec.domains. Body
// is projects.AddDomainRequest. The mutation is per-service serialised
// so two concurrent adds don't race.
func (h *ProjectsHandler) AddDomain(w http.ResponseWriter, r *http.Request) {
	var wire apiv1.AddDomainRequest
	if err := decodeStrict(r.Body, &wire); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	out, err := h.Svc.AddDomain(ctx, project, service,
		projects.AddDomainRequest{Host: wire.Host, TLS: wire.TLS, TLSSecret: wire.TLSSecret, KusoDomainRules: kube.KusoDomainRules(wire.DomainRules), Replace: wire.Replace})
	if err != nil {
		h.fail(w, "add domain", err)
		return
	}
	h.Svc.EnrichServiceWithManagedSecretKeys(ctx, project, service, out)
	maskServiceEnvIfNeeded(ctx, h.DB, project, out)
	redactServiceRepoIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

// RemoveDomain drops a single host from spec.domains. ErrNotFound on
// an unknown host so an idempotent retry surfaces clearly.
func (h *ProjectsHandler) RemoveDomain(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	out, err := h.Svc.RemoveDomain(ctx,
		project,
		service,
		chi.URLParam(r, "host"))
	if err != nil {
		h.fail(w, "remove domain", err)
		return
	}
	h.Svc.EnrichServiceWithManagedSecretKeys(ctx, project, service, out)
	maskServiceEnvIfNeeded(ctx, h.DB, project, out)
	redactServiceRepoIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

// SetEnvVar adds or overwrites a single env var by name. Body is
// apiv1.SetEnvVarRequest — exactly one of `value` / `secretRef`.
func (h *ProjectsHandler) SetEnvVar(w http.ResponseWriter, r *http.Request) {
	var wire apiv1.SetEnvVarRequest
	if err := decodeStrict(r.Body, &wire); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	if !requireEnvScope(ctx, w, project, serviceTargets(h.Kube, h.Namespace, project, service)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if refuseConfinedValue(ctx, w, project, wire.Value, wire.SecretRef != nil) {
		return
	}
	if wire.SecretValue != nil && refuseConfinedValue(ctx, w, project, *wire.SecretValue, false) {
		return
	}
	name := chi.URLParam(r, "name")
	// Mask-sentinel guard (defense in depth) — same invariant the bulk
	// SetEnv path enforces. GetEnv returns masked values ("••••••••") to
	// non-admins; a read-modify-write client that didn't strip the mask
	// would echo the sentinel back here and clobber the real value. Refuse
	// the literal sentinel rather than persist it.
	if wire.Value == envMaskSentinel || (wire.SecretValue != nil && *wire.SecretValue == envMaskSentinel) {
		writeErr(w,

			http.StatusBadRequest, fmt.Sprintf("refusing to write masked sentinel value for %q — env values are admin-only; supply a real value", name))

		return
	}
	set := projects.EnvVar{Name: name, Value: wire.Value}
	switch {
	case wire.SecretRef != nil:
		set.Value = ""
		set.ValueFrom = map[string]any{"secretKeyRef": map[string]any{"name": wire.SecretRef.Name, "key": wire.SecretRef.Key}}
	case wire.SecretValue != nil:
		set.Value = *wire.SecretValue
	}
	if h.refuseExecEnvSets(ctx, w, project, service, []projects.EnvVar{set}, wire.Auto || wire.SecretValue != nil) {
		return
	}
	if h.refuseSharedShadow(ctx, w, project, service, []string{name}, wire.Force) {
		return
	}
	// Unified "one secret primitive" write: the server decides storage.
	var out *kube.KusoService
	var err error
	if wire.Auto {
		out, err = h.Svc.SetEnvValue(ctx, project, service, name, wire.Value)
	} else {
		req := projects.SetEnvVarRequest{Value: wire.Value}
		if wire.SecretRef != nil {
			req.SecretRef = &projects.SetEnvVarSecretRefBody{Name: wire.SecretRef.Name, Key: wire.SecretRef.Key}
		}
		if wire.SecretValue != nil {
			req.SecretValue = wire.SecretValue
		}
		out, err = h.Svc.SetEnvVar(ctx, project, service, name, req)
	}
	if err != nil {
		h.fail(w, "set env var", err)
		return
	}
	// Clear any pending crash hint for this var: the user just set
	// it, so the "your last crash mentioned X" pip should disappear
	// without waiting for the next crash to confirm. Best-effort.
	if h.DB != nil {
		_ = h.DB.DeleteEnvHint(ctx, project, project+"-"+service, name)
	}
	maskServiceEnvIfNeeded(ctx, h.DB, project, out)
	redactServiceRepoIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

// ApplyServiceChanges applies a staged batch (env writes, env removals,
// one spec patch) and rolls each env once. Per-item failures come back in
// the 200 body so the client can retry just those; a request-level error
// (bad body, no access, unknown service) maps like the other handlers.
func (h *ProjectsHandler) ApplyServiceChanges(w http.ResponseWriter, r *http.Request) {
	var req projects.ServiceChangesRequest
	if err := decodeStrict(io.LimitReader(r.Body, 1<<20), &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	if !requireEnvScope(ctx, w, project, serviceTargets(h.Kube, h.Namespace, project, service)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if refuseConfinedPatch(ctx, w, project, req.Patch) {
		return
	}
	if len(req.EnvUnset) > 0 && envConfined(ctx, project) {
		// Removing one can uncover an addon's value of the same name.
		writeErr(w, http.StatusForbidden, "forbidden: access limited to environments can change variables but not remove them")
		return
	}
	for _, e := range req.EnvSet {
		if refuseConfinedValue(ctx, w, project, e.Value, false) {
			return
		}
	}
	// Same mask-sentinel guard as SetEnvVar/SetEnv.
	setNames := make([]string, 0, len(req.EnvSet))
	for _, e := range req.EnvSet {
		if e.Value == envMaskSentinel {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("refusing to write masked sentinel value for %q — supply a real value", e.Name))
			return
		}
		setNames = append(setNames, e.Name)
	}
	if h.refuseSharedShadow(ctx, w, project, service, setNames, req.Force) {
		return
	}
	if req.Patch != nil && req.Patch.Repo != nil &&
		!h.requireRepoBound(ctx, w, project, []string{req.Patch.Repo.URL}, []int64{req.Patch.Repo.InstallationID}) {
		return
	}
	if !mayExec(ctx, h.DB, project) {
		cur, err := h.Svc.GetService(ctx, project, service)
		if err != nil {
			h.fail(w, "apply service changes", err)
			return
		}
		sets := make([]projects.EnvVar, 0, len(req.EnvSet))
		for _, e := range req.EnvSet {
			sets = append(sets, projects.EnvVar{Name: e.Name, Value: e.Value})
		}
		fields := projects.ExecEnvAutoFields(&cur.Spec, sets)
		if req.Patch != nil {
			proj, err := h.Svc.Get(ctx, project)
			if err != nil {
				h.fail(w, "apply service changes", err)
				return
			}
			fields = append(projects.ExecPatchFields(&cur.Spec, proj.Spec.DefaultRepo, *req.Patch), fields...)
			fields = append(fields, projects.VolumeExecFields(ctx, h.Kube, cur, req.Patch.Volumes)...)
		}
		if len(fields) > 0 {
			refuseExecFields(w, fields)
			return
		}
	}
	if h.refuseChangedEnv(ctx, w, project, service, req) {
		return
	}
	if queryDryRun(r) {
		prev, err := h.Svc.PreviewServiceChanges(ctx, project, service, req)
		if err != nil {
			h.fail(w, "preview service changes", err)
			return
		}
		writeJSON(w, http.StatusOK, prev)
		return
	}
	res, err := h.Svc.ApplyServiceChanges(ctx, project, service, req)
	if err != nil {
		h.fail(w, "apply service changes", err)
		return
	}
	names := make([]string, 0, len(req.EnvSet)+len(req.EnvUnset))
	for _, e := range req.EnvSet {
		names = append(names, e.Name)
		if h.DB != nil {
			_ = h.DB.DeleteEnvHint(ctx, project, project+"-"+service, e.Name)
		}
	}
	names = append(names, req.EnvUnset...)
	if h.Audit != nil {
		// Names only, never values.
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "service.applyChanges",
			Pipeline: project,
			App:      service,
			Resource: "kusoservice",
			Message:  stagedAuditMessage(names, req.Patch != nil, noteForAudit(req.Message)),
		})
	}
	writeJSON(w, http.StatusOK, res)
}

// stagedAuditMessage reads "deployed FOO, BAR and settings: <note>".
func stagedAuditMessage(names []string, settings bool, note string) string {
	what := strings.Join(names, ", ")
	switch {
	case what == "":
		what = "settings"
	case settings:
		what += " and settings"
	}
	msg := "deployed " + what
	if note != "" {
		msg += ": " + note
	}
	return msg
}

// noteForAudit caps a user note so one request can't bloat the audit row.
func noteForAudit(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return string(r)
}

// UnsetEnvVar removes a single env var by name. ErrNotFound on
// unknown name.
func (h *ProjectsHandler) UnsetEnvVar(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project := chi.URLParam(r, "project")
	out, err := h.Svc.UnsetEnvVar(ctx,
		project,
		chi.URLParam(r, "service"),
		chi.URLParam(r, "name"))
	if err != nil {
		h.fail(w, "unset env var", err)
		return
	}
	maskServiceEnvIfNeeded(ctx, h.DB, project, out)
	redactServiceRepoIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

func (h *ProjectsHandler) DeleteService(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := structuralCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if moveToBin(ctx, w, r, h.Bin, h.Audit, trash.KindService, project, service, false) {
		return
	}
	if err := h.Svc.DeleteService(ctx, project, service); err != nil {
		h.fail(w, "delete service", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "service.delete",
			Pipeline: project,
			App:      service,
			Resource: "kusoservice",
			Message:  fmt.Sprintf("deleted service %q in project %q", service, project),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// RenameService takes a {newName} body and clones the service +
// envs under the new name, then deletes the old. Returns the new
// service spec on success so the client can update its URL state.
func (h *ProjectsHandler) RenameService(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NewName string `json:"newName"`
	}
	if err := decodeStrict(r.Body, &req); err != nil || req.NewName == "" {
		writeErr(w, http.StatusBadRequest, badBody(err, "newName required"))
		return
	}
	// Rename can take a few seconds (helm-operator reconciles two
	// helm releases — the new one + the old uninstall) so we give
	// it a longer budget than projectCtx default.
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project := chi.URLParam(r, "project")
	out, err := h.Svc.RenameService(ctx,
		project,
		chi.URLParam(r, "service"),
		req.NewName,
	)
	if err != nil {
		h.fail(w, "rename service", err)
		return
	}
	if out != nil {
		h.Svc.EnrichServiceWithManagedSecretKeys(ctx, project, shortServiceName(project, out.Name), out)
	}
	maskServiceEnvIfNeeded(ctx, h.DB, project, out)
	redactServiceRepoIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

func (h *ProjectsHandler) GetEnv(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	envParam := r.URL.Query().Get("env")
	targets := serviceTargets(h.Kube, h.Namespace, project, chi.URLParam(r, "service"))
	if envParam != "" {
		targets = serviceEnvTarget(h.Kube, h.Namespace, project, chi.URLParam(r, "service"), envParam)
	}
	if !requireEnvScope(ctx, w, project, targets) {
		return
	}
	// Editor-or-above may LIST env vars (they need the key names to set
	// values), but only admin may see the VALUES — editors get masked
	// values. requireProjectAccess admits viewer too; we still mask for
	// any non-admin, so viewer sees masked values as well.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	canReadSecrets := callerCanReadSecrets(ctx, h.DB, project)
	if envConfined(ctx, project) && (envParam == "" || r.URL.Query().Get("view") == "effective") {
		// The list holds values every environment shares: names only.
		canReadSecrets = false
	}
	// ?reveal=true resolves EVERY value to plaintext (managed secrets +
	// addon/shared secretKeyRefs), the admin-only "view" path. It is gated
	// on secrets:read — a non-admin asking to reveal still gets masked
	// values (the request is honored only for those allowed to see them).
	reveal := r.URL.Query().Get("reveal") == "true" && canReadSecrets
	var out []projects.EnvVar
	var err error
	copyOf := ""
	// ?env=<name> returns that ONE environment's overrides (what
	// `kuso env set --env` writes) instead of the service-level list. These
	// were previously unreadable anywhere, so an override could pin a value
	// on production that no view showed.
	// &view=effective is the service's whole list as that environment
	// reads it.
	if envName := r.URL.Query().Get("env"); envName != "" && r.URL.Query().Get("view") == "effective" {
		out, err = h.Svc.GetEnvForEnv(ctx, project, chi.URLParam(r, "service"), envName, reveal)
	} else if envName != "" {
		svc, envName := envGroupTarget(ctx, h.Kube, h.Namespace, project, chi.URLParam(r, "service"), envName)
		out, err = h.Svc.GetEnvScoped(ctx, project, svc, envName, reveal)
		for i := range out {
			out[i].EnvOnly = true
		}
		// An env group's copy of the service runs only that environment,
		// so its own list is what the environment runs with.
		if err == nil && h.isEnvGroupCopy(ctx, project, svc) {
			get := h.Svc.GetEnv
			if reveal {
				get = h.Svc.GetEnvRevealed
			}
			var base []projects.EnvVar
			if base, err = get(ctx, project, svc); err == nil {
				if envConfined(ctx, project) {
					base = maskCopiedFromProduction(base, h.Svc.ProductionCopiedKeys(ctx, project, svc))
				}
				out = withOverrides(base, out)
				copyOf = svc
			}
		}
	} else if reveal {
		out, err = h.Svc.GetEnvRevealed(ctx, project, chi.URLParam(r, "service"))
	} else {
		out, err = h.Svc.GetEnv(ctx, project, chi.URLParam(r, "service"))
	}
	if err != nil {
		h.fail(w, "get env", err)
		return
	}
	out = h.maskEnvFor(ctx, project, canReadSecrets, out)
	masked := !canReadSecrets
	resp := map[string]any{"envVars": out, "masked": masked, "revealed": reveal}
	if copyOf != "" {
		resp["envService"] = copyOf
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *ProjectsHandler) maskEnvFor(ctx context.Context, project string, canReadSecrets bool, vars []projects.EnvVar) []projects.EnvVar {
	switch {
	case canReadSecrets:
		return vars
	case !envConfined(ctx, project) && readTokenOfSecretReader(ctx, h.DB, project):
		return maskSecretValues(vars)
	default:
		return maskEnvValues(vars)
	}
}

// refuseChangedEnv answers 409 when a variable differs from what the caller
// says it saw (EnvSeen). It compares with the caller's own read, so it
// tells them nothing about a value they may not see.
func (h *ProjectsHandler) refuseChangedEnv(ctx context.Context, w http.ResponseWriter, project, service string, req projects.ServiceChangesRequest) bool {
	if len(req.EnvSeen) == 0 {
		return false
	}
	canRead := callerCanReadSecrets(ctx, h.DB, project) && !envConfined(ctx, project)
	get := h.Svc.GetEnv
	if canRead {
		get = h.Svc.GetEnvRevealed
	}
	vars, err := get(ctx, project, service)
	if err != nil {
		h.fail(w, "apply service changes", err)
		return true
	}
	changed := req.EnvChangedSince(h.maskEnvFor(ctx, project, canRead, vars))
	if len(changed) == 0 {
		return false
	}
	writeErrExtra(w, http.StatusConflict,
		strings.Join(changed, ", ")+" changed since you reviewed it, so nothing was applied. Check the current value and deploy again.",
		"env_changed", map[string]any{"names": changed})
	return true
}

func (h *ProjectsHandler) isEnvGroupCopy(ctx context.Context, project, service string) bool {
	svc, err := h.Svc.GetService(ctx, project, service)
	if err != nil {
		return false
	}
	g := svc.Labels[kube.LabelEnv]
	return g != "" && g != "production"
}

// maskCopiedFromProduction blanks the managed-secret values environment
// create copied from production: a caller limited to environments may
// not read production's secrets through its copy.
func maskCopiedFromProduction(vars []projects.EnvVar, copied map[string]bool) []projects.EnvVar {
	for i := range vars {
		if copied[vars[i].Name] && vars[i].Source == "managed-secret" && vars[i].Value != "" {
			vars[i].Value = envMaskSentinel
		}
	}
	return vars
}

// withOverrides is base with each override in place of its name, or added.
func withOverrides(base, overrides []projects.EnvVar) []projects.EnvVar {
	at := make(map[string]int, len(base))
	for i, e := range base {
		at[e.Name] = i
	}
	for _, o := range overrides {
		if i, ok := at[o.Name]; ok {
			base[i] = o
		} else {
			base = append(base, o)
		}
	}
	return base
}

// GetDrift returns the pending-changes summary for a service. Used
// by the overlay header to show "spec edited but not rolled out".
// Viewer-level access is enough — the response is just metadata
// about the spec (no secret values, no env values).
func (h *ProjectsHandler) GetDrift(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireEnvScope(ctx, w, chi.URLParam(r, "project"), serviceEnvTarget(h.Kube, h.Namespace, chi.URLParam(r, "project"), chi.URLParam(r, "service"), r.URL.Query().Get("env"))) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.GetDrift(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "service"), r.URL.Query().Get("env"))
	if err != nil {
		h.fail(w, "drift", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GetDetectedEnv returns env-var names kuso detected as referenced
// but possibly missing. Two sources, merged into one response:
//
//  1. Build-time scan: names surfaced from .env.example + source
//     grep by the env-detect init container on the most recent
//     build. High signal but stale until the next build.
//  2. Runtime crash hints: names extracted from the log shipper's
//     regex match on common "missing env" error messages
//     (KeyError, panic: missing X env, etc). Real-time.
//
// UI flags any name (from either source) that isn't in the saved
// env list, with a "Add" button to seed it. Returns:
//
//	{ names: ["DATABASE_URL", ...], detectedAt: "2026-...",
//	  hints: [{name, lastLine, lastSeen}, ...] }
func (h *ProjectsHandler) GetDetectedEnv(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	names, ts, err := h.Svc.GetDetectedEnv(ctx, project, service)
	if err != nil {
		h.fail(w, "get detected env", err)
		return
	}
	var hints any
	if h.DB != nil {
		// The log shipper records hints under the pod's service label,
		// which is the FQN "<project>-<service>", not the short name.
		hints, _ = h.DB.ListEnvHints(ctx, project, project+"-"+service)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"names":      names,
		"detectedAt": ts,
		"hints":      hints,
	})
}

func (h *ProjectsHandler) SetEnv(w http.ResponseWriter, r *http.Request) {
	// Clients send back rows as they read them, so this takes the whole
	// EnvVar and keeps only what a write has.
	var wire projects.SetEnvRequest
	if err := decodeStrict(r.Body, &wire); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	envVars := make([]projects.EnvVar, len(wire.EnvVars))
	for i, v := range wire.EnvVars {
		envVars[i] = projects.EnvVar{Name: v.Name, Value: v.Value, ValueFrom: v.ValueFrom}
	}
	// Mask-sentinel guard (defense in depth). GetEnv returns masked
	// values ("••••••••") to non-admins. A read-modify-write client (web
	// editor, `kuso env set`, third-party) that didn't strip the mask
	// would echo the sentinel back here and clobber the real value. We
	// refuse any literal value equal to the sentinel rather than persist
	// it — the caller must either omit the key (leave it unchanged) or
	// supply a real value. Protects every client, not just the ones we
	// patched.
	for _, v := range envVars {
		if v.Value == envMaskSentinel {
			writeErr(w,

				http.StatusBadRequest, fmt.Sprintf("refusing to write masked sentinel value for %q — env values are admin-only; omit the key to leave it unchanged or supply a real value", v.Name))

			return
		}
	}
	if h.refuseExecEnvSets(ctx, w, project, service, envVars, false) {
		return
	}
	if err := h.Svc.SetEnvWithOpts(ctx,
		project,
		service,
		envVars,
		projects.SetEnvOpts{AllowPending: wire.AllowPending, CheckRefs: true},
	); err != nil {
		h.fail(w, "set env", err)
		return
	}
	if h.Audit != nil {
		// Log the names only — never the values. An env-var write is
		// a privilege event (the user can swap DATABASE_URL or wire
		// in a webhook secret), but the value itself is sensitive
		// and shouldn't sit in the audit table.
		names := make([]string, 0, len(envVars))
		for _, v := range envVars {
			names = append(names, v.Name)
		}
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "service.setEnv",
			Pipeline: project,
			App:      service,
			Resource: "kusoservice",
			Message:  fmt.Sprintf("set %d env vars: %v (allowPending=%v)", len(names), names, wire.AllowPending),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListPods returns the running pods for a service env. The kuso CLI
// uses this to discover the pod name before shelling in via local
// kubectl. We audit-log calls with ?reason=shell so an admin can
// reconstruct who exec'd into which pod even though the actual
// kubectl exec session never touches kuso-server.
// ImageCheck is GET /api/projects/{project}/services/{service}/image-check.
// Editor-gated: it makes outbound registry requests on the caller's
// behalf, and only the deploy controls ask.
func (h *ProjectsHandler) ImageCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	q := r.URL.Query()
	ref, err := imagecheck.ParseRef(q.Get("repository"), q.Get("tag"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	svc, err := h.Svc.GetService(ctx, project, chi.URLParam(r, "service"))
	if err != nil {
		h.fail(w, "get service", err)
		return
	}
	// A credentialed pull can't be judged anonymously.
	if svc.Spec.Image != nil && svc.Spec.Image.PullSecret != "" {
		writeJSON(w, http.StatusOK, imagecheck.Result{Status: imagecheck.Unknown, Detail: "private registry: checked when the pods pull it"})
		return
	}
	writeJSON(w, http.StatusOK, h.imageChecker().Check(ctx, ref))
}

func (h *ProjectsHandler) imageChecker() *imagecheck.Checker {
	if h.ImageChecker != nil {
		return h.ImageChecker
	}
	return &imagecheck.Checker{}
}

// CrashReport is GET /api/projects/{project}/services/{service}/crash.
// {"crash": null} when no container of the env has died; "waiting" names
// a container that cannot start (image pull, config error) with the
// kubelet's full message.
func (h *ProjectsHandler) CrashReport(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, chi.URLParam(r, "service"), r.URL.Query().Get("env"))) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	podSvc, podEnv := envGroupTarget(ctx, h.Kube, h.Namespace, project, chi.URLParam(r, "service"), r.URL.Query().Get("env"))
	out, waiting, err := h.Svc.CrashReport(ctx, project, podSvc, podEnv)
	if err != nil {
		h.fail(w, "crash report", err)
		return
	}
	resp := map[string]any{"crash": out}
	if waiting != nil {
		resp["waiting"] = waiting
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *ProjectsHandler) ListPods(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, r.URL.Query().Get("env"))) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	env := r.URL.Query().Get("env")
	reason := r.URL.Query().Get("reason")
	podSvc, podEnv := envGroupTarget(ctx, h.Kube, h.Namespace, project, service, env)
	out, err := h.Svc.ListPods(ctx, project, podSvc, podEnv)
	if err != nil {
		h.fail(w, "list pods", err)
		return
	}
	if h.Audit != nil && reason == "shell" {
		// Reason=shell tells us this is the CLI's `kuso shell`
		// pod-discovery call. The exec itself runs locally on the
		// caller's machine via kubectl, so this is the closest we
		// can get to a server-side audit trail without a fully
		// proxied exec endpoint.
		podNames := make([]string, 0)
		if out != nil {
			for _, p := range out.Pods {
				podNames = append(podNames, p.Name)
			}
		}
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "service.shell",
			Pipeline: project,
			App:      service,
			Resource: "kuspod",
			Message:  fmt.Sprintf("shell session opened against env=%q pods=%v", env, podNames),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// ListPodEvents returns recent events for a service env's pods.
func (h *ProjectsHandler) ListPodEvents(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, r.URL.Query().Get("env"))) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	podSvc, podEnv := envGroupTarget(ctx, h.Kube, h.Namespace, project, service, r.URL.Query().Get("env"))
	out, err := h.Svc.ListPodEvents(ctx, project, podSvc, podEnv)
	if err != nil {
		h.fail(w, "list pod events", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *ProjectsHandler) Wake(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	// ?env= wakes that environment; omitted means production.
	project, service, env := chi.URLParam(r, "project"), chi.URLParam(r, "service"), r.URL.Query().Get("env")
	scoped, ok := scopedEnv(ctx, w, h.Kube, h.Namespace, project, service, env)
	if !ok {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if scoped != nil {
		service, env = scoped.Spec.Service, scoped.Name
	}
	if err := h.Svc.WakeServiceEnv(ctx, project, service, env); err != nil {
		h.fail(w, "wake service", err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// Stop hard-stops a service: pins every env to 0 replicas AND stops the
// activator from waking it on traffic (unlike sleep). Editor-gated,
// audited. Idempotent.
func (h *ProjectsHandler) Stop(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.Svc.StopService(ctx, project, service); err != nil {
		h.fail(w, "stop service", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "service.stop",
			Pipeline: project,
			App:      service,
			Resource: "kusoservice",
			Message:  fmt.Sprintf("service %s/%s hard-stopped (0 replicas, no wake-on-traffic)", project, service),
		})
	}
	w.WriteHeader(http.StatusAccepted)
}

// Start clears a hard-stop: the operator scales the deployment back to
// its configured replica count and normal wake-on-traffic resumes.
// Editor-gated, audited. Idempotent.
func (h *ProjectsHandler) Start(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.Svc.StartService(ctx, project, service); err != nil {
		h.fail(w, "start service", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "service.start",
			Pipeline: project,
			App:      service,
			Resource: "kusoservice",
			Message:  fmt.Sprintf("service %s/%s started (hard-stop cleared)", project, service),
		})
	}
	w.WriteHeader(http.StatusAccepted)
}

// StopProject hard-stops every service in a project. Editor-gated,
// audited. Best-effort — a per-service failure surfaces as a 5xx naming
// the stragglers; already-applied stops stick.
func (h *ProjectsHandler) StopProject(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.Svc.StopProject(ctx, project); err != nil {
		h.fail(w, "stop project", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "project.stop",
			Pipeline: project,
			Resource: "kusoproject",
			Message:  fmt.Sprintf("project %s hard-stopped (all services → 0 replicas)", project),
		})
	}
	w.WriteHeader(http.StatusAccepted)
}

// StartProject clears the hard-stop on every service in a project.
// Editor-gated, audited.
func (h *ProjectsHandler) StartProject(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.Svc.StartProject(ctx, project); err != nil {
		h.fail(w, "start project", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "project.start",
			Pipeline: project,
			Resource: "kusoproject",
			Message:  fmt.Sprintf("project %s started (all services)", project),
		})
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h *ProjectsHandler) ListEnvironments(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleViewer) {
		return
	}
	project := chi.URLParam(r, "project")
	out, err := h.Svc.ListEnvironments(ctx, project)
	if err != nil {
		h.fail(w, "list envs", err)
		return
	}
	out = notInBin(out)
	enrichEnvsWithManagedSecretKeys(ctx, h.Svc, project, out)
	maskEnvsIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

// ListPreviews lists the project's previews and branch envs.
func (h *ProjectsHandler) ListPreviews(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.ListPreviews(ctx, project)
	if err != nil {
		h.fail(w, "list previews", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// AddEnvironment creates a custom env (e.g. staging on a branch).
// Production envs auto-create with the service; preview envs come
// from the GH PR webhook; this is the "third kind" — long-lived,
// branch-bound, with its own URL.
func (h *ProjectsHandler) AddEnvironment(w http.ResponseWriter, r *http.Request) {
	var req projects.CreateEnvRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := structuralCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	if !requireNewEnv(ctx, w, project, req.Name, req.ShareAddons) || !h.requireFreeHost(ctx, w, project, req.HostOverride) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if !callerCanReadSecrets(ctx, h.DB, project) {
		f, err := h.Svc.NewEnvExecFields(ctx, project, service, req)
		if err != nil {
			h.fail(w, "add environment", err)
			return
		}
		if slices.Contains(f, projects.ExecFieldEnvSeed) {
			writeErr(w, http.StatusForbidden, fmt.Sprintf(
				"forbidden: copying %s's data into a new environment requires the project admin role, because it can be read there without it; leave seedFrom out for an empty database", req.SeedFrom))
			return
		}
		if len(f) > 0 {
			refuseNewBranch(w, service, req.Branch)
			return
		}
	}
	out, err := h.Svc.AddEnvironment(ctx,
		project,
		service,
		req,
	)
	if err != nil {
		err = binHolds(ctx, h.Bin, err, projects.ErrConflict, trash.KindEnvironment, project, isName(project+"-"+service+"-"+req.Name))
		h.fail(w, "add environment", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "environment.create",
			Pipeline: project,
			App:      service,
			Phase:    req.Name,
			Resource: "kusoenvironment",
			Message:  fmt.Sprintf("created environment %s/%s/%s on branch %s (shares production addons: %t)", project, service, req.Name, out.Spec.Branch, req.ShareAddons),
		})
	}
	h.Svc.EnrichEnvWithManagedSecretKeys(ctx, project, out)
	maskEnvIfNeeded(ctx, h.DB, project, out)
	// The env CR plus what it inherits from production (ISO-3), so the
	// CLI and UI can say so at create time.
	writeJSON(w, http.StatusCreated, struct {
		*kube.KusoEnvironment
		Warnings []string `json:"warnings,omitempty"`
	}{out, h.Svc.NamedEnvInheritanceWarnings(ctx, project, chi.URLParam(r, "service"), req.Name)})
}

func (h *ProjectsHandler) GetEnvironment(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleViewer) {
		return
	}
	project := chi.URLParam(r, "project")
	out, err := h.Svc.GetEnvironment(ctx, project, chi.URLParam(r, "env"))
	if err != nil {
		h.fail(w, "get env", err)
		return
	}
	h.Svc.EnrichEnvWithManagedSecretKeys(ctx, project, out)
	maskEnvIfNeeded(ctx, h.DB, project, out)
	writeJSON(w, http.StatusOK, out)
}

func (h *ProjectsHandler) DeleteEnvironment(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := structuralCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project, env := chi.URLParam(r, "project"), chi.URLParam(r, "env")
	if moveToBin(ctx, w, r, h.Bin, h.Audit, trash.KindEnvironment, project, env, false) {
		return
	}
	if err := h.Svc.DeleteEnvironment(ctx, project, env); err != nil {
		h.fail(w, "delete env", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "environment.delete",
			Pipeline: project,
			Phase:    env,
			Resource: "kusoenvironment",
			Message:  fmt.Sprintf("deleted environment %s/%s", project, env),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListEnvGroups returns every env-group in the project.
func (h *ProjectsHandler) ListEnvGroups(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.ListEnvGroups(ctx, project)
	if err != nil {
		h.fail(w, "list env-groups", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// GetEnvGroup returns one env-group's summary by name.
func (h *ProjectsHandler) GetEnvGroup(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.GetEnvGroup(ctx, project, chi.URLParam(r, "name"))
	if err != nil {
		h.fail(w, "get env-group", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateEnvGroup mirrors every service + (per-policy) addon into a new
// env-group. Body: {name, addonPolicy: {<addon-short>: "fresh"|"shared"}}.
//
// 201 with the group, or 202 when copying it takes longer than the request
// waits: GET the group and follow its operation.
func (h *ProjectsHandler) CreateEnvGroup(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), envGroupWait)
	defer cancel()
	project := chi.URLParam(r, "project")
	var body projects.CreateEnvGroupRequest
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	shares := slices.Contains(slices.Collect(maps.Values(body.AddonPolicy)), projects.AddonShared)
	if !requireNewEnv(ctx, w, project, body.Name, shares) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	body.ReadSecrets = callerCanReadSecrets(ctx, h.DB, project)
	if it := heldInBin(ctx, h.Bin, trash.KindEnvGroup, project, isName(body.Name)); it != nil {
		h.fail(w, "create env-group", binHeldErr(projects.ErrConflict, it))
		return
	}
	out, err := h.Svc.CreateEnvGroup(ctx, project, body)
	pending := errors.Is(err, projects.ErrOperationPending)
	if err != nil && !pending {
		err = binHolds(ctx, h.Bin, err, projects.ErrConflict, trash.KindEnvironment, project, func(n string) bool {
			return strings.HasPrefix(n, project+"-") && strings.HasSuffix(n, "-"+body.Name)
		})
		h.fail(w, "create env-group", err)
		return
	}
	if h.Audit != nil {
		verb := "created"
		if pending {
			verb = "started creating"
		}
		h.Audit.Log(context.WithoutCancel(ctx), audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "envgroup.create",
			Pipeline: project,
			Phase:    body.Name,
			Resource: "kusoenvironment",
			Message:  fmt.Sprintf("%s env-group %s/%s", verb, project, body.Name),
		})
	}
	if pending {
		h.writePendingGroup(w, r, project, body.Name, projects.EnvGroupOpCreate)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

// envGroupWait is how long a create or delete of an env group is waited for.
// It is under the 30s some proxies give a response.
const envGroupWait = 25 * time.Second

// writePendingGroup answers 202 with the group as it is now.
func (h *ProjectsHandler) writePendingGroup(w http.ResponseWriter, r *http.Request, project, name, kind string) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	g, err := h.Svc.GetEnvGroup(ctx, project, name)
	if err != nil {
		g = &projects.EnvGroupSummary{Name: name, Project: project, Kind: "custom", Services: []string{}, Addons: []string{}, Warnings: []string{}}
	}
	if g.Operation == nil {
		g.Operation = &projects.EnvGroupOperation{Kind: kind, State: projects.OpRunning}
	}
	writeJSON(w, http.StatusAccepted, g)
}

// DeleteEnvGroup tears down a non-production env. Production is
// refused; preview teardown still goes through DeleteEnvironment.
// ?confirm=<name> required to acknowledge data loss (matches the addon
// delete pattern). 204, or 202 like CreateEnvGroup: gone when GET says 404.
func (h *ProjectsHandler) DeleteEnvGroup(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), envGroupWait)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	name := chi.URLParam(r, "name")
	if r.URL.Query().Get("confirm") != name {
		writeErr(w, http.StatusBadRequest, "env-group delete requires ?confirm=<name> to acknowledge data loss")
		return
	}
	if moveToBin(ctx, w, r, h.Bin, h.Audit, trash.KindEnvGroup, project, name, false) {
		return
	}
	err := h.Svc.DeleteEnvGroup(ctx, project, name)
	pending := errors.Is(err, projects.ErrOperationPending)
	if err != nil && !pending {
		h.fail(w, "delete env-group", err)
		return
	}
	if h.Audit != nil {
		verb := "deleted"
		if pending {
			verb = "started deleting"
		}
		h.Audit.Log(context.WithoutCancel(ctx), audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "envgroup.delete",
			Pipeline: project,
			Phase:    name,
			Resource: "kusoenvironment",
			Message:  fmt.Sprintf("%s env-group %s/%s and its environments", verb, project, name),
		})
	}
	if pending {
		h.writePendingGroup(w, r, project, name, projects.EnvGroupOpDelete)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SetEnvGroupServiceBranch updates the branch tracked by one service
// in a non-production env. Body: {branch: "<branch-name>"}.
func (h *ProjectsHandler) SetEnvGroupServiceBranch(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	var body struct {
		Branch string `json:"branch"`
	}
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	group, service := chi.URLParam(r, "name"), chi.URLParam(r, "service")
	if !callerCanReadSecrets(ctx, h.DB, project) {
		f, err := h.Svc.EnvGroupBranchExecFields(ctx, project, group, service, body.Branch)
		if err != nil {
			h.fail(w, "set env-group service branch", err)
			return
		}
		if len(f) > 0 {
			refuseNewBranch(w, service, body.Branch)
			return
		}
	}
	if err := h.Svc.SetServiceBranchInEnv(ctx,
		project,
		group,
		service,
		body.Branch,
	); err != nil {
		h.fail(w, "set env-group service branch", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "warn",
			Action:   "environment.branch",
			Pipeline: project,
			App:      service,
			Phase:    group,
			Resource: "kusoenvironment",
			Message:  fmt.Sprintf("%s/%s in env-group %s now deploys branch %s", project, service, group, body.Branch),
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// fail maps domain errors to HTTP status codes. Anything we don't
// recognise is logged and returned as 500.
func (h *ProjectsHandler) fail(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, projects.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, projects.ErrNotFound, kindFromOp(op)))
	case errors.Is(err, kube.ErrServiceRenamed):
		writeErr(w, http.StatusConflict, kube.ErrServiceRenamed.Error())
	case errors.Is(err, kube.ErrProjectDeleting):
		writeErr(w, http.StatusConflict, kube.ErrProjectDeleting.Error())
	case errors.Is(err, builds.ErrFollowersBehind):
		h.Logger.Warn("projects handler", "op", op, "err", err)
		writeErr(w, http.StatusServiceUnavailable, builds.ErrFollowersBehind.Error())
	case errors.Is(err, projects.ErrConflict):
		// Pass the wrapped message through so the UI shows
		// "env "staging" already exists" instead of bare "conflict".
		// Same pattern addons.fail uses.
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, projects.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, projects.ErrPropagationPending):
		// Saved, but some pods still run the old config. The detail names
		// env CRs and kube errors, so it stays in the log.
		h.Logger.Warn("projects handler", "op", op, "err", err)
		writeErr(w, http.StatusServiceUnavailable, projects.ErrPropagationPending.Error())
	case errors.Is(err, projects.ErrCompositeVarRef):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, projects.ErrUnknownVarRef):
		// A ref naming something we can't resolve is the caller's typo, not a
		// server fault. As a 500 the CLI printed "internal" while the message
		// naming the failed ref stayed in the server log.
		writeErr(w, http.StatusBadRequest, err.Error())
	case apierrors.IsNotFound(err):
		// An object the request named that no domain check caught. The kube
		// message names CRs, so it stays in the log.
		h.Logger.Warn("projects handler", "op", op, "err", err)
		writeErr(w, http.StatusNotFound, kindFromOp(op)+" not found")
	default:
		h.Logger.Error("projects handler", "op", op, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}

// writeJSON encodes v as JSON with the given status. Encoding errors are
// logged but not bubbled, since the response headers are already sent.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, _ = w.Write(append(stripCRServerFields(b), '\n'))
}

// stripCRServerFields drops status.deployedRelease.manifest,
// metadata.managedFields and an environment's spec.basicAuthMarker from
// any CR in an encoded response. The helm
// operator renders conn Secrets and literal env values into that
// manifest, and viewers can read every CR list. It works on the encoded
// bytes so the caller's (often informer-cached) objects stay untouched.
//
// managedFields come out by a byte splice. The CR informer already drops
// the manifest (kube.slimCR), so the full decode/re-encode below only
// runs for a response that still has one, i.e. one built from a live GET.
// That decode used to run on every CR response: 122 µs and 90 KB
// allocated per env to send 1.9 KB (SCL-6).
func stripCRServerFields(b []byte) []byte {
	b = removeJSONKey(b, "managedFields")
	// The header suffix that gets a request past an environment's password.
	b = removeJSONKey(b, "basicAuthMarker")
	if !bytes.Contains(b, []byte(`"deployedRelease"`)) || !bytes.Contains(b, []byte(`"manifest"`)) {
		return b
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return b
	}
	stripCRServerFieldsIn(doc)
	out, err := json.Marshal(doc)
	if err != nil {
		return b
	}
	return out
}

// removeJSONKey drops every `"key":<value>` member from json.Marshal
// output. In valid JSON an unescaped `"key":` can only be an object key
// (a quote inside a string is escaped, and a string value is never
// followed by a colon). Returns b unchanged when the key is absent and
// the original b on anything it can't parse, so the caller's slow path
// still sees the field.
func removeJSONKey(b []byte, key string) []byte {
	pat := []byte(`"` + key + `":`)
	if !bytes.Contains(b, pat) {
		return b
	}
	out := make([]byte, 0, len(b))
	i := 0
	for {
		j := bytes.Index(b[i:], pat)
		if j < 0 {
			return append(out, b[i:]...)
		}
		start := i + j
		end, ok := skipJSONValue(b, start+len(pat))
		if !ok {
			return b
		}
		if start-1 >= i && b[start-1] == ',' {
			out = append(out, b[i:start-1]...)
		} else {
			out = append(out, b[i:start]...)
			if end < len(b) && b[end] == ',' {
				end++
			}
		}
		i = end
	}
}

// skipJSONValue returns the index just past the JSON value starting at p.
func skipJSONValue(b []byte, p int) (int, bool) {
	if p >= len(b) {
		return 0, false
	}
	switch b[p] {
	case '"':
		return skipJSONString(b, p)
	case '{', '[':
		depth := 0
		for p < len(b) {
			switch b[p] {
			case '"':
				e, ok := skipJSONString(b, p)
				if !ok {
					return 0, false
				}
				p = e
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return p + 1, true
				}
			}
			p++
		}
		return 0, false
	default:
		for p < len(b) && b[p] != ',' && b[p] != '}' && b[p] != ']' {
			p++
		}
		return p, p <= len(b)
	}
}

func skipJSONString(b []byte, p int) (int, bool) {
	for i := p + 1; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i + 1, true
		}
	}
	return 0, false
}

func stripCRServerFieldsIn(v any) {
	switch t := v.(type) {
	case map[string]any:
		delete(t, "managedFields")
		if dr, ok := t["deployedRelease"].(map[string]any); ok {
			delete(dr, "manifest")
		}
		for _, c := range t {
			stripCRServerFieldsIn(c)
		}
	case []any:
		for _, c := range t {
			stripCRServerFieldsIn(c)
		}
	}
}
