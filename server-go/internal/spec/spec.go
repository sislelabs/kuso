// Package spec is kuso's config-as-code: a YAML schema users check
// into their repos at kuso.yaml, and an Apply that reconciles it
// against the live KusoProject + KusoService + KusoAddon + KusoCron
// CRs.
//
// Design:
//   - apiVersion: kuso/v1. The schema is full-parity — it exposes
//     every field of the underlying CRs that a user can author, not
//     a thin subset.
//   - Declarative semantics: the YAML wins. On every apply each
//     resource's spec is reset to exactly what the YAML says — an
//     omitted field resets the live CR back to its default rather
//     than leaving a stale value. Manual UI edits get overwritten on
//     the next apply.
//   - Diff-then-apply: PlanFor computes create / update / delete sets
//     so unchanged resources don't churn the operator's reconcile
//     loop; Apply executes the plan.
//   - Prune-gated deletes: deletions only run when the file sets
//     prune: true. Otherwise PlanFor moves would-be deletions into an
//     advisory WouldDelete list, and Apply defensively refuses any
//     plan that still carries deletions against a prune:false file.
//   - One Apply per project. Cross-project applies are out of scope
//     (each project has its own repo, its own kuso.yaml).
//
// File shape:
//
//	apiVersion: kuso/v1
//	project: my-product
//	baseDomain: my-product.example.com
//	prune: false
//	services:
//	  - name: api
//	    repo: https://github.com/me/api
//	    runtime: dockerfile
//	    port: 8080
//	    scale: { min: 1, max: 5, targetCPU: 70 }
//	    domains: [{ host: api.my-product.example.com, tls: true }]
//	    env:
//	      LOG_LEVEL: info
//	    volumes:
//	      - { name: data, mountPath: /var/lib/api, sizeGi: 5 }
//	addons:
//	  - { name: db, kind: postgres }
//	crons:
//	  - { name: nightly, kind: command, schedule: "0 3 * * *", image: ghcr.io/acme/jobs:1, command: [./nightly] }
package spec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"kuso/server/internal/addons"
	"kuso/server/internal/cost"
	"kuso/server/internal/crons"
	"kuso/server/internal/cronsched"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// File is the deserialised kuso.yaml. apiVersion is empty (legacy) or
// "kuso/v1". prune gates destructive apply: deletions only run when
// prune is true.
type File struct {
	APIVersion string `yaml:"apiVersion,omitempty"`
	Project    string `yaml:"project"`
	// A project setting left out keeps its live value.

	Description string `yaml:"description,omitempty"`
	BaseDomain  string `yaml:"baseDomain,omitempty"`
	// DependencyUpdates is the default for the project's services.
	DependencyUpdates *DependencyUpdatesSpec `yaml:"dependencyUpdates,omitempty"`
	// AlwaysOn keeps every service awake, whatever its own sleep says.
	AlwaysOn *bool `yaml:"alwaysOn,omitempty"`
	// IncidentMonitoring lets the incident agent look at this project.
	IncidentMonitoring *bool `yaml:"incidentMonitoring,omitempty"`
	// Placement is the default for services without one; {} is any node.
	Placement *PlacementSpec `yaml:"placement,omitempty"`
	// Quota caps what the project may use; {} goes back to kuso's defaults.
	// Only an instance admin may change it.
	Quota *ProjectQuotaSpec `yaml:"quota,omitempty"`
	// Uptime is the project-wide uptime-check opt-out. A missing block
	// leaves the live setting alone.
	Uptime *ProjectUptimeSpec `yaml:"uptime,omitempty"`
	// RequestLimits is the project default for its services' ingress
	// limits. A missing block leaves the live setting alone.
	RequestLimits *RequestLimitsSpec `yaml:"requestLimits,omitempty"`
	// Previews holds the pull request preview gates. A missing block
	// leaves the live settings alone.
	Previews *ProjectPreviewsSpec `yaml:"previews,omitempty"`
	Prune    bool                 `yaml:"prune,omitempty"`
	Services []ServiceSpec        `yaml:"services,omitempty"`
	Addons   []AddonSpec          `yaml:"addons,omitempty"`
	Crons    []CronSpec           `yaml:"crons,omitempty"`
	// Environments are the project's named environments. A missing block
	// leaves them alone, and so does an environment that isn't listed.
	Environments map[string]EnvironmentSpec `yaml:"environments,omitempty"`
	// plainHosts are the public hosts the file asks to serve without TLS,
	// which kuso doesn't do. Set by Parse.
	plainHosts map[string][]string
	// emptyEnv is a warning for each empty variable Parse left out.
	emptyEnv []string
	// DefaultRepo is the live project's default repo, set by the caller
	// before PlanFor. kuso.yaml can't declare it; the plan uses it to tell
	// a new service on the project's own repo from one that picks other
	// code (projects.ExecCreateFields).
	DefaultRepo *kube.KusoRepoRef `yaml:"-" json:"-"`
	// NotCarried lists the live settings Export left out, one line per
	// resource.
	NotCarried []string `yaml:"-" json:"-"`
}

// ServiceSpec mirrors KusoServiceSpec, flattened for human authoring.
type ServiceSpec struct {
	Name          string `yaml:"name"`
	Repo          string `yaml:"repo,omitempty"`
	Branch        string `yaml:"branch,omitempty"`
	Path          string `yaml:"path,omitempty"`
	Runtime       string `yaml:"runtime,omitempty"`
	Port          int32  `yaml:"port,omitempty"`
	Internal      bool   `yaml:"internal,omitempty"`
	PrivateEgress bool   `yaml:"privateEgress,omitempty"`
	// PlatformAPIEgress allows the service's pods to call the kuso API
	// over in-cluster DNS (for apps that orchestrate kuso).
	PlatformAPIEgress bool `yaml:"platformApiEgress,omitempty"`
	WaitForCI         bool `yaml:"waitForCI,omitempty"`
	// Uptime sets the uptime-check opt-out and path. A missing block
	// leaves the live settings alone.
	Uptime *UptimeSpec `yaml:"uptime,omitempty"`
	// Verify is the deploy check: how long to watch a new version, whether
	// to go back on a regression, and the HTTP checks it must pass. A
	// missing block leaves the live settings alone.
	Verify *VerifySpec `yaml:"verify,omitempty"`
	// RequestLimits caps the service's use of the shared ingress. A
	// missing block leaves the live limits alone; a present block is
	// written whole, omitted keys falling back to the project's.
	RequestLimits *RequestLimitsSpec  `yaml:"requestLimits,omitempty"`
	Command       []string            `yaml:"command,omitempty"`
	Domains       []DomainSpec        `yaml:"domains,omitempty"`
	Env           map[string]EnvValue `yaml:"env,omitempty"`
	Scale         *ScaleSpec          `yaml:"scale,omitempty"`
	Sleep         *SleepSpec          `yaml:"sleep,omitempty"`
	Placement     *PlacementSpec      `yaml:"placement,omitempty"`
	Volumes       []VolumeSpec        `yaml:"volumes,omitempty"`
	Static        *StaticSpec         `yaml:"static,omitempty"`
	Buildpacks    *BuildpacksSpec     `yaml:"buildpacks,omitempty"`
	Image         *ImageSpec          `yaml:"image,omitempty"`
	Release       *ReleaseSpec        `yaml:"release,omitempty"`
	// BuildArgs are passed to the image build as --build-arg KEY=VAL.
	// True build-time constants — the SAME across every environment (the
	// built artifact is identical), so use them for things compiled in,
	// not per-env values. For per-env public values use PublicEnv.
	BuildArgs map[string]string `yaml:"buildArgs,omitempty"`
	// PublicEnv names env vars inlined into the build output (e.g. Next.js
	// NEXT_PUBLIC_*) that must still vary per deploy. kuso bakes each as a
	// sentinel at build and substitutes the real value at pod start —
	// "build once, run anywhere": the image is identical across envs and
	// the per-env value comes from the service/env env + secrets.
	PublicEnv []string `yaml:"publicEnv,omitempty"`
	// SecurityContext is the opt-in escape hatch for images that need
	// specific Linux capabilities or privilege escalation (e.g.
	// setpriv-based entrypoints). Omitted = chart default (drop-ALL,
	// no escalation). Mirrors kube.KusoSecurityContext.
	SecurityContext *SecuritySpec `yaml:"securityContext,omitempty"`
	// Size names a pod-size preset (small/medium/large or an admin-defined
	// one) whose resources the service gets when it is CREATED. Ignored on
	// update — resources are edited on the live service afterwards.
	// Omitted = the instance default pod size.
	Size string `yaml:"size,omitempty"`
	// WatchPaths are repo-root globs gating push-triggered builds
	// (default: path/** when path is set). See kube.KusoServiceSpec.
	WatchPaths []string `yaml:"watchPaths,omitempty"`

	// Every field below keeps its live value when it is left out: a file
	// written before the field existed must not reset it.

	// FromService is the sibling whose image a runtime=worker service runs.
	// Set at creation.
	FromService string `yaml:"fromService,omitempty"`
	// Healthcheck is written whole; an empty path goes back to the TCP check.
	Healthcheck *HealthcheckSpec `yaml:"healthcheck,omitempty"`
	// StopGraceSeconds is how long a pod may finish its work after SIGTERM.
	// Left out = keep, 0 = the default (30).
	StopGraceSeconds *int `yaml:"stopGraceSeconds,omitempty"`
	// SnapshotBeforeDeploy backs up the service's postgres addons before its
	// release hook runs.
	SnapshotBeforeDeploy *bool `yaml:"snapshotBeforeDeploy,omitempty"`
	// Addons is the list of addons the service mounts; [] mounts none.
	Addons *[]string `yaml:"addons,omitempty"`
	// Crons run on the service's own image. Present, it is the whole list;
	// removing one needs prune.
	Crons *[]ServiceCronSpec `yaml:"crons,omitempty"`
	// Files are mounted into the container at their own path; [] mounts none.
	Files *[]FileSpec `yaml:"files,omitempty"`
	// DisplayName is the label the UI shows.
	DisplayName string `yaml:"displayName,omitempty"`
	// Dockerfile is the file to build, relative to path.
	Dockerfile string `yaml:"dockerfile,omitempty"`
	// Resources are the pods' requests and limits; {} goes back to the
	// default size.
	Resources *ResourcesSpec `yaml:"resources,omitempty"`
	// StrictBuildSecrets fails a build that would bake a secret into the
	// image.
	StrictBuildSecrets *bool `yaml:"strictBuildSecrets,omitempty"`
	// SharedEnvKeys names the project's shared secret keys the service gets;
	// [] gets none.
	SharedEnvKeys *[]string `yaml:"sharedEnvKeys,omitempty"`
	// Previews are the service's own preview settings, written whole.
	Previews *ServicePreviewsSpec `yaml:"previews,omitempty"`
	// DependencyUpdates overrides the project's; {} inherits them.
	DependencyUpdates *DependencyUpdatesSpec `yaml:"dependencyUpdates,omitempty"`
}

