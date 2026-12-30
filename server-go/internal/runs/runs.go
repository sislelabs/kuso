// Package runs is the domain layer for KusoRun — one-shot task pods
// bound to a service's most-recent succeeded build image. Closes the
// "kuso doesn't have a kubectl exec for migrations" gap.
//
// The runs surface is intentionally small: create + list + get +
// cancel. There's no "edit" — a KusoRun is terminal-by-design. A
// retry is a new CR.
//
// The actual pod rendering lives in the helm chart (operator/
// helm-charts/kusorun); this package mints the CR and exposes the
// HTTP/CLI/MCP-facing surface. The helm-operator picks up the CR and
// emits the Job; kuso-server's poller (separate, follow-up commit)
// will watch terminal transitions and stamp run-phase annotations
// so the UI can render success/failure.
//
// Lifecycle annotations on .metadata.annotations:
//
//   kuso.sislelabs.com/run-phase        succeeded|failed|cancelled|running|pending
//   kuso.sislelabs.com/run-started-at   RFC3339
//   kuso.sislelabs.com/run-completed-at RFC3339
//   kuso.sislelabs.com/run-message      human-readable failure reason
//
// These mirror the KusoBuild annotation conventions so a future
// shared lifecycle helper can DRY both.

package runs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/audit"
	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
	"kuso/server/internal/releaserun"
)

// Sentinel errors map to HTTP status in the handler layer.
var (
	ErrNotFound = errors.New("runs: not found")
	ErrInvalid  = errors.New("runs: invalid")
	ErrConflict = errors.New("runs: conflict")
)

// managedSecretSource mirrors projects.managedSecretSource — the Source tag the
// server sets on env vars it enumerated from a service's kuso-managed
// <service>-secrets envFrom mount. Duplicated as a literal rather than imported
// to keep runs free of a dependency on the projects package for one string; the
// value is part of the CR's wire format, so it changes only with the API.
const managedSecretSource = "managed-secret"

// Service is the package façade. New from cmd/kuso-server.
type Service struct {
	Kube      *kube.Client
	Namespace string
	Logger    *slog.Logger

	// NSResolver lets a project that opts into a custom execution
	// namespace land its run CRs there. Same shape as builds.Service
	// and addons.Service; nil resolver = use the home namespace.
	NSResolver namespaceResolver

	// Notifier fans out run lifecycle events (started / succeeded /
	// failed) to Discord/webhooks via the dispatcher. Optional —
	// nil emitter is silent. Same shape builds.Service uses to
	// avoid an import cycle with notify.
	Notifier EventEmitter

	// LogArchive keeps run output past the pod. Nil keeps none.
	LogArchive LogArchive

	// Sources resolves a sandbox's checkout; nil refuses checkouts.
	Sources CloneSources
	// Sizes resolves pod-size presets for sandboxes; nil uses a default.
	Sizes SizeResolver
	// SandboxQuota is the most live sandboxes a project may have
	// (KUSO_SANDBOX_MAX_PER_PROJECT); 0 is DefaultSandboxQuota.
	SandboxQuota int
	// SandboxUserNS runs every sandbox in a user namespace
	// (KUSO_SANDBOX_USERNS).
	SandboxUserNS bool
	// Audit records sandbox expiry. Nil-safe.
	Audit *audit.Service
}

// namespaceResolver mirrors the interface in builds + addons.
// Kept as a local interface so this package doesn't import the
// concrete ProjectNamespaceResolver type from kube.
type namespaceResolver interface {
	NamespaceFor(ctx context.Context, project string) string
}

// EventEmitter mirrors notify.Dispatcher.Emit's signature without
// requiring an import on the notify package (which would invert the
// layering — notify subscribes to run events, runs shouldn't depend
// on the dispatcher's full surface).
//
// Adapter lives in cmd/kuso-server alongside the existing notify
// adapter used by builds.
//
// An error means nothing of a run's outcome was recorded; the poller emits it
// again. Events nothing retries never return one.
type EventEmitter interface {
	Emit(e RunEvent) error
}