// ServicePreviewsSpec is the settable part of kube.KusoServicePreviews.
type ServicePreviewsSpec struct {
	// Disabled keeps the service out of previews.
	Disabled bool `yaml:"disabled,omitempty"`
	// Seed is a shell command run once in each new preview.
	Seed string `yaml:"seed,omitempty"`
}

func (p *ServicePreviewsSpec) patch() *projects.PatchPreviewsRequest {
	if p == nil {
		return nil
	}
	return &projects.PatchPreviewsRequest{Disabled: p.Disabled, Seed: new(p.Seed)}
}

func exportServicePreviews(p *kube.KusoServicePreviews) *ServicePreviewsSpec {
	if p == nil || (!p.Disabled && p.Seed == "") {
		return nil
	}
	return &ServicePreviewsSpec{Disabled: p.Disabled, Seed: p.Seed}
}

// ResourcesSpec is a container's requests and limits, e.g. {cpu: 500m}.
type ResourcesSpec struct {
	Requests map[string]string `yaml:"requests,omitempty"`
	Limits   map[string]string `yaml:"limits,omitempty"`
}

// Map is r in the shape of a CR's spec.resources, nil when r is unset.
func (r *ResourcesSpec) Map() map[string]any {
	if m := r.patch(); m != nil {
		return *m
	}
	return nil
}

func (r *ResourcesSpec) patch() *map[string]any {
	if r == nil {
		return nil
	}
	out := map[string]any{}
	for name, section := range map[string]map[string]string{"requests": r.Requests, "limits": r.Limits} {
		if len(section) == 0 {
			continue
		}
		m := map[string]any{}
		for k, v := range section {
			m[k] = v
		}
		out[name] = m
	}
	return &out
}

func exportResources(in map[string]any) *ResourcesSpec {
	section := func(name string) map[string]string {
		m, _ := in[name].(map[string]any)
		if len(m) == 0 {
			return nil
		}
		out := map[string]string{}
		for k, v := range m {
			if f, ok := v.(float64); ok {
				out[k] = strconv.FormatFloat(f, 'f', -1, 64)
				continue
			}
			out[k] = fmt.Sprint(v)
		}
		return out
	}
	r := ResourcesSpec{Requests: section("requests"), Limits: section("limits")}
	if r.Requests == nil && r.Limits == nil {
		return nil
	}
	return &r
}

// FileSpec mirrors kube.KusoFile.
type FileSpec struct {
	Path      string `yaml:"path"`
	Content   string `yaml:"content,omitempty"`
	SecretKey string `yaml:"secretKey,omitempty"`
	Mode      string `yaml:"mode,omitempty"`
}

func kubeFiles(in *[]FileSpec) *[]kube.KusoFile {
	if in == nil {
		return nil
	}
	out := make([]kube.KusoFile, 0, len(*in))
	for _, f := range *in {
		out = append(out, kube.KusoFile(f))
	}
	return &out
}

func exportFiles(in []kube.KusoFile) *[]FileSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]FileSpec, 0, len(in))
	for _, f := range in {
		out = append(out, FileSpec(f))
	}
	return &out
}

// HealthcheckSpec mirrors kube.KusoHealthcheck.
type HealthcheckSpec struct {
	Path                string `yaml:"path"`
	Port                int32  `yaml:"port,omitempty"`
	InitialDelaySeconds int32  `yaml:"initialDelaySeconds,omitempty"`
	PeriodSeconds       int32  `yaml:"periodSeconds,omitempty"`
	TimeoutSeconds      int32  `yaml:"timeoutSeconds,omitempty"`
	FailureThreshold    int32  `yaml:"failureThreshold,omitempty"`

	LivenessPath             string `yaml:"livenessPath,omitempty"`
	LivenessFailureThreshold int32  `yaml:"livenessFailureThreshold,omitempty"`
}

func (h *HealthcheckSpec) kube() *kube.KusoHealthcheck {
	if h == nil {
		return nil
	}
	out := kube.KusoHealthcheck(*h)
	return &out
}

// ReleaseSpec is the pre-deploy release hook (migrations etc.), flattened
// for human authoring. kuso runs Command once as a Job using the new
// build's image + the service's effective env BEFORE promoting the
// rollout; a non-zero exit fails the release and the old pods keep
// serving. Empty Command means "no hook" (equivalent to omitting the
// block). TimeoutSeconds caps the Job (server default 900s when ≤0).
// Mirrors kube.KusoReleaseSpec / projects.PatchReleaseRequest.
type ReleaseSpec struct {
	Command        []string `yaml:"command,omitempty"`
	TimeoutSeconds int      `yaml:"timeoutSeconds,omitempty"`
	// Rehearse: production deploys wait for the hook to pass on a copy of
	// production's Postgres first.
	Rehearse bool `yaml:"rehearse,omitempty"`
}

// EnvValue is one entry in a service's env: map. It's a tagged union so
// the YAML accepts BOTH a plain scalar and a structured generator:
//
//	env:
//	  LOG_LEVEL: info                      # literal value
//	  DATABASE_URI: ${{ db.DATABASE_URL }} # varref (still a literal string here)
//	  PAYLOAD_SECRET: { generate: hex32 }  # generated once, stored in the Secret
//
// A scalar (or a `{value: ...}` mapping) sets Value. A `{generate: KIND}`
// mapping sets Generate; the value is minted ONCE on first apply, written
// to the per-service Secret (not the CR's cleartext env), and never
// rotated on re-apply unless `kuso apply --rotate-secrets` is passed.
//
// `{secret: true}` marks a key whose value lives in the service's
// kuso-managed Secret (set out-of-band, e.g. `kuso env set`). Export
// emits it so the key isn't silently lost; apply treats it as a no-op —
// it never writes, overwrites or clears the stored value.
type EnvValue struct {
	Value    string // literal value or ${{ }} varref
	Generate string // generator kind (e.g. "hex32"); empty for a literal
	Secret   bool   // value held in the managed Secret; apply leaves it alone
}