// RunEvent is the wire shape the adapter forwards to notify.Event.
// Field-for-field maps onto notify.Event so the adapter is a
// straight assignment.
type RunEvent struct {
	Kind       string // "started" | "succeeded" | "failed"
	Project    string
	Service    string
	Env        string
	RunName    string
	Command    []string
	UserName   string // empty for system / api-triggered runs
	Message    string // only meaningful on "failed"
	DurationMs int64  // only meaningful on terminal events
}

func New(k *kube.Client, namespace string, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{Kube: k, Namespace: namespace, Logger: logger}
}

// CreateRunRequest is the body of POST /api/projects/{p}/services/{s}/runs
// and .../services/{s}/envs/{env}/runs.
// Trigger fields are server-stamped from request context (auth claims).
type CreateRunRequest struct {
	Command []string `json:"command"`
	// Environment names the env to run in, as everywhere else: "staging",
	// "preview-pr-7" or a CR name. Empty is production. Taken from the path,
	// never the body: a server from before it existed would ignore a body
	// field and run the command in production, but answers 404 to the path.
	Environment string `json:"-"`
	// AllowProductionData permits a run in a non-production env that uses
	// production's database.
	AllowProductionData bool `json:"allowProductionData,omitempty"`
	// Isolated refuses an env that reaches any production addon. Set for
	// tokens limited to environments; never read from the body.
	Isolated       bool     `json:"-"`
	Env            []EnvVar `json:"env,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	// Resources overrides the run container's requests/limits; nil keeps
	// the chart default. Quantities are validated by JSON decoding.
	Resources       *corev1.ResourceRequirements `json:"resources,omitempty"`
	TriggeredBy     string                       `json:"-"`
	TriggeredByUser string                       `json:"-"`
}

// requestsDefaultToLimits sets the request of each resource given only a
// limit to that limit. Left unset, the chart's default request (128Mi,
// 100m) was merged in, and a smaller limit made the Job invalid: the run
// never started and never failed.
func requestsDefaultToLimits(in *corev1.ResourceRequirements) (*corev1.ResourceRequirements, error) {
	out := in.DeepCopy()
	for section, list := range map[string]corev1.ResourceList{"requests": out.Requests, "limits": out.Limits} {
		if q, ok := list[corev1.ResourceMemory]; ok {
			if err := kube.CheckMemoryQuantity(q.String()); err != nil {
				return nil, fmt.Errorf("%w: resources.%s.memory %v", ErrInvalid, section, err)
			}
		}
	}
	for name, limit := range out.Limits {
		if _, ok := out.Requests[name]; !ok {
			if out.Requests == nil {
				out.Requests = corev1.ResourceList{}
			}
			out.Requests[name] = limit
		}
	}
	for name, request := range out.Requests {
		if limit, ok := out.Limits[name]; ok && request.Cmp(limit) > 0 {
			return nil, fmt.Errorf("%w: resources: the %s request %s is above its limit %s", ErrInvalid, name, request.String(), limit.String())
		}
	}
	return out, nil
}

// EnvVar mirrors kube.KusoRunEnv on the wire. Kept here so the
// handler layer doesn't have to import kube for the JSON shape.
type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// runNameRE bounds the auto-generated CR name to safe chars. We
// derive `<project>-<service>-run-<unixmillis-base36>` and stamp
// that as the CR name.
var runNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,251}[a-z0-9]$`)