// IsGenerated reports whether this entry is a generate directive.
func (e EnvValue) IsGenerated() bool { return e.Generate != "" }

// managedElsewhere reports whether the value lives outside the CR's
// cleartext env (generated or secret-held), so apply must not put it
// in spec.envVars.
func (e EnvValue) managedElsewhere() bool { return e.Generate != "" || e.Secret }

// UnmarshalYAML accepts a scalar (literal) or a mapping with either
// `value:` or `generate:`. KnownFields strictness is preserved by
// decoding the mapping into a closed struct.
func (e *EnvValue) UnmarshalYAML(node *yaml.Node) error {
	// Scalar → literal value (covers plain strings and ${{ }} varrefs).
	if node.Kind == yaml.ScalarNode {
		e.Value = node.Value
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("%w: env value must be a string or a {value|generate} mapping", ErrInvalid)
	}
	// Reject unknown keys in the mapping (yaml.Node has no KnownFields
	// toggle, so check explicitly) to keep typos loud, matching the
	// top-level decoder's strictness.
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := node.Content[i].Value
		if k != "value" && k != "generate" && k != "secret" {
			return fmt.Errorf("%w: unknown env value field %q (want value, generate or secret)", ErrInvalid, k)
		}
	}
	var m struct {
		Value    *string `yaml:"value"`
		Generate string  `yaml:"generate"`
		Secret   *bool   `yaml:"secret"`
	}
	if err := node.Decode(&m); err != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if m.Value != nil && m.Generate != "" {
		return fmt.Errorf("%w: env value sets both value and generate", ErrInvalid)
	}
	if m.Secret != nil {
		if !*m.Secret {
			return fmt.Errorf("%w: env value secret must be true (omit it for a literal)", ErrInvalid)
		}
		if m.Value != nil || m.Generate != "" {
			return fmt.Errorf("%w: env value {secret: true} can't also set value or generate", ErrInvalid)
		}
		e.Secret = true
		return nil
	}
	if m.Generate != "" {
		if !validGenerateKind(m.Generate) {
			return fmt.Errorf("%w: unknown generate kind %q (want one of: %s)", ErrInvalid, m.Generate, generateKindList)
		}
		e.Generate = m.Generate
		return nil
	}
	if m.Value != nil {
		e.Value = *m.Value
	}
	return nil
}

// MarshalYAML emits a scalar for literals and `{generate: KIND}` for
// generators, so Export round-trips the authored form.
func (e EnvValue) MarshalYAML() (any, error) {
	if e.Generate != "" {
		return map[string]string{"generate": e.Generate}, nil
	}
	if e.Secret {
		return map[string]bool{"secret": true}, nil
	}
	return e.Value, nil
}

// generateKinds is the allowlist of supported generators. hexN emits N
// BYTES as lowercase hex (2N chars) — matching the scaffold's
// `openssl rand -hex N`. hex64 (128 chars) is for apps that demand a
// long secret, e.g. Plausible's Phoenix SECRET_KEY_BASE.
var generateKinds = map[string]int{"hex64": 64, "hex32": 32, "hex16": 16}

const generateKindList = "hex16, hex32, hex64"

func validGenerateKind(k string) bool { _, ok := generateKinds[k]; return ok }

// ImageSpec is the deploy-from-registry pointer for runtime=image
// services — kuso pulls the tag directly instead of building from a
// repo. Repository is the full reference up to (but not including)
// the tag, e.g. "ghcr.io/foo/bar"; Tag defaults to "latest" when
// empty. Mirrors projects.ServiceImageSpec.
type ImageSpec struct {
	Repository string `yaml:"repository,omitempty"`
	Tag        string `yaml:"tag,omitempty"`
	// PullSecret names a project registry credential (`kuso registry
	// login`) by registry host or Secret name, for private images.
	PullSecret string `yaml:"pullSecret,omitempty"`
}

// DomainSpec is one custom domain on a service.
type DomainSpec struct {
	Host string `yaml:"host"`
	TLS  bool   `yaml:"tls,omitempty"`
	// TLSSecret names a pre-provisioned TLS secret; required for (and
	// only valid with) wildcard hosts ("*.example.com").
	TLSSecret            string `yaml:"tlsSecret,omitempty"`
	kube.KusoDomainRules `yaml:",inline"`
}

// RequestLimitsSpec mirrors kube.KusoRequestLimits: per Traefik replica
// and per Host; -1 on maxConcurrent or ratePerSecond means no limit.
type RequestLimitsSpec struct {
	MaxConcurrent int `yaml:"maxConcurrent,omitempty"`
	RatePerSecond int `yaml:"ratePerSecond,omitempty"`
	Burst         int `yaml:"burst,omitempty"`
}

func (r *RequestLimitsSpec) patch() *projects.PatchRequestLimits {
	if r == nil {
		return nil
	}
	mc, rate, burst := r.MaxConcurrent, r.RatePerSecond, r.Burst
	return &projects.PatchRequestLimits{MaxConcurrent: &mc, RatePerSecond: &rate, Burst: &burst}
}

func requestLimitsSpec(l *kube.KusoRequestLimits) *RequestLimitsSpec {
	if l == nil {
		return nil
	}
	return &RequestLimitsSpec{MaxConcurrent: l.MaxConcurrent, RatePerSecond: l.RatePerSecond, Burst: l.Burst}
}

type ScaleSpec struct {
	// Min is a pointer because an explicit 0 (scale to zero) differs from
	// an omitted key, which gets the create default like Max and TargetCPU.
	Min       *int `yaml:"min,omitempty"`
	Max       int  `yaml:"max,omitempty"`
	TargetCPU int  `yaml:"targetCPU,omitempty"`
	// HPA speed overrides; omitted = chart defaults (120s scale-up
	// window, +1 pod per 60s, 300s scale-down window). The windows are
	// pointers because 0 is a real value.
	ScaleUpStabilizationSeconds   *int `yaml:"scaleUpStabilizationSeconds,omitempty"`
	ScaleUpPods                   int  `yaml:"scaleUpPods,omitempty"`
	ScaleUpPercent                int  `yaml:"scaleUpPercent,omitempty"`
	ScaleDownStabilizationSeconds *int `yaml:"scaleDownStabilizationSeconds,omitempty"`
}

// UptimeSpec is the kuso.yaml form of a service's uptime-check settings.
// ProjectUptimeSpec mirrors kube.KusoProjectUptime.
type ProjectUptimeSpec struct {
	Disabled bool `yaml:"disabled,omitempty"`
}

// ProjectPreviewsSpec is the kuso.yaml form of the project's preview gates
// (kube.KusoPreviewsSpec.SkipDrafts / RequireLabel). Turning previews on
// stays a dashboard/CLI decision: it needs a staging env first.
type ProjectPreviewsSpec struct {
	SkipDrafts   bool   `yaml:"skipDrafts,omitempty"`
	RequireLabel string `yaml:"requireLabel,omitempty"`
	// BranchEnvs and ReclaimAfterDays are left as they are when absent, so
	// adding the block for the gates doesn't switch them off.
	BranchEnvs       *BranchEnvsSpec `yaml:"branchEnvs,omitempty"`
	ReclaimAfterDays *int            `yaml:"reclaimAfterDays,omitempty"`
}

// BranchEnvsSpec is previews.branchEnvs; a blank pattern turns them off.
type BranchEnvsSpec struct {
	Pattern string `yaml:"pattern"`
	TTL     string `yaml:"ttl,omitempty"`
	Max     int    `yaml:"max,omitempty"`
}

type UptimeSpec struct {
	Disabled bool   `yaml:"disabled,omitempty"`
	Path     string `yaml:"path,omitempty"`
}

// VerifySpec is the kuso.yaml form of kube.KusoServiceVerify.
type VerifySpec struct {
	Window string            `yaml:"window,omitempty"`
	Guard  bool              `yaml:"guard,omitempty"`
	Checks []VerifyCheckSpec `yaml:"checks,omitempty"`
}

type VerifyCheckSpec struct {
	Path           string `yaml:"path"`
	Status         int    `yaml:"status,omitempty"`
	Contains       string `yaml:"contains,omitempty"`
	TimeoutSeconds int    `yaml:"timeoutSeconds,omitempty"`
}