// Create mints a KusoRun CR for (project, service) with the supplied
// command + env overlay. Returns the freshly-created CR; the helm-
// operator's next reconcile renders the Job.
func (s *Service) Create(ctx context.Context, project, service string, req CreateRunRequest) (*kube.KusoRun, error) {
	if project == "" || service == "" {
		return nil, fmt.Errorf("%w: project and service required", ErrInvalid)
	}
	if len(req.Command) == 0 {
		return nil, fmt.Errorf("%w: command required", ErrInvalid)
	}
	for _, c := range req.Command {
		if c == "" {
			return nil, fmt.Errorf("%w: command argv must not contain empty strings", ErrInvalid)
		}
	}
	if _, err := redact.KeepArgv(req.Command, nil); err != nil {
		return nil, fmt.Errorf("%w: command %v", ErrInvalid, err)
	}
	if req.TimeoutSeconds < 0 || req.TimeoutSeconds > 86400 {
		return nil, fmt.Errorf("%w: timeoutSeconds out of range (1..86400)", ErrInvalid)
	}
	if req.TimeoutSeconds == 0 {
		req.TimeoutSeconds = 1800
	}
	var resources map[string]any
	if req.Resources != nil {
		if len(req.Resources.Claims) > 0 {
			return nil, fmt.Errorf("%w: resources.claims is not supported", ErrInvalid)
		}
		rr, err := requestsDefaultToLimits(req.Resources)
		if err != nil {
			return nil, err
		}
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(rr)
		if err != nil {
			return nil, fmt.Errorf("%w: resources: %v", ErrInvalid, err)
		}
		if len(m) > 0 {
			resources = m
		}
	}
	fqn := project + "-" + service
	name := genRunName(project, service)
	if !runNameRE.MatchString(name) {
		return nil, fmt.Errorf("internal: generated name %q does not satisfy CR naming", name)
	}
	ns := s.nsFor(ctx, project)
	// Snapshotting image + envFromSecrets + placement at create time (not
	// reconcile time) means a build that lands while the run is in-flight
	// doesn't switch the run to a new image mid-task.
	envCR, err := s.ResolveEnv(ctx, project, service, req.Environment)
	if err != nil {
		return nil, err
	}
	if err := s.checkEnv(ctx, ns, envCR, req); err != nil {
		return nil, err
	}
	// An env-group's env lives on the group's clone of the service.
	fqn = envCR.Spec.Service
	// Seed the run's env with the service's own plain env vars, THEN apply the
	// caller's --env overlay on top (overlay wins). This makes `kuso run` see the
	// same configured env (DATABASE_URL aliases, app URLs, feature flags, …) the
	// real pods do — its documented contract ("Env overlays on top of the
	// service's resolved env") and what migration/seed/script tasks expect.
	typed := newInputs(name)
	command := typed.command(req.Command)
	envOverlay := typed.env(mergeRunEnv(envCR.Spec.EnvVars, req.Env), req.Env)
	if envCR.Spec.Image == nil || envCR.Spec.Image.Tag == "" {
		return nil, fmt.Errorf("%w: %s env has no image yet — wait for first deploy", ErrInvalid, envLabel(envCR))
	}
	// Egress follows the parent service so the run pod gets the same
	// NetworkPolicy egress labels as the service's pods. Prefer the
	// service spec; fall back to the env's mirror; fail closed (private)
	// if neither is readable — a private service's run must never gain
	// internet egress because of a transient read error.
	privateEgress, platformAPIEgress := envCR.Spec.PrivateEgress, envCR.Spec.PlatformAPIEgress
	if svc, serr := s.Kube.GetOwnedService(ctx, ns, project, fqn); serr == nil && svc != nil {
		privateEgress, platformAPIEgress = svc.Spec.PrivateEgress, svc.Spec.PlatformAPIEgress
	} else if !apierrors.IsNotFound(serr) {
		privateEgress, platformAPIEgress = true, false
	}
	if !kube.IsProductionEnv(envCR) {
		// Never more egress than the env's own pods.
		privateEgress = privateEgress || envCR.Spec.PrivateEgress
		platformAPIEgress = platformAPIEgress && envCR.Spec.PlatformAPIEgress
	}
	run := &kube.KusoRun{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "application.kuso.sislelabs.com/v1alpha1",
			Kind:       "KusoRun",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kuso-server",
				"app.kubernetes.io/component":  "kusorun",
				kube.LabelProject:              project,
				kube.LabelService:              fqn,
				labelRunPhase:                  "pending",
			},
			Annotations: map[string]string{
				"kuso.sislelabs.com/run-phase":      "pending",
				"kuso.sislelabs.com/run-started-at": time.Now().UTC().Format(time.RFC3339),
				AnnRunEnv:                           envCR.Name,
				AnnRunEnvLabel:                      envLabel(envCR),
			},
			OwnerReferences: runOwners(envCR),
		},
		Spec: kube.KusoRunSpec{
			Project:           project,
			Service:           fqn,
			Command:           command,
			Env:               envOverlay,
			WaitScript:        kube.CurrentWaitScript,
			Image:             envCR.Spec.Image,
			EnvFromSecrets:    envCR.Spec.EnvFromSecrets,
			Placement:         envCR.Spec.Placement,
			PrivateEgress:     privateEgress,
			PlatformAPIEgress: platformAPIEgress,
			EnvScope:          envCR.Spec.EnvScope,
			SecurityContext:   envCR.Spec.SecurityContext,
			Resources:         resources,
			TimeoutSeconds:    req.TimeoutSeconds,
			TriggeredBy:       req.TriggeredBy,
			TriggeredByUser:   req.TriggeredByUser,
		},
	}
	run.Annotations = kube.WithUnsetMounts(run.Annotations, envCR)
	if !slices.Equal(command, req.Command) {
		shown, err := json.Marshal(redact.Argv(req.Command))
		if err != nil {
			return nil, fmt.Errorf("encode command: %w", err)
		}
		run.Annotations[AnnRunCommand] = string(shown)
	}
	out, err := s.createWithInputs(ctx, ns, run, typed)
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("%w: run %s already exists", ErrConflict, name)
		}
		return nil, fmt.Errorf("create run: %w", err)
	}
	s.Logger.Info("runs: created",
		"name", name, "project", project, "service", service,
		"timeoutSeconds", req.TimeoutSeconds, "command", strings.Join(redact.Argv(req.Command), " "))
	if s.Notifier != nil {
		_ = s.Notifier.Emit(RunEvent{
			Kind:     "started",
			Project:  project,
			Service:  serviceShort(project, fqn),
			Env:      envLabel(envCR),
			RunName:  name,
			Command:  req.Command,
			UserName: req.TriggeredByUser,
		})
	}
	return out, nil
}

const (
	// AnnRunEnv is the env CR a run was created from, AnnRunEnvLabel its
	// env label. Runs from before they existed ran in production.
	AnnRunEnv      = "kuso.sislelabs.com/run-env"
	AnnRunEnvLabel = "kuso.sislelabs.com/run-env-label"
)

// EnvOf is the name of the env CR run was created from.
func EnvOf(run *kube.KusoRun) string {
	if n := run.Annotations[AnnRunEnv]; n != "" {
		return n
	}
	return run.Spec.Service + "-production"
}

// ResolveEnv finds the env a run naming env executes in; empty is the
// service's production env.
func (s *Service) ResolveEnv(ctx context.Context, project, service, env string) (*kube.KusoEnvironment, error) {
	ns := s.nsFor(ctx, project)
	if env != "" {
		e, err := s.Kube.ResolveServiceEnv(ctx, ns, project, service, env)
		if errors.Is(err, kube.ErrEnvNotFound) {
			return nil, fmt.Errorf("%w: environment %q of service %s/%s", ErrNotFound, env, project, service)
		}
		if err != nil {
			return nil, fmt.Errorf("resolve env: %w", err)
		}
		return e, nil
	}
	// Owned lookup: in the shared namespace "<project>-<service>-production"
	// can name another project's env (project "a" service "b-c" vs project
	// "a-b" service "c"), and the run would inherit its image and secrets.
	fqn := project + "-" + service
	e, err := s.Kube.HomeEnvOf(ctx, ns, project, fqn)
	if err != nil {
		if kube.IsNotFoundOrNotOwned(err) {
			return nil, fmt.Errorf("%w: production env %s-production not found — deploy the service before adding runs", ErrInvalid, fqn)
		}
		return nil, fmt.Errorf("lookup production env: %w", err)
	}
	return e, nil
}

// RunEnv finds the env an existing run was created from.
func (s *Service) RunEnv(ctx context.Context, project, name string) (*kube.KusoEnvironment, error) {
	run, err := s.Get(ctx, project, name)
	if err != nil {
		return nil, err
	}
	e, err := s.Kube.GetOwnedEnv(ctx, s.nsFor(ctx, project), project, run.Spec.Service, EnvOf(run))
	if err != nil {
		return nil, fmt.Errorf("env of run %s: %w", name, err)
	}
	return e, nil
}