// patch is the request that sets the live settings to v, all of them.
func (v *VerifySpec) patch() *projects.UpdateVerifySpec {
	if v == nil {
		return nil
	}
	window, guard := v.Window, v.Guard
	checks := make([]projects.VerifyCheck, 0, len(v.Checks))
	for _, c := range v.Checks {
		checks = append(checks, projects.VerifyCheck(c))
	}
	return &projects.UpdateVerifySpec{Window: &window, Guard: &guard, Checks: &checks}
}

type SleepSpec struct {
	Enabled      bool `yaml:"enabled,omitempty"`
	AfterMinutes int  `yaml:"afterMinutes,omitempty"`
	// NonProduction: "" / "on" = non-production envs sleep when idle
	// (the default); "off" = they never sleep.
	NonProduction string `yaml:"nonProduction,omitempty"`
	// ServeStale answers from the last cached page while the service wakes.
	// Left out = keep.
	ServeStale *bool `yaml:"serveStale,omitempty"`
	// WakeOn says what wakes the service. Left out = keep.
	WakeOn *WakeOnSpec `yaml:"wakeOn,omitempty"`
}

// WakeOnSpec: a service with excludePaths never sleeps, so those paths always
// answer. [] clears them.
type WakeOnSpec struct {
	ExcludePaths []string `yaml:"excludePaths"`
}

// SecuritySpec is the kuso.yaml form of an opt-in container security
// context. Mirrors kube.KusoSecurityContext.
type SecuritySpec struct {
	Capabilities             *CapabilitiesSpec `yaml:"capabilities,omitempty"`
	AllowPrivilegeEscalation *bool             `yaml:"allowPrivilegeEscalation,omitempty"`
	// HostUsers false runs the pods in a Kubernetes user namespace.
	HostUsers *bool `yaml:"hostUsers,omitempty"`
}

type CapabilitiesSpec struct {
	Add []string `yaml:"add,omitempty"`
}

type PlacementSpec struct {
	Labels map[string]string `yaml:"labels,omitempty"`
	Nodes  []string          `yaml:"nodes,omitempty"`
}

type VolumeSpec struct {
	Name      string `yaml:"name"`
	MountPath string `yaml:"mountPath"`
	SizeGi    int    `yaml:"sizeGi,omitempty"`
	// Backup omitted leaves the live setting alone; a kuso.yml written
	// before backups existed must not turn them off.
	Backup *VolumeBackupSpec `yaml:"backup,omitempty"`
}

// VolumeBackupSpec schedules backups of a volume's contents.
type VolumeBackupSpec struct {
	Enabled       bool   `yaml:"enabled"`
	Schedule      string `yaml:"schedule,omitempty"`
	RetentionDays *int   `yaml:"retentionDays,omitempty"`
	StopDuring    bool   `yaml:"stopDuring,omitempty"`
}

func (b *VolumeBackupSpec) patch() *projects.VolumeBackupPatch {
	if b == nil {
		return nil
	}
	return &projects.VolumeBackupPatch{Enabled: b.Enabled, Schedule: b.Schedule, RetentionDays: b.RetentionDays, StopDuring: b.StopDuring}
}

type StaticSpec struct {
	BuildCmd  string `yaml:"buildCmd,omitempty"`
	OutputDir string `yaml:"outputDir,omitempty"`
}

type BuildpacksSpec struct {
	Builder string `yaml:"builder,omitempty"`
}

// AddonSpec mirrors KusoAddonSpec. external and useInstanceAddon are
// mutually exclusive with each other and with the native fields.
type AddonSpec struct {
	Name        string `yaml:"name"`
	Kind        string `yaml:"kind"`
	Version     string `yaml:"version,omitempty"`
	Size        string `yaml:"size,omitempty"`
	HA          bool   `yaml:"ha,omitempty"`
	StorageSize string `yaml:"storageSize,omitempty"`
	Database    string `yaml:"database,omitempty"`
	// Variant: pgvector | postgis (kind=postgres, create-time only).
	Variant          string             `yaml:"variant,omitempty"`
	Pooler           *AddonPoolerSpec   `yaml:"pooler,omitempty"`
	Backup           *AddonBackupSpec   `yaml:"backup,omitempty"`
	Placement        *PlacementSpec     `yaml:"placement,omitempty"`
	External         *AddonExternalSpec `yaml:"external,omitempty"`
	UseInstanceAddon string             `yaml:"useInstanceAddon,omitempty"`
	// TLS opts a kind=postgres addon into in-cluster wire TLS
	// ("disable" | "require"). require = serve TLS via a self-signed
	// cert + advertise sslmode=require in the conn secret.
	TLS string `yaml:"tls,omitempty"`

	// Every field below keeps its live value when it is left out.

	// PublicTCP gives the addon a port on the cluster's public address.
	// Present, it is written whole; kuso picks the port. Only an instance
	// admin may change it.
	PublicTCP *AddonPublicTCPSpec `yaml:"publicTCP,omitempty"`
	// WebUI opens the addon's own console through kuso.
	WebUI *bool `yaml:"webUI,omitempty"`
	// SyncReplication: off | preferred | required, for an ha postgres.
	SyncReplication string `yaml:"syncReplication,omitempty"`
	// Resources replaces the requests and limits size gives, and SingleNode
	// lets the replicas of an ha postgres share a node. Both are set at
	// creation.
	Resources  *ResourcesSpec `yaml:"resources,omitempty"`
	SingleNode *bool          `yaml:"singleNode,omitempty"`
}

type AddonPublicTCPSpec struct {
	Enabled bool `yaml:"enabled"`
	// SourceRanges are the client CIDRs let in. Empty = everyone.
	SourceRanges []string `yaml:"sourceRanges,omitempty"`
	// MaxConnections caps the connections of one client address. 0 = no cap.
	MaxConnections int32 `yaml:"maxConnections,omitempty"`
}

func (p AddonPublicTCPSpec) options() addons.PublicTCPOptions {
	ranges := append([]string{}, p.SourceRanges...)
	return addons.PublicTCPOptions{SourceRanges: &ranges, MaxConnections: &p.MaxConnections}
}

type AddonPoolerSpec struct {
	Enabled bool `yaml:"enabled,omitempty"`
	// The rest is left as it is when absent. ExternalBackend pools the
	// external database at Host and Port.
	ExternalBackend *bool  `yaml:"externalBackend,omitempty"`
	Host            string `yaml:"host,omitempty"`
	Port            int32  `yaml:"port,omitempty"`
	PoolSize        int32  `yaml:"poolSize,omitempty"`
}

func (p *AddonPoolerSpec) patch() *addons.AddonPoolerPatch {
	out := &addons.AddonPoolerPatch{Enabled: &p.Enabled, ExternalBackend: p.ExternalBackend}
	if p.Host != "" {
		out.Host = &p.Host
	}
	if p.Port != 0 {
		out.Port = &p.Port
	}
	if p.PoolSize != 0 {
		out.PoolSize = &p.PoolSize
	}
	return out
}

type AddonBackupSpec struct {
	Schedule string `yaml:"schedule,omitempty"`
	// RetentionDays nil = leave the live value (new addons default to 14);
	// an explicit 0 means keep forever.
	RetentionDays *int `yaml:"retentionDays,omitempty"`
	// Exempt says the addon needs no backups. Left out = keep.
	Exempt *bool `yaml:"exempt,omitempty"`
}

type AddonExternalSpec struct {
	SecretName string `yaml:"secretName"`
	// SecretKeys are the keys copied from the Secret. Empty = all.
	SecretKeys []string `yaml:"secretKeys,omitempty"`
}