// checkEnv refuses envs a run would be unsafe in.
func (s *Service) checkEnv(ctx context.Context, ns string, env *kube.KusoEnvironment, req CreateRunRequest) error {
	if env.DeletionTimestamp != nil {
		return fmt.Errorf("%w: environment %s is being deleted", ErrConflict, envLabel(env))
	}
	if kube.IsProductionEnv(env) {
		return nil
	}
	probe := *env
	if probe.Labels[kube.LabelEnv] == "" {
		probe.Labels = map[string]string{kube.LabelEnv: envLabel(env)}
	}
	hits, err := releaserun.ProductionAddons(ctx, s.Kube, ns, &probe, req.Isolated, func(kind string) bool {
		if req.Isolated {
			return kind == "mailpit"
		}
		return !releaserun.IsDatabaseKind(kind)
	})
	if err != nil {
		return fmt.Errorf("check production data: %w", err)
	}
	if len(hits) == 0 || (req.AllowProductionData && !req.Isolated) {
		return nil
	}
	if req.Isolated {
		return fmt.Errorf("%w: environment %s uses production's %s, which this API token may not reach", ErrConflict, envLabel(env), strings.Join(hits, ", "))
	}
	return fmt.Errorf("%w: environment %s uses production's %s, so the command would run against production data; give the environment its own copy, or set allowProductionData (kuso run --allow-production-data) if that is what you want", ErrConflict, envLabel(env), strings.Join(hits, ", "))
}

// envLabel is the env's user-facing name.
func envLabel(e *kube.KusoEnvironment) string {
	if l := e.Labels[kube.LabelEnv]; l != "" {
		return l
	}
	if suffix, ok := strings.CutPrefix(e.Name, e.Spec.Service+"-"); ok {
		return suffix
	}
	return e.Name
}

// runOwners ties a run to its env, so closing a PR or deleting a staging
// env also stops what still runs in it. Production runs stay unowned: their
// history outlives a service's env.
func runOwners(e *kube.KusoEnvironment) []metav1.OwnerReference {
	if kube.IsProductionEnv(e) || e.UID == "" {
		return nil
	}
	return []metav1.OwnerReference{kube.OwnerRefForEnvironment(e)}
}

// ListInEnv is List limited to the runs created from env.
func (s *Service) ListInEnv(ctx context.Context, project string, env *kube.KusoEnvironment) ([]kube.KusoRun, error) {
	all, err := s.List(ctx, project, strings.TrimPrefix(env.Spec.Service, project+"-"))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(r kube.KusoRun) bool { return EnvOf(&r) != env.Name }), nil
}

// List returns every KusoRun for a project (and optionally one
// service), newest-first by creationTimestamp.
func (s *Service) List(ctx context.Context, project, service string) ([]kube.KusoRun, error) {
	ns := s.nsFor(ctx, project)
	runs, err := s.Kube.ListProjectRuns(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	want := project
	wantFQN := ""
	if service != "" {
		wantFQN = project + "-" + service
	}
	out := make([]kube.KusoRun, 0, len(runs))
	for _, r := range runs {
		if r.Spec.Project != want || r.IsSandbox() {
			continue
		}
		if wantFQN != "" && r.Spec.Service != wantFQN {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b kube.KusoRun) int {
		return cmp.Or(b.CreationTimestamp.Compare(a.CreationTimestamp.Time), cmp.Compare(b.Name, a.Name))
	})
	return out, nil
}

// runOwnedByProject reports whether a fetched run CR actually belongs
// to project. Run CR names are semi-predictable ("<project>-<service>-
// <ts>"), so a caller authorized for one project could name another
// project's run directly. Get/Cancel/Delete fetch by the raw {run}
// name with no derivation, so only the fetched CR's spec.project (or,
// for older CRs, its project label) can prove ownership. Mirrors
// addonOwnedByProject / cronOwnedByProject.
func runOwnedByProject(r *kube.KusoRun, project string) bool {
	if r == nil {
		return false
	}
	if r.Spec.Project != "" {
		return r.Spec.Project == project
	}
	return r.Labels[kube.LabelProject] == project
}

// Get returns one KusoRun by name. NotFound surfaces ErrNotFound
// so the handler layer can map to 404 cleanly. A run that exists but
// belongs to another project returns ErrNotFound too — same as a
// missing run, so cross-tenant existence isn't leaked.
func (s *Service) Get(ctx context.Context, project, name string) (*kube.KusoRun, error) {
	ns := s.nsFor(ctx, project)
	r, err := s.Kube.GetKusoRun(ctx, ns, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: run %s", ErrNotFound, name)
		}
		return nil, fmt.Errorf("get run: %w", err)
	}
	if !runOwnedByProject(r, project) || r.IsSandbox() {
		return nil, fmt.Errorf("%w: run %s", ErrNotFound, name)
	}
	return r, nil
}

// Cancel marks a pending/running run as cancelled and deletes its
// underlying Job. Idempotent: cancelling an already-terminal run
// is an ErrInvalid (mirrors builds.Cancel semantics).
func (s *Service) Cancel(ctx context.Context, project, name string) error {
	if name == "" {
		return fmt.Errorf("%w: empty run name", ErrInvalid)
	}
	ns := s.nsFor(ctx, project)
	r, err := s.Kube.GetKusoRun(ctx, ns, name)
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: run %s", ErrNotFound, name)
	}
	if err != nil {
		return fmt.Errorf("get run: %w", err)
	}
	// Ownership guard: run names are semi-predictable, so verify the
	// fetched CR actually belongs to this project before cancelling.
	// 404 on mismatch (no existence leak).
	if !runOwnedByProject(r, project) || r.IsSandbox() {
		return fmt.Errorf("%w: run %s", ErrNotFound, name)
	}
	phase := r.Annotations["kuso.sislelabs.com/run-phase"]
	switch phase {
	case "succeeded", "failed", "cancelled":
		return fmt.Errorf("%w: run %s already in phase %q", ErrInvalid, name, phase)
	}
	if pods, perr := s.runPods(ctx, ns, name); perr != nil {
		s.Logger.Warn("runs: output of cancelled run not kept", "err", perr, "run", name)
	} else if aerr := s.archiveOutput(ctx, ns, r, pods, "cancelled"); aerr != nil {
		s.Logger.Warn("runs: output of cancelled run not kept", "err", aerr, "run", name)
	}
	// Patch the CR's annotations + flip spec.done so the helm chart
	// renders zero objects on the next reconcile. Same shape the
	// builds Cancel path uses.
	now := time.Now().UTC().Format(time.RFC3339)
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"labels": map[string]any{labelRunPhase: "cancelled"},
			"annotations": map[string]any{
				annRunPhase: "cancelled", annRunCompletedAt: now, annRunMessage: "cancelled by user", annInputs: inputsCleared,
			},
		},
		"spec": blankedSpec(r),
	})
	if err != nil {
		return fmt.Errorf("encode patch: %w", err)
	}
	if _, perr := s.Kube.Dynamic.Resource(kube.GVRRuns).Namespace(ns).
		Patch(ctx, name, "application/merge-patch+json", patch, metav1.PatchOptions{}); perr != nil {
		return fmt.Errorf("patch run cancelled: %w", perr)
	}
	// Delete the underlying Job. The chart names it the same as the
	// CR. Background propagation cleans up the pod. NotFound is fine
	// (Job hadn't materialised yet, or was already cleaned).
	bg := metav1.DeletePropagationBackground
	if jerr := s.Kube.Clientset.BatchV1().Jobs(ns).Delete(ctx, name, metav1.DeleteOptions{
		PropagationPolicy: &bg,
	}); jerr != nil && !apierrors.IsNotFound(jerr) {
		s.Logger.Warn("runs: delete cancelled job", "err", jerr, "run", name)
	}
	if err := s.dropInputs(ctx, ns, name); err != nil {
		s.Logger.Warn("runs: cancelled", "run", name, "err", err)
	}
	return nil
}

// Delete removes a terminal KusoRun CR. Refuses to delete an
// in-flight run (caller should Cancel first). Used for cleanup of
// old audit-trail entries.
func (s *Service) Delete(ctx context.Context, project, name string) error {
	r, err := s.Get(ctx, project, name)
	if err != nil {
		return err
	}
	phase := r.Annotations["kuso.sislelabs.com/run-phase"]
	switch phase {
	case "succeeded", "failed", "cancelled":
		// fine
	default:
		return fmt.Errorf("%w: run %s is %s — Cancel before Delete", ErrInvalid, name, phase)
	}
	ns := s.nsFor(ctx, project)
	if err := s.Kube.DeleteKusoRun(ctx, ns, name); err != nil {
		return fmt.Errorf("delete run: %w", err)
	}
	return nil
}