// CronSpec mirrors crons.CreateProjectCronRequest. kind is http or
// command; service crons are managed with `kuso cron add`, not kuso.yml.
type CronSpec struct {
	Name     string   `yaml:"name"`
	Kind     string   `yaml:"kind"`
	Schedule string   `yaml:"schedule"`
	Service  string   `yaml:"service,omitempty"` // kind=service
	URL      string   `yaml:"url,omitempty"`     // kind=http
	Image    string   `yaml:"image,omitempty"`   // kind=command
	Command  []string `yaml:"command,omitempty"`
	Suspend  bool     `yaml:"suspend,omitempty"`
	// PinImage freezes a kind=service cron's image instead of letting it
	// follow the parent service's builds. Default false = follow, which
	// is what keeps a cron from rotting into ImagePullBackOff once the
	// image sweep untags the build it was created against.
	PinImage bool `yaml:"pinImage,omitempty"`
	// Left out = keep (new crons: Forbid, a run limit from the schedule, and
	// a 300s start window).
	DisplayName             string `yaml:"displayName,omitempty"`
	ConcurrencyPolicy       string `yaml:"concurrencyPolicy,omitempty"`
	ActiveDeadlineSeconds   int    `yaml:"activeDeadlineSeconds,omitempty"`
	StartingDeadlineSeconds int    `yaml:"startingDeadlineSeconds,omitempty"`
	// OnFailure calls a webhook when a run fails; {} stops that.
	OnFailure *CronOnFailureSpec `yaml:"onFailure,omitempty"`
}

// CronOnFailureSpec mirrors kube.KusoCronOnFailure.
type CronOnFailureSpec struct {
	WebhookURL string `yaml:"webhookURL,omitempty"`
	// SecretRef is the key the call is signed with.
	SecretRef *SecretKeySpec `yaml:"secretRef,omitempty"`
}

type SecretKeySpec struct {
	Name string `yaml:"name"`
	Key  string `yaml:"key"`
}

func (o *CronOnFailureSpec) kube() *kube.KusoCronOnFailure {
	if o == nil || o.WebhookURL == "" {
		return nil
	}
	out := &kube.KusoCronOnFailure{WebhookURL: o.WebhookURL}
	if o.SecretRef != nil {
		out.SecretRef = new(kube.KusoSecretKeyRef(*o.SecretRef))
	}
	return out
}

// Errors that can leak to API callers.
var (
	ErrInvalid      = errors.New("spec: invalid")
	ErrProjectMatch = errors.New("spec: project name does not match URL")
)

// Parse deserialises and validates kuso.yaml. Unknown fields are
// rejected so a typo surfaces as an error rather than a silent no-op.
func Parse(raw []byte) (*File, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: empty file", ErrInvalid)
		}
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if err := onlyEmptyDocuments(dec); err != nil {
		return nil, err
	}
	f.plainHosts = plainHosts(raw)
	if f.APIVersion != "" && f.APIVersion != "kuso/v1" {
		return nil, fmt.Errorf("%w: unsupported apiVersion %q (want kuso/v1)", ErrInvalid, f.APIVersion)
	}
	if f.Project == "" {
		return nil, fmt.Errorf("%w: project is required", ErrInvalid)
	}
	for _, s := range f.Services {
		if s.Name == "" {
			return nil, fmt.Errorf("%w: every service needs a name", ErrInvalid)
		}
		if s.Runtime == "buildpacks" {
			return nil, fmt.Errorf("%w: service %s: runtime \"buildpacks\" is not supported (its builds cannot produce an image); use nixpacks or dockerfile", ErrInvalid, s.Name)
		}
		if s.Runtime != "" && !validRuntime(s.Runtime) {
			return nil, fmt.Errorf("%w: service %s has invalid runtime %q", ErrInvalid, s.Name, s.Runtime)
		}
		if s.FromService != "" && s.Runtime != "worker" {
			return nil, fmt.Errorf("%w: service %s: fromService needs runtime worker", ErrInvalid, s.Name)
		}
		if err := parseServiceCrons(s); err != nil {
			return nil, err
		}
		for _, k := range slices.Sorted(maps.Keys(s.Env)) {
			if v := s.Env[k]; !v.managedElsewhere() && v.Value == "" {
				delete(s.Env, k)
				f.emptyEnv = append(f.emptyEnv, fmt.Sprintf("service:%s: env.%s is empty; kuso doesn't store empty variables, so it is left unset", s.Name, k))
			}
		}
		if files := kubeFiles(s.Files); files != nil {
			if _, err := projects.NormalizeFiles(*files); err != nil {
				return nil, fmt.Errorf("%w: service %s: %v", ErrInvalid, s.Name, err)
			}
		}
	}
	for _, a := range f.Addons {
		if a.Name == "" || a.Kind == "" {
			return nil, fmt.Errorf("%w: every addon needs a name and kind", ErrInvalid)
		}
		if a.External != nil && a.UseInstanceAddon != "" {
			return nil, fmt.Errorf("%w: addon %s sets both external and useInstanceAddon", ErrInvalid, a.Name)
		}
		// As it is stored, so the plan shows no change that isn't one. The
		// addon checks report a schedule that isn't valid.
		if a.Backup != nil {
			if schedule, err := cronsched.Normalize(a.Backup.Schedule); err == nil {
				a.Backup.Schedule = schedule
			}
		}
	}
	for i, c := range f.Crons {
		if c.Name == "" {
			return nil, fmt.Errorf("%w: every cron needs a name", ErrInvalid)
		}
		schedule, err := crons.NormalizeSchedule(c.Schedule)
		if err != nil {
			return nil, fmt.Errorf("%w: cron %s: %v", ErrInvalid, c.Name, err)
		}
		f.Crons[i].Schedule = schedule
		if o := c.OnFailure; o != nil && o.WebhookURL == "" && o.SecretRef != nil {
			return nil, fmt.Errorf("%w: cron %s: onFailure.secretRef needs a webhookURL", ErrInvalid, c.Name)
		}
		// apply manages crons through the project cron routes, which take
		// only http and command; accepting kind=service here made a file
		// that parses (and plans) fail at apply time.
		switch c.Kind {
		case "http":
			if c.URL == "" {
				return nil, fmt.Errorf("%w: cron %s: kind http needs url", ErrInvalid, c.Name)
			}
		case "command":
			if c.Image == "" || len(c.Command) == 0 {
				return nil, fmt.Errorf("%w: cron %s: kind command needs image and command", ErrInvalid, c.Name)
			}
		case "service":
			return nil, fmt.Errorf("%w: cron %s: kind service is not supported in kuso.yml; create service crons with `kuso cron add <project> <service>`", ErrInvalid, c.Name)
		default:
			return nil, fmt.Errorf("%w: cron %s has invalid kind %q (want http or command)", ErrInvalid, c.Name, c.Kind)
		}
	}
	if err := duplicateNames(&f); err != nil {
		return nil, err
	}
	if err := parseEnvironments(&f); err != nil {
		return nil, err
	}
	return &f, nil
}

// onlyEmptyDocuments refuses content after a `---`, which would otherwise be
// ignored and, with prune, planned for deletion.
func onlyEmptyDocuments(dec *yaml.Decoder) error {
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
		}
		if len(doc.Content) == 0 || doc.Content[0].Tag == "!!null" {
			continue
		}
		return fmt.Errorf("%w: line %d starts a second YAML document (after ---); put everything in one document", ErrInvalid, doc.Content[0].Line)
	}
}

func duplicateNames(f *File) error {
	seen := map[string]bool{}
	var dups []string
	add := func(kind, name string) {
		key := kind + " " + name
		if seen[key] && !slices.Contains(dups, key) {
			dups = append(dups, key)
		}
		seen[key] = true
	}
	for _, s := range f.Services {
		add("service", s.Name)
	}
	for _, a := range f.Addons {
		add("addon", a.Name)
	}
	for _, c := range f.Crons {
		add("cron", c.Name)
	}
	if len(dups) > 0 {
		return fmt.Errorf("%w: listed more than once: %s", ErrInvalid, strings.Join(dups, ", "))
	}
	return nil
}