// nsFor mirrors the helper in builds.Service.
func (s *Service) nsFor(ctx context.Context, project string) string {
	if s.NSResolver == nil || project == "" {
		return s.Namespace
	}
	return s.NSResolver.NamespaceFor(ctx, project)
}

// genRunName is the CR name of a new run: short, time-ordered, and
// different for two runs started in the same millisecond.
//
// The CR name is also the helm release name, so it must fit
// kube.MaxReleaseNameLen; a long project+service prefix is cut and a hash
// of the full prefix appended so distinct services stay distinct.
func genRunName(project, service string) string {
	return genName(project+"-"+service, "-run-")
}

// mergeRunEnv builds the run's env: the service's own env vars first (both plain
// key/value AND valueFrom aliases), then the caller's --env overlay on top
// (overlay wins on name collision, and preserves declaration order).
//
// valueFrom vars (a service's ${{ }} secretKeyRef/configMapKeyRef aliases, e.g.
// `DATABASE_URI: ${{ db.DATABASE_URL }}`) are CARRIED, not skipped: they resolve
// against the same Secrets the run mounts via EnvFromSecrets, so the run sees the
// SAME resolved env the real pods do. Previously they were dropped on the theory
// that "addon vars arrive via envFromSecrets" — true for the RAW key (DATABASE_URL)
// but NOT for a differently-named alias (DATABASE_URI), which then vanished from
// the run and broke seeds/migrations that read the aliased name. An --env overlay
// (plain value) always wins over a service var of the same name, clearing its
// ValueFrom (kube forbids value + valueFrom on one var).
//
// managed-secret entries are SKIPPED. Those are server-set display hints
// enumerated from the kuso-managed <service>-secrets envFrom mount (see
// projects.mergeManagedSecretKeys): Source="managed-secret", empty Value, no
// ValueFrom. The run already mounts that Secret via EnvFromSecrets, and an
// explicit env entry OUTRANKS envFrom in kube — so carrying the placeholder
// would pin the var to "" and hide the real secret. Symptom when this
// regressed: `kuso secret set` reported success and the spec showed
// source=managed-secret, but `kuso run … -- echo $KEY` kept printing the old
// or empty value, making a correctly-stored secret look unsaved.
func mergeRunEnv(serviceVars []kube.KusoEnvVar, overlay []EnvVar) []kube.KusoRunEnv {
	out := make([]kube.KusoRunEnv, 0, len(serviceVars)+len(overlay))
	idx := make(map[string]int, len(serviceVars)+len(overlay))
	for _, e := range serviceVars {
		if e.Name == "" {
			continue
		}
		// Placeholder with no value of its own — let envFrom supply it.
		if e.Source == managedSecretSource && e.Value == "" && e.ValueFrom == nil {
			continue
		}
		idx[e.Name] = len(out)
		out = append(out, kube.KusoRunEnv{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom})
	}
	for _, e := range overlay {
		if e.Name == "" {
			continue
		}
		if i, ok := idx[e.Name]; ok {
			// Overlay is a plain value — it replaces the service var entirely,
			// including any ValueFrom (value + valueFrom can't coexist).
			out[i].Value = e.Value
			out[i].ValueFrom = nil
			continue
		}
		idx[e.Name] = len(out)
		out = append(out, kube.KusoRunEnv{Name: e.Name, Value: e.Value})
	}
	return out
}

// base36 is a tiny encoder so we don't pull in math/big for an
// 8-character ID.
func base36(n int64) string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	if n == 0 {
		return "0"
	}
	out := ""
	for n > 0 {
		out = string(alphabet[n%36]) + out
		n /= 36
	}
	return out
}

func fromUnstructured(obj map[string]any, out any) error {
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, out); err != nil {
		return fmt.Errorf("decode run: %w", err)
	}
	return nil
}