// plainHosts finds explicit tls: false entries on public hosts, which the
// decoded bool can't tell from an omitted key.
func plainHosts(raw []byte) map[string][]string {
	var doc struct {
		Services []struct {
			Name    string `yaml:"name"`
			Domains []struct {
				Host string `yaml:"host"`
				TLS  *bool  `yaml:"tls"`
			} `yaml:"domains"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal(raw, &doc) != nil {
		return nil
	}
	out := map[string][]string{}
	for _, s := range doc.Services {
		for _, d := range s.Domains {
			if d.TLS != nil && !*d.TLS && projects.DomainServesTLS(kube.KusoDomain{Host: d.Host}) {
				out[s.Name] = append(out[s.Name], d.Host)
			}
		}
	}
	return out
}

// validRuntime reports whether r is a known service runtime.
func validRuntime(r string) bool {
	switch r {
	case "dockerfile", "nixpacks", "buildpacks", "static", "image", "worker":
		return true
	default:
		return false
	}
}

// Plan is the diff between kuso.yaml and live state. *ToDelete sets
// are only populated when the File's prune flag is true; otherwise
// the would-be deletions are reported in WouldDelete and the apply
// skips them.
type Plan struct {
	ServicesToCreate []string `json:"servicesToCreate"`
	ServicesToUpdate []string `json:"servicesToUpdate"`
	ServicesToDelete []string `json:"servicesToDelete"`
	AddonsToCreate   []string `json:"addonsToCreate"`
	AddonsToUpdate   []string `json:"addonsToUpdate"`
	AddonsToDelete   []string `json:"addonsToDelete"`
	CronsToCreate    []string `json:"cronsToCreate"`
	CronsToUpdate    []string `json:"cronsToUpdate"`
	CronsToDelete    []string `json:"cronsToDelete"`
	// WouldDelete lists resources that exist live but are absent from
	// kuso.yaml, when prune is false. Each entry is "kind:name", e.g.
	// "service:old". Reported, not executed.
	WouldDelete []string `json:"wouldDelete,omitempty"`
	// *Unchanged list resources that exist and already match the file —
	// apply sends them nothing.
	ServicesUnchanged []string `json:"servicesUnchanged"`
	AddonsUnchanged   []string `json:"addonsUnchanged"`
	CronsUnchanged    []string `json:"cronsUnchanged"`
	// Environments are never deleted by apply.
	EnvironmentsToCreate  []string `json:"environmentsToCreate"`
	EnvironmentsToUpdate  []string `json:"environmentsToUpdate"`
	EnvironmentsUnchanged []string `json:"environmentsUnchanged"`
	// Changes is the field-level diff behind every *ToUpdate entry, plus
	// addon drift apply does not act on (NotApplied).
	Changes []ResourceChange `json:"changes,omitempty"`
	// Errors are the steps apply will refuse. A dry run fails on them.
	Errors []StepError `json:"errors,omitempty"`
	// Warnings are things apply can't fix, e.g. a {secret: true} key the
	// service's Secret doesn't hold.
	Warnings []string `json:"warnings,omitempty"`
	// ExecChanges lists the planned service changes that pick code run
	// with the service's secrets (command, image, release hook, build
	// command). Applying them takes the project admin role.
	ExecChanges []ExecChange `json:"execChanges,omitempty"`

	// AdminChanges lists the planned changes only an instance admin may
	// make: a project's quota and an addon's public port.
	AdminChanges []ExecChange `json:"adminChanges,omitempty"`

	// SecretsToRotate names, per service, the generated keys that exist and
	// that ApplyOpts.RotateSecrets replaces. Set by MarkRotated.
	SecretsToRotate []ExecChange `json:"secretsToRotate,omitempty"`

	// AddonsRetained lists the addons to create whose data an earlier
	// delete kept. Creating them is refused; ApplyOpts.AdoptData brings
	// that data back instead.
	AddonsRetained []RetainedAddon `json:"addonsRetained,omitempty"`

	// Cost is what the plan changes in the monthly estimate. Set by the
	// apply endpoint; nil when it couldn't be worked out.
	Cost *cost.Plan `json:"cost,omitempty"`

	// badRefs holds, per service, the new ${{ }} refs that can't work.
	// Apply refuses that service's create or env write.
	badRefs map[string][]string
	// svcPatch / svcEnvChanged carry what PlanFor computed to Apply in
	// the same process, so apply sends exactly the diff the plan shows.
	// Absent (a hand-built plan) → Apply falls back to the full
	// declarative request.
	svcPatch      map[string]projects.PatchServiceRequest
	svcEnvChanged map[string]bool
	// svcAddons marks the services whose addon list changes.
	svcAddons map[string]bool
	// svcSharedKeys marks the services whose shared key list changes.
	svcSharedKeys map[string]bool
	// addonPatch is the minimal update of each addon in AddonsToUpdate.
	addonPatch map[string]addons.UpdateAddonRequest
	// addonTCP is the public port change of each addon that has one.
	addonTCP map[string]AddonPublicTCPSpec
	// liveAddons are the project's own addons (no environment's copies), by
	// short name.
	liveAddons []string
	// project is the project settings to change; nil in a plan that never
	// looked at the project.
	project []projectSetting
}

// RetainedAddon is the kept data behind an addon the plan would create.
type RetainedAddon struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Version string `json:"version,omitempty"`
	// NeedsAdmin: only an instance admin can bring it back.
	NeedsAdmin bool `json:"needsAdmin,omitempty"`
}

// MarkRetained notes which planned addon creates have kept data.
func (p *Plan) MarkRetained(project string, kept []addons.RetainedAddon) {
	for _, k := range kept {
		if !slices.Contains(p.AddonsToCreate, k.Name) {
			continue
		}
		p.AddonsRetained = append(p.AddonsRetained, RetainedAddon{Name: k.Name, Kind: k.Kind, Version: k.Version, NeedsAdmin: k.NeedsAdmin})
		p.Warnings = append(p.Warnings, fmt.Sprintf("addon:%s: the data of a deleted %s is still there, so apply won't create it empty; bring that data back with --adopt-data, or remove it with: kuso project addon delete %s %s --purge-data", k.Name, k.Name, project, k.Name))
	}
}

// HoldAddonLosses takes the addon updates that stop backups, shorten their
// retention, remove a pooler or close a public port out of the plan and reports them as not
// applied. It returns the addons it held.
func (p *Plan) HoldAddonLosses() []string {
	var held []string
	for i := range p.Changes {
		c := &p.Changes[i]
		name, ok := strings.CutPrefix(c.Resource, "addon:")
		if !ok || c.NotApplied || !slices.ContainsFunc(c.Fields, func(f FieldChange) bool { return f.Destructive }) {
			continue
		}
		c.NotApplied = true
		held = append(held, name)
		delete(p.addonPatch, name)
		delete(p.addonTCP, name)
		ofHeld := func(e ExecChange) bool { return e.Resource == c.Resource }
		p.AdminChanges = slices.DeleteFunc(p.AdminChanges, ofHeld)
		p.ExecChanges = slices.DeleteFunc(p.ExecChanges, ofHeld)
		p.AddonsToUpdate = slices.DeleteFunc(p.AddonsToUpdate, func(n string) bool { return n == name })
	}
	return held
}

// DropRetainedWarnings removes the "won't create it" warnings from a plan
// that is being applied with AdoptData.
func (p *Plan) DropRetainedWarnings() {
	p.Warnings = slices.DeleteFunc(p.Warnings, func(w string) bool {
		return slices.ContainsFunc(p.AddonsRetained, func(k RetainedAddon) bool {
			return strings.HasPrefix(w, "addon:"+k.Name+": the data of a deleted ")
		})
	})
}

// ResourceChange is the field-level diff for one resource, keyed
// "service:api" / "addon:db" / "cron:nightly".
type ResourceChange struct {
	Resource string        `json:"resource"`
	Fields   []FieldChange `json:"fields"`
	// NotApplied marks a diff apply won't act on (existing addons are
	// never modified by apply).
	NotApplied bool `json:"notApplied,omitempty"`
}

// ExecChange is one resource whose planned change is execution-bearing
// (see projects.ExecPatchFields), keyed like ResourceChange.
type ExecChange struct {
	Resource string   `json:"resource"`
	Fields   []string `json:"fields"`
}

// FieldChange is one differing field. From/To are display strings;
// env values are never echoed. Destructive marks changes that lose
// data or traffic (volume/domain removal, release hook cleared, scale
// to zero).
type FieldChange struct {
	Field       string `json:"field"`
	From        string `json:"from"`
	To          string `json:"to"`
	Destructive bool   `json:"destructive,omitempty"`
}

// envScoped reports whether a CR belongs to one staging/preview env
// (an env-group service copy or an addon clone) rather than to the
// project. kuso.yaml can't declare those, so plan and export must never
// see them — otherwise prune deletes them and export re-emits them as
// project-level resources. env=production is the project's own.
func envScoped(labels map[string]string) bool {
	if labels["kuso.sislelabs.com/preview-pr"] != "" {
		return true
	}
	env := labels[kube.LabelEnv]
	return env != "" && env != "production"
}

// projectCron reports whether a cron is one kuso.yaml can manage.
// apply creates and updates crons through the project cron routes,
// which only take kind http or command; service crons (kind "" or
// "service") come from the per-service routes and are outside the
// file's scope.
func projectCron(c kube.KusoCron) bool {
	return c.Spec.Kind == "http" || c.Spec.Kind == "command"
}

func inBinError(kind, project, name string) StepError {
	return StepError{Resource: kind + ":" + name, Op: "update", Message: fmt.Sprintf(
		"%s %s is in the recycle bin; restore it first (kuso trash restore %s %s/%s) or take it out of the file", kind, name, project, kind, name)}
}

// PlanFor diffs the YAML file against the live project and returns
// the set of changes needed to bring kube into line. Read-only —
// callers run this for the dry-run UI before pulling the trigger.
func PlanFor(ctx context.Context, k *kube.Client, namespace string, f *File) (*Plan, error) {
	plan := &Plan{
		svcPatch:      map[string]projects.PatchServiceRequest{},
		svcEnvChanged: map[string]bool{},
		badRefs:       map[string][]string{},
		svcAddons:     map[string]bool{},
		svcSharedKeys: map[string]bool{},
		addonPatch:    map[string]addons.UpdateAddonRequest{},
		addonTCP:      map[string]AddonPublicTCPSpec{},
	}

	// Services: by name (the YAML name maps to the short service
	// name; the CR name is project-prefixed).
	desiredSvcs := map[string]ServiceSpec{}
	for _, s := range f.Services {
		desiredSvcs[s.Name] = s
	}
	liveSvcs, err := k.ListProjectServices(ctx, namespace, f.Project)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	var projectSvcs []kube.KusoService
	for _, ls := range liveSvcs {
		if ls.Spec.Project == f.Project {
			projectSvcs = append(projectSvcs, ls)
		}
	}
	for name, hosts := range f.plainHosts {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("service:%s: tls: false has no effect on %s: kuso always serves public hostnames over HTTPS", name, strings.Join(hosts, ", ")))
	}
	envs := newEnvDiffer(ctx, k, namespace, f.Project, projectSvcs)
	liveAddons, err := k.ListProjectAddons(ctx, namespace, f.Project)
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	refs := newRefChecker(ctx, k, namespace, f, projectSvcs, liveAddons, envs)
	checkRefs := func(name string, live *kube.KusoService, s ServiceSpec) {
		all, fresh := refs.problems(live, s)
		for _, msg := range all {
			plan.Warnings = append(plan.Warnings, "service:"+name+": "+msg)
		}
		if len(fresh) > 0 {
			plan.badRefs[name] = fresh
			plan.Errors = append(plan.Errors, StepError{Resource: "service:" + name, Op: "env", Message: strings.Join(fresh, "; ")})
		}
	}
	knownAddons := map[string]bool{}
	for _, a := range f.Addons {
		knownAddons[a.Name] = true
	}
	for i := range liveAddons {
		if liveAddons[i].Spec.Project == f.Project && !envScoped(liveAddons[i].Labels) {
			short := shortName(f.Project, liveAddons[i].Name)
			knownAddons[short] = true
			plan.liveAddons = append(plan.liveAddons, short)
		}
	}
	isService := func(name string) bool {
		_, declared := desiredSvcs[name]
		return declared && !knownAddons[name] || projects.NamesService(f.Project, projectSvcs, name)
	}
	for _, s := range f.Services {
		if s.Addons == nil {
			continue
		}
		for _, a := range *s.Addons {
			if !knownAddons[a] {
				plan.Errors = append(plan.Errors, StepError{Resource: "service:" + s.Name, Op: "update", Message: fmt.Sprintf("addons: there is no addon %q in this project", a)})
			}
		}
	}
	liveSvcByShort := map[string]bool{}
	for i := range liveSvcs {
		ls := &liveSvcs[i]
		if ls.Spec.Project != f.Project || envScoped(ls.Labels) {
			continue
		}
		short := shortName(f.Project, ls.Name)
		liveSvcByShort[short] = true
		desired, want := desiredSvcs[short]
		if kube.InBin(ls.Annotations) {
			// Deleted already; the bin purges it, or a restore brings it back.
			if want {
				plan.Errors = append(plan.Errors, inBinError("service", f.Project, short))
			}
			continue
		}
		if !want {
			plan.ServicesToDelete = append(plan.ServicesToDelete, short)
			continue
		}
		checkRefs(short, ls, desired)
		req, fields := diffServiceSpec(ls, desired)
		if err := validatePlannedScale(ls, req); err != nil {
			plan.Errors = append(plan.Errors, StepError{Resource: "service:" + short, Op: "update", Message: err.Error()})
		}
		if err := projects.CheckVerify(desired.Verify.patch()); err != nil {
			plan.Errors = append(plan.Errors, StepError{Resource: "service:" + short, Op: "update", Message: err.Error()})
		}
		envFields, crEnvChanged, warns := envs.diff(ls, short, desired)
		plan.Warnings = append(plan.Warnings, warns...)
		fields = append(fields, envFields...)
		if c := diffSubscription(ls.Spec.SubscribedAddons, desired.Addons); c != nil {
			fields = append(fields, *c)
			plan.svcAddons[short] = true
		}
		if c := diffSharedKeys(ls.Spec.SharedEnvKeys, desired.SharedEnvKeys); c != nil {
			fields = append(fields, *c)
			plan.svcSharedKeys[short] = true
		}
		if desired.FromService != "" && desired.FromService != ls.Spec.FromService {
			plan.Errors = append(plan.Errors, StepError{Resource: "service:" + short, Op: "update", Message: fmt.Sprintf(
				"fromService is %s and can't change on an existing service; delete it and create it again", orNone(ls.Spec.FromService))})
		}
		if len(fields) == 0 {
			plan.ServicesUnchanged = append(plan.ServicesUnchanged, short)
			continue
		}
		plan.ServicesToUpdate = append(plan.ServicesToUpdate, short)
		plan.Changes = append(plan.Changes, ResourceChange{Resource: "service:" + short, Fields: fields})
		plan.svcPatch[short] = req
		if req.Resources != nil {
			scale := ls.Spec.Scale
			if req.Scale != nil {
				scale = &kube.KusoScaleSpec{Max: *req.Scale.Max, TargetCPU: *req.Scale.TargetCPU}
				scale.SetMin(*req.Scale.Min)
			}
			if warn := projects.ScaleTriggerWarning(ls.Spec.Resources, *req.Resources, ls.Spec.Scale, scale); warn != "" {
				plan.Warnings = append(plan.Warnings, "service:"+short+": "+warn)
			}
		}
		plan.svcEnvChanged[short] = crEnvChanged
		ex := append(projects.ExecPatchFields(&ls.Spec, f.DefaultRepo, req), execEnvChanges(envFields, desired, isService)...)
		if ex = append(ex, projects.VolumeExecFields(ctx, k, ls, req.Volumes)...); len(ex) > 0 {
			plan.ExecChanges = append(plan.ExecChanges, ExecChange{Resource: "service:" + short, Fields: ex})
		}
	}
	for name, s := range desiredSvcs {
		if !liveSvcByShort[name] {
			plan.ServicesToCreate = append(plan.ServicesToCreate, name)
			checkRefs(name, nil, s)
			if err := validateCreateScale(s); err != nil {
				plan.Errors = append(plan.Errors, StepError{Resource: "service:" + name, Op: "create", Message: err.Error()})
			}
			if ex := projects.ExecCreateFields(serviceCreateReq(s), f.DefaultRepo, isService); len(ex) > 0 {
				plan.ExecChanges = append(plan.ExecChanges, ExecChange{Resource: "service:" + name, Fields: ex})
			}
			for _, key := range secretMarkedKeys(s.Env) {
				plan.Warnings = append(plan.Warnings, missingSecretWarning(f.Project, name, key))
			}
		}
	}

	// Addons: by name. Same shape as services but no project prefix
	// in the CR name (addons are scoped to the namespace).
	desiredAddons := map[string]AddonSpec{}
	for _, a := range f.Addons {
		desiredAddons[a.Name] = a
	}
	liveAddonByName := map[string]bool{}
	for _, la := range liveAddons {
		// Scope to the target project — every addon CR has
		// .spec.project set since AddService stamps it on create.
		if la.Spec.Project != f.Project || envScoped(la.Labels) {
			continue
		}
		// Addon CR names are <project>-<short>; strip the prefix
		// before comparing to the YAML's short name. Without this
		// the plan double-counts a real addon as "delete the FQN
		// + create the short name".
		short := shortName(f.Project, la.Name)
		liveAddonByName[short] = true
		desired, want := desiredAddons[short]
		if kube.InBin(la.Annotations) {
			if want {
				plan.Errors = append(plan.Errors, inBinError("addon", f.Project, short))
			}
			continue
		}
		if !want {
			plan.AddonsToDelete = append(plan.AddonsToDelete, short)
			continue
		}
		// What an addon can't change while it holds data, or only with a
		// restart, is reported (NotApplied) and left alone.
		liveAddon := exportAddon(f.Project, la)
		req, fields, notApplied := diffAddon(liveAddon, desired)
		if c := diffPublicTCP(liveAddon.PublicTCP, desired.PublicTCP); c != nil {
			fields = append(fields, *c)
			plan.addonTCP[short] = *desired.PublicTCP
			plan.AdminChanges = append(plan.AdminChanges, ExecChange{Resource: "addon:" + short, Fields: []string{"publicTCP"}})
			if desired.PublicTCP.Enabled {
				if err := addons.CheckPublicTCP(&la.Spec, desired.PublicTCP.options()); err != nil {
					plan.Errors = append(plan.Errors, StepError{Resource: "addon:" + short, Op: "update", Message: "publicTCP: " + err.Error()})
				}
			}
		}
		if addons.PoolerTargetChanged(la.Spec, req.Pooler) {
			plan.ExecChanges = append(plan.ExecChanges, ExecChange{Resource: "addon:" + short, Fields: []string{"pooler.host"}})
		}
		if len(notApplied) > 0 {
			plan.Changes = append(plan.Changes, ResourceChange{Resource: "addon:" + short, Fields: notApplied, NotApplied: true})
		}
		switch {
		case len(fields) > 0:
			plan.AddonsToUpdate = append(plan.AddonsToUpdate, short)
			plan.Changes = append(plan.Changes, ResourceChange{Resource: "addon:" + short, Fields: fields})
			plan.addonPatch[short] = req
		case len(notApplied) == 0:
			plan.AddonsUnchanged = append(plan.AddonsUnchanged, short)
		}
	}
	for name, a := range desiredAddons {
		if liveAddonByName[name] {
			continue
		}
		plan.AddonsToCreate = append(plan.AddonsToCreate, name)
		req := addonCreateReq(a)
		if req.AdoptsWithPoolerTarget() {
			plan.ExecChanges = append(plan.ExecChanges, ExecChange{Resource: "addon:" + name, Fields: []string{"pooler.host"}})
		}
		if p := a.PublicTCP; p != nil && p.Enabled {
			plan.addonTCP[name] = *p
			plan.AdminChanges = append(plan.AdminChanges, ExecChange{Resource: "addon:" + name, Fields: []string{"publicTCP"}})
			if err := addons.CheckPublicTCP(&kube.KusoAddonSpec{Kind: a.Kind, HA: a.HA, External: req.External, UseInstanceAddon: a.UseInstanceAddon}, p.options()); err != nil {
				plan.Errors = append(plan.Errors, StepError{Resource: "addon:" + name, Op: "create", Message: "publicTCP: " + err.Error()})
			}
		}
	}

	// Crons: by name. Cron CRs are named "<project>-<short>", same as
	// services; strip the prefix before comparing to the YAML name.
	desiredCrons := map[string]CronSpec{}
	for _, c := range f.Crons {
		desiredCrons[c.Name] = c
	}
	liveCrons, err := k.ListProjectCrons(ctx, namespace, f.Project)
	if err != nil {
		return nil, fmt.Errorf("list crons: %w", err)
	}
	liveCronByName := map[string]bool{}
	for _, lc := range liveCrons {
		if lc.Spec.Project != f.Project || !projectCron(lc) {
			continue
		}
		short := shortName(f.Project, lc.Name)
		liveCronByName[short] = true
		desired, want := desiredCrons[short]
		if !want {
			plan.CronsToDelete = append(plan.CronsToDelete, short)
			continue
		}
		fields, notApplied := diffCron(exportCron(f.Project, lc), desired)
		if len(notApplied) > 0 {
			plan.Changes = append(plan.Changes, ResourceChange{Resource: "cron:" + short, Fields: notApplied, NotApplied: true})
		}
		if len(fields) == 0 {
			plan.CronsUnchanged = append(plan.CronsUnchanged, short)
			continue
		}
		plan.CronsToUpdate = append(plan.CronsToUpdate, short)
		plan.Changes = append(plan.Changes, ResourceChange{Resource: "cron:" + short, Fields: fields})
	}
	for name := range desiredCrons {
		if !liveCronByName[name] {
			plan.CronsToCreate = append(plan.CronsToCreate, name)
		}
	}

	planServiceCrons(f, liveCrons, plan)

	// With what each publishes, now and once the file is applied.
	fileServices := map[string][]string{}
	for i := range liveSvcs {
		if short := shortName(f.Project, liveSvcs[i].Name); liveSvcByShort[short] {
			fileServices[short] = liveSvcs[i].Spec.PublicEnv
		}
	}
	for name, s := range desiredSvcs {
		fileServices[name] = slices.Concat(fileServices[name], s.PublicEnv)
	}
	if err := planEnvironments(ctx, k, namespace, f, plan, liveAddons, fileServices); err != nil {
		return nil, err
	}

	sort.Strings(plan.ServicesUnchanged)
	sort.Strings(plan.AddonsUnchanged)
	sort.Strings(plan.CronsUnchanged)
	plan.Warnings = append(plan.Warnings, f.emptyEnv...)
	sort.Strings(plan.Warnings)
	sort.SliceStable(plan.Errors, func(i, j int) bool { return plan.Errors[i].Resource < plan.Errors[j].Resource })
	sort.Slice(plan.ExecChanges, func(i, j int) bool { return plan.ExecChanges[i].Resource < plan.ExecChanges[j].Resource })
	sort.Slice(plan.AdminChanges, func(i, j int) bool { return plan.AdminChanges[i].Resource < plan.AdminChanges[j].Resource })
	sort.SliceStable(plan.Changes, func(i, j int) bool { return plan.Changes[i].Resource < plan.Changes[j].Resource })
	sort.Strings(plan.ServicesToCreate)
	sort.Strings(plan.ServicesToUpdate)
	sort.Strings(plan.ServicesToDelete)
	sort.Strings(plan.AddonsToCreate)
	sort.Strings(plan.AddonsToUpdate)
	sort.Strings(plan.AddonsToDelete)
	sort.Strings(plan.CronsToCreate)
	sort.Strings(plan.CronsToUpdate)
	sort.Strings(plan.CronsToDelete)

	// prune gate: when the file does not opt into pruning, move every
	// would-be deletion out of the executed *ToDelete sets into the
	// advisory WouldDelete list.
	if !f.Prune {
		for _, n := range plan.ServicesToDelete {
			plan.WouldDelete = append(plan.WouldDelete, "service:"+n)
		}
		for _, n := range plan.AddonsToDelete {
			plan.WouldDelete = append(plan.WouldDelete, "addon:"+n)
		}
		for _, n := range plan.CronsToDelete {
			plan.WouldDelete = append(plan.WouldDelete, "cron:"+n)
		}
		sort.Strings(plan.WouldDelete)
		plan.ServicesToDelete = nil
		plan.AddonsToDelete = nil
		plan.CronsToDelete = nil
	}
	// Empty buckets encode as [] rather than null; the web plan view and
	// CLI JSON consumers iterate them unguarded.
	for _, b := range []*[]string{
		&plan.ServicesToCreate, &plan.ServicesToUpdate, &plan.ServicesToDelete,
		&plan.AddonsToCreate, &plan.AddonsToUpdate, &plan.AddonsToDelete,
		&plan.CronsToCreate, &plan.CronsToUpdate, &plan.CronsToDelete,
		&plan.ServicesUnchanged, &plan.AddonsUnchanged, &plan.CronsUnchanged,
		&plan.EnvironmentsToCreate, &plan.EnvironmentsToUpdate, &plan.EnvironmentsUnchanged,
	} {
		if *b == nil {
			*b = []string{}
		}
	}
	return plan, nil
}

// shortName strips the project prefix from a CR name. Service CRs
// are named "<project>-<service>"; the YAML uses the short form.
func shortName(project, full string) string {
	prefix := project + "-"
	if len(full) > len(prefix) && full[:len(prefix)] == prefix {
		return full[len(prefix):]
	}
	return full
}
