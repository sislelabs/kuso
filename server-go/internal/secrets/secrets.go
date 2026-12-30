// Package secrets manages the per-service Kubernetes Secrets that
// envFromSecrets entries on KusoEnvironments point at.
//
// Two scopes:
//   - shared:  <project>-<service>-secrets, mounted on EVERY env of
//     the service. env="" or absent.
//   - per-env: <project>-<service>-<env-sanitised>-secrets, mounted
//     only on that env. Per-env values OVERRIDE shared
//     (envFrom mounts shared first, per-env second).
//
// The race-free patch logic in setKey/removeKey is the landmine —
// any change to this file MUST keep the merge-patch (set) and
// json-patch-with-test (remove) shapes intact, or concurrent writes
// will silently lose data.
package secrets

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// Service is the entrypoint for secret operations. Construct with New
// after the projects.Service is wired so we can reuse its Get/List
// helpers via dependency injection rather than re-implementing.
//
// NSResolver, when set, lets us route per-project Secrets into the
// project's execution namespace (KusoProject.spec.namespace). Nil
// resolver = always use the home Namespace (single-tenant default).
type Service struct {
	Kube       *kube.Client
	Namespace  string
	NSResolver *kube.ProjectNamespaceResolver

	// serviceLocks serializes SetKey/UnsetKey calls per (project,
	// service) so the read-then-attach sequence inside
	// upsertKey + attachToEnv can't race a concurrent unset of the
	// same key (B2.4 from v0.17.0 audit). Without this lock,
	// attachToEnv read a stale envFromSecrets snapshot and the
	// PATCH could re-add a secret name that was just detached, or
	// drop a name that was just attached.
	//
	// The lock is intentionally NOT shared with projects.Service:
	// per-secret writes are short and an outer projects lock would
	// deadlock when the secret op is called from within an existing
	// project lock holder.
	serviceLocksMu sync.Mutex
	serviceLocks   map[string]*sync.Mutex

	// OnKeyChanged runs after a service- or env-scoped key is set or
	// unset. Wired to projects.ResyncServiceSharedKey: a subscribed shared
	// key is an inline secretKeyRef on the env, and inline env beats
	// envFrom, so the scoped value only reaches the pod once the env is
	// re-resolved (ISO-2). nil = no resync (tests).
	OnKeyChanged func(ctx context.Context, project, service, key string) error

	// CheckUnset may refuse to remove a service-wide key. Wired to
	// projects.CheckSecretKeyUnused. nil = always allowed.
	CheckUnset func(ctx context.Context, project, service, key string) error
}

// New constructs a Service. namespace defaults to "kuso".
func New(k *kube.Client, namespace string) *Service {
	if namespace == "" {
		namespace = "kuso"
	}
	return &Service{
		Kube:         k,
		Namespace:    namespace,
		serviceLocks: map[string]*sync.Mutex{},
	}
}

// lockService returns the per-(project, service) mutex used to
// serialize attach/detach sequences. Held only across the
// upsertKey→attachToEnv→bumpRev path (and the mirror for unset) so
// callers don't need to know it exists.
func (s *Service) lockService(project, service string) *sync.Mutex {
	key := project + "/" + service
	s.serviceLocksMu.Lock()
	defer s.serviceLocksMu.Unlock()
	if s.serviceLocks == nil {
		s.serviceLocks = map[string]*sync.Mutex{}
	}
	mu, ok := s.serviceLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		s.serviceLocks[key] = mu
	}
	return mu
}

// nsFor returns the execution namespace for project. Falls back to the
// home Namespace when no resolver is wired or the project is empty.
func (s *Service) nsFor(ctx context.Context, project string) string {
	if s.NSResolver == nil || project == "" {
		return s.Namespace
	}
	return s.NSResolver.NamespaceFor(ctx, project)
}

// Errors mirroring the projects package — handlers map them to HTTP codes.
var (
	ErrNotFound = errors.New("secrets: not found")
	ErrInvalid  = errors.New("secrets: invalid")
)

// serviceCRName resolves the KusoService CR name for (project, service).
// It tolerates a pre-qualified service name (already prefixed with
// "<project>-") the same way projects.serviceCRName does — so the
// ownership check below is the ONLY thing standing between a caller and
// a sibling project's Secret when project names overlap.
func serviceCRName(project, service string) string {
	return kube.ServiceFQN(project, service)
}

// serviceOwnedByProject reports whether a fetched KusoService CR
// actually belongs to project. Mirrors projects.serviceOwnedByProject:
// the Secret name is derived by raw concatenation of (project, service),
// so with overlapping project names ("foo" vs "foo-bar") a foo-authorized
// caller passing service="bar-svc" resolves to the CR/Secret name
// "foo-bar-svc" which collides with project "foo-bar"'s service "svc".
// Only the fetched CR's spec.project (or, for older CRs, its project
// label) can disambiguate.
func serviceOwnedByProject(svc *kube.KusoService, project string) bool {
	if svc == nil {
		return false
	}
	if svc.Spec.Project != "" {
		return svc.Spec.Project == project
	}
	return svc.Labels[kube.LabelProject] == project
}

// requireOwnedService verifies that {service} exists AND belongs to
// {project} before any Secret name derived from (project, service) is
// read, written, or deleted. Returns ErrNotFound — same as a missing
// service — on both absence and cross-project ownership mismatch, so a
// caller can't probe another project's service names via the Secret API.
//
// This is the security invariant the per-service Secret routes depend
// on: the Secret name is <project>-<service>-secrets built by raw
// concatenation, which collides across overlapping project names. The
// real ownership fact lives on the KusoService CR, so we check it there.
func (s *Service) requireOwnedService(ctx context.Context, project, service string) error {
	_, err := s.ownedService(ctx, project, service)
	return err
}

// requireWritableService also refuses a service whose copy under another
// name is already in use.
func (s *Service) requireWritableService(ctx context.Context, project, service string) error {
	svc, err := s.ownedService(ctx, project, service)
	if err != nil || svc == nil {
		return err
	}
	return kube.ServiceWritable(svc)
}

func (s *Service) ownedService(ctx context.Context, project, service string) (*kube.KusoService, error) {
	// No kube client (e.g. a Service built without CR access in a unit
	// test) → nothing to verify against; the caller is responsible for
	// wiring one in production. Fail closed only when we CAN check.
	if s == nil || s.Kube == nil {
		return nil, nil
	}
	ns := s.nsFor(ctx, project)
	svc, err := s.Kube.GetKusoService(ctx, ns, serviceCRName(project, service))
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
		}
		return nil, fmt.Errorf("get service %s/%s: %w", project, service, err)
	}
	if !serviceOwnedByProject(svc, project) {
		return nil, fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
	}
	return svc, nil
}

// Name returns the per-scope Secret name. env=="" produces the
// service-scoped shared name, otherwise the env-scoped name. Delegates
// to the kube package so the naming + env-name sanitization has a
// single implementation shared with addons.RefreshEnvSecrets.
func Name(project, service, env string) string {
	if env == "" {
		return kube.ServiceSecretName(project, service)
	}
	return kube.EnvSecretName(project, service, env)
}

// ListKeys returns the keys (NOT values) stored in the secret for the
// given scope, or nil if the secret doesn't exist yet.
func (s *Service) ListKeys(ctx context.Context, project, service, env string) ([]string, error) {
	service, env = s.target(ctx, project, service, env)
	if err := s.requireOwnedService(ctx, project, service); err != nil {
		return nil, err
	}
	ns := s.nsFor(ctx, project)
	name, envCR, err := s.scopedSecret(ctx, ns, project, service, env)
	if errors.Is(err, ErrNotFound) {
		// Unknown env (the UI asks for the selected scope) or a name that
		// resolves to another project's Secret: this scope has no keys.
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	names, err := s.listedLayers(ctx, ns, project, envCR)
	if err != nil {
		return nil, err
	}
	if names == nil {
		names = []string{name}
	}
	keys := map[string]bool{}
	for _, n := range names {
		sec, err := s.read(ctx, ns, n)
		if err != nil {
			return nil, err
		}
		if sec != nil {
			for k := range sec.Data {
				keys[k] = true
			}
		}
	}
	out := make([]string, 0, len(keys))
	for k := range keys {
		out = append(out, k)
	}
	return out, nil
}

// kube.AnnGeneratedPrefix marks a shared-scope secret key as kuso-generated
// (via a kuso.yaml `{ generate: KIND }` directive) so config-as-code
// Export can re-emit the `{generate}` form instead of dropping the key
// (the value lives only in the Secret, never on the service CR). The
// annotation key is kube.AnnGeneratedPrefix+<KEY>; its value is the kind
// (e.g. "hex32"). A value set by hand, or removed, loses it.

// MarkGenerated records on the SHARED per-service Secret that `key` was
// minted from a `{ generate: kind }` directive. Idempotent merge-patch
// of a single annotation; safe to call right after SetKey. A no-op-safe
// failure path: if the Secret doesn't exist yet the patch 404s and we
// return the error so the caller can surface it (SetKey runs first, so
// in practice the Secret always exists by now).
func (s *Service) MarkGenerated(ctx context.Context, project, service, key, kind string) error {
	ns := s.nsFor(ctx, project)
	name := Name(project, service, "")
	anno := kube.AnnGeneratedPrefix + key
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, anno, kind)
	_, err := s.Kube.Clientset.CoreV1().Secrets(ns).
		Patch(ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("mark generated %s on %s: %w", key, name, err)
	}
	return nil
}

// GeneratedKinds returns key→kind for every shared-scope secret key that
// MarkGenerated tagged. Empty when the Secret or its annotations are
// absent. Used by config-as-code Export to reconstruct `{generate}`.
func (s *Service) GeneratedKinds(ctx context.Context, project, service string) (map[string]string, error) {
	out := map[string]string{}
	// No clientset (e.g. a kube.Client built without secret access) → no
	// markers to recover; degrade gracefully rather than panic.
	if s == nil || s.Kube == nil || s.Kube.Clientset == nil {
		return out, nil
	}
	sec, err := s.read(ctx, s.nsFor(ctx, project), Name(project, service, ""))
	if err != nil {
		return nil, err
	}
	if sec == nil {
		return out, nil
	}
	for a, kind := range sec.Annotations {
		if strings.HasPrefix(a, kube.AnnGeneratedPrefix) {
			out[strings.TrimPrefix(a, kube.AnnGeneratedPrefix)] = kind
		}
	}
	return out, nil
}

// SetKey upserts a single (key, value) into the scoped Secret without
// touching other keys. Concurrent SetKey calls for *different* keys MUST
// NOT lose updates — this is verified by the resilience-sweep probes.
//
// Path: try merge-patch with body {"data":{"<key>":"<base64>"}}; on 404
// (Secret doesn't exist yet), Create with just this one key.
//
// On success the scoped Secret is also attached to its env's
// envFromSecrets (idempotent) and spec.secretsRev is bumped so the
// helm-operator rolls the Deployment.
// SetOptions controls SetKey behavior. Force=true bypasses the
// shadow guard (see CheckServiceSetShadow) — use when the caller
// has explicitly accepted that this service-scoped value will
// override a project-shared value of the same name. Usually the
// user wants exactly that (per-service override is a legitimate
// pattern), but surfacing the conflict prevents accidentally
// diverging values.
type SetOptions struct {
	Force bool
}

// SetKey is the legacy entry point — calls SetKeyOpts with Force=true
// so existing callers (env-group clone, github webhook flows, etc.)
// don't break. New external callers (HTTP handler, CLI) should use
// SetKeyOpts so the shadow guard can fire.
func (s *Service) SetKey(ctx context.Context, project, service, env, key, value string) error {
	return s.SetKeyOpts(ctx, project, service, env, key, value, SetOptions{Force: true})
}

// SetKeyOpts upserts (key, value) into the scoped Secret with
// optional shadow detection. When opts.Force is false and the
// project-shared Secret already holds the same key, returns a
// *ShadowedError so the caller can surface the conflict to the
// user before silently diverging values.
func (s *Service) SetKeyOpts(ctx context.Context, project, service, env, key, value string, opts SetOptions) error {
	service, env = s.target(ctx, project, service, env)
	owed, err := s.setKey(ctx, project, service, env, key, value, opts)
	if err != nil {
		return err
	}
	if err := s.keyChanged(ctx, project, service, key); err != nil {
		return err
	}
	return s.settle(ctx, project, service, owed)
}

// owedRoll is the roll a write left on the Secret name, mounted by env (nil:
// by every env of the service). detached: it held no key any more.
type owedRoll struct {
	kube.SecretRoll
	name     string
	env      *kube.KusoEnvironment
	detached bool
}

// settle finishes a write whose pods have been restarted. The mark it can't
// remove only costs another restart when the write is repeated.
func (s *Service) settle(ctx context.Context, project, service string, owed owedRoll) error {
	if !owed.Owed() {
		return nil
	}
	mu := s.lockService(project, service)
	mu.Lock()
	defer mu.Unlock()
	ns := s.nsFor(ctx, project)
	if err := s.Kube.SettleSecretRolls(ctx, ns, project, service, owed.name, owed.SecretRoll); err != nil {
		slog.WarnContext(ctx, "secrets: restart mark stays", "project", project, "secret", owed.name, "err", err)
	}
	// Another replica may have set a key in the Secret unsetKey detached,
	// and found it still attached just before.
	if !owed.detached {
		return nil
	}
	sec, err := s.read(ctx, ns, owed.name)
	if err != nil || sec == nil || len(sec.Data) == 0 {
		return err
	}
	if owed.env != nil {
		return s.attachToEnv(ctx, ns, owed.env.Name, owed.name)
	}
	return s.attachToAllEnvs(ctx, project, service, owed.name)
}

func (s *Service) keyChanged(ctx context.Context, project, service, key string) error {
	if s.OnKeyChanged == nil {
		return nil
	}
	if err := s.OnKeyChanged(ctx, project, service, key); err != nil {
		return fmt.Errorf("%s was written but its envs were not re-resolved, retry the write: %w", key, err)
	}
	return nil
}

func (s *Service) setKey(ctx context.Context, project, service, env, key, value string, opts SetOptions) (owedRoll, error) {
	if key == "" {
		return owedRoll{}, fmt.Errorf("%w: key is required", ErrInvalid)
	}
	if err := kube.CheckSecretKey(key); err != nil {
		return owedRoll{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := s.requireWritableService(ctx, project, service); err != nil {
		return owedRoll{}, err
	}
	ns := s.nsFor(ctx, project)
	if !opts.Force {
		shadow, _ := CheckServiceSetShadow(ctx, s.Kube, project, ns, key)
		if shadow != nil {
			return owedRoll{}, shadow
		}
	}
	// Serialize the upsert→attach→bumpRev sequence per (project,
	// service). Without this lock the attach step reads a stale
	// envFromSecrets snapshot if another SetKey/UnsetKey landed
	// between our upsertKey and attachToEnv (B2.4 audit finding).
	mu := s.lockService(project, service)
	mu.Lock()
	defer mu.Unlock()

	name, envCR, err := s.scopedSecret(ctx, ns, project, service, env)
	if err != nil {
		return owedRoll{}, err
	}
	if err := kube.EnvWritable(envCR); err != nil {
		return owedRoll{}, err
	}
	s.Kube.KeepSecretValues(ctx, ns, project, service)
	roll, err := s.upsertKey(ctx, ns, project, name, key, value)
	if err != nil {
		return owedRoll{}, err
	}
	s.Kube.RecordLiveSecret(ctx, ns, project, service, name)
	if envCR != nil {
		err = s.attachToEnv(ctx, ns, envCR.Name, name)
	} else {
		err = s.attachToAllEnvs(ctx, project, service, name)
	}
	if err != nil {
		return owedRoll{}, err
	}
	owed := owedRoll{SecretRoll: roll, name: name, env: envCR}
	if !roll.Owed() {
		return owed, nil
	}
	return owed, s.roll(ctx, project, service, owed)
}

func (s *Service) roll(ctx context.Context, project, service string, owed owedRoll) error {
	if owed.env != nil {
		return s.rollEnv(ctx, s.nsFor(ctx, project), owed.env)
	}
	return s.bumpRev(ctx, project, service, "")
}

// UnsetKey removes a single key from the scoped Secret. Returns
// ErrNotFound if the key wasn't present, unless an earlier UnsetKey of it
// stopped before every pod was restarted: that one is finished. If removing
// it leaves the Secret empty, the Secret itself is deleted and detached from
// envs.
func (s *Service) UnsetKey(ctx context.Context, project, service, env, key string) error {
	service, env = s.target(ctx, project, service, env)
	if env == "" && s.CheckUnset != nil {
		if err := s.CheckUnset(ctx, project, service, key); err != nil {
			return err
		}
	}
	owed, err := s.unsetKey(ctx, project, service, env, key)
	if err != nil {
		return err
	}
	if err := s.keyChanged(ctx, project, service, key); err != nil {
		return err
	}
	return s.settle(ctx, project, service, owed)
}

func (s *Service) unsetKey(ctx context.Context, project, service, env, key string) (owedRoll, error) {
	if key == "" {
		return owedRoll{}, fmt.Errorf("%w: key is required", ErrInvalid)
	}
	if err := s.requireWritableService(ctx, project, service); err != nil {
		return owedRoll{}, err
	}
	// Same per-(project, service) serialization as SetKey — the
	// remove→detach→bumpRev sequence is symmetric and racing it
	// against a SetKey for the same secret name would leak orphan
	// envFromSecrets entries (B2.4).
	mu := s.lockService(project, service)
	mu.Lock()
	defer mu.Unlock()

	ns := s.nsFor(ctx, project)
	name, envCR, err := s.scopedSecret(ctx, ns, project, service, env)
	if err != nil {
		return owedRoll{}, err
	}
	if err := kube.EnvWritable(envCR); err != nil {
		return owedRoll{}, err
	}
	layers, err := s.listedLayers(ctx, ns, project, envCR)
	if err != nil {
		return owedRoll{}, err
	}
	s.Kube.KeepSecretValues(ctx, ns, project, service)
	roll, empty, err := s.removeKey(ctx, ns, name, key)
	if err != nil {
		return owedRoll{}, err
	}
	if layers != nil {
		// The mounts are the env's record, and an earlier layer may hold
		// the key too.
		empty = false
		for _, n := range layers {
			if n == name {
				continue
			}
			lower, _, err := s.removeKey(ctx, ns, n, key)
			if err != nil {
				return owedRoll{}, err
			}
			if lower.Owed() {
				s.Kube.RecordLiveSecret(ctx, ns, project, service, n)
				if !roll.Owed() {
					roll, name = lower, n
				}
			}
		}
	}
	if !roll.Owed() {
		return owedRoll{}, ErrNotFound
	}
	s.Kube.RecordLiveSecret(ctx, ns, project, service, name)
	owed := owedRoll{SecretRoll: roll, name: name, env: envCR, detached: empty}
	if empty {
		if envCR != nil {
			err = s.detachFromEnv(ctx, ns, envCR.Name, name)
		} else {
			err = s.detachFromAllEnvs(ctx, project, service, name)
		}
		if err != nil {
			return owedRoll{}, err
		}
	}
	return owed, s.roll(ctx, project, service, owed)
}

// ---- low-level Secret ops ------------------------------------------------

// read fetches the Secret and returns its decoded Data map (base64 → utf8).
// Missing → (nil, nil).
func (s *Service) read(ctx context.Context, ns, name string) (*corev1.Secret, error) {
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read secret %s: %w", name, err)
	}
	return sec, nil
}

// listedLayers are the env's own Secrets when it lists them, else nil.
func (s *Service) listedLayers(ctx context.Context, ns, project string, env *kube.KusoEnvironment) ([]string, error) {
	if env == nil {
		return nil, nil
	}
	if _, listed := env.Annotations[kube.AnnManagedSecrets]; !listed {
		return nil, nil
	}
	env, err := s.Kube.WithOwnedSecrets(ctx, ns, project, env)
	if err != nil {
		return nil, err
	}
	return kube.EnvOwnSecrets(project, env), nil
}

// target redirects a write for an env that lives on an env-group copy of the
// service to the copy. There it is the Secret of the group's env, which the
// copy alone mounts.
func (s *Service) target(ctx context.Context, project, service, env string) (string, string) {
	short, _ := s.Kube.ServiceEnvTarget(ctx, s.nsFor(ctx, project), project, service, env)
	return short, env
}

// scopedSecret resolves the Secret name for (project, service, env) and
// checks it is safe to touch. Callers must have run requireOwnedService.
//
// A non-empty env must name one of this service's own envs: the name is
// "<project>-<service>-<env>-secrets", and with overlapping project names an
// arbitrary env string concatenates to another project's Secret. The env is
// resolved BEFORE any write so a rejected call leaves nothing behind.
func (s *Service) scopedSecret(ctx context.Context, ns, project, service, env string) (string, *kube.KusoEnvironment, error) {
	var envCR *kube.KusoEnvironment
	if env != "" {
		e, err := s.findEnv(ctx, project, service, env)
		if err != nil {
			return "", nil, err
		}
		envCR = e
	}
	name := Name(project, service, env)
	if envCR != nil {
		name = kube.EnvWriteSecret(project, service, env, envCR)
	}
	if _, err := s.Kube.GetOwnedSecret(ctx, ns, project, name); err != nil {
		if errors.Is(err, kube.ErrNotOwned) {
			return "", nil, fmt.Errorf("%w: secret %s", ErrNotFound, name)
		}
		if !apierrors.IsNotFound(err) {
			return "", nil, fmt.Errorf("check owner of secret %s: %w", name, err)
		}
	}
	return name, envCR, nil
}

// ScopeTargets returns the env labels whose pods a write of key at (service,
// env) can reach; key "" is a read. env "" is the service-wide Secret, so
// every env of the service counts.
func (s *Service) ScopeTargets(ctx context.Context, project, service, env, key string) ([]string, error) {
	service, env = s.target(ctx, project, service, env)
	ns := s.nsFor(ctx, project)
	svc, err := s.Kube.GetOwnedService(ctx, ns, project, serviceCRName(project, service))
	if err != nil {
		return nil, fmt.Errorf("get service: %w", err)
	}
	svcLabel := svc.Labels[kube.LabelEnv]
	if svcLabel == "" {
		svcLabel = "production"
	}
	if env == "" {
		out := []string{svcLabel}
		envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
		if err != nil {
			return nil, fmt.Errorf("list envs: %w", err)
		}
		for i := range envs {
			if envs[i].Spec.Service == svc.Name {
				out = append(out, envs[i].Labels[kube.LabelEnv])
			}
		}
		return out, nil
	}
	e, err := s.findEnv(ctx, project, service, env)
	if err != nil {
		return nil, err
	}
	out := []string{e.Labels[kube.LabelEnv]}
	// keyChanged re-resolves every env of a service subscribed to the key.
	if slices.Contains(svc.Spec.SharedEnvKeys, key) {
		out = append(out, svcLabel)
	}
	// "<project>-<service>-<env>-secrets" is also the service-wide Secret of
	// a service named "<service>-<env>".
	twin, err := s.Kube.GetKusoService(ctx, ns, strings.TrimSuffix(Name(project, service, env), "-secrets"))
	switch {
	case err == nil:
		out = append(out, cmp.Or(twin.Labels[kube.LabelEnv], "production"))
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("get service: %w", err)
	}
	return out, nil
}

// upsertKey creates the Secret stamped with the project label, so later
// ownership checks (kube.GetOwnedSecret) decide by label, not by name.
func (s *Service) upsertKey(ctx context.Context, ns, project, name, key, value string) (roll kube.SecretRoll, err error) {
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	err = kube.RetryOnConflict(kube.DefaultBackoff, func() error {
		sec, err := s.read(ctx, ns, name)
		if err != nil {
			return err
		}
		if sec == nil {
			sec = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{kube.LabelProject: project}},
				Type:       corev1.SecretTypeOpaque,
			}
			roll = kube.SetSecretKey(sec, key, value)
			_, err := s.Kube.CreateProjectSecret(ctx, ns, sec)
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(corev1.Resource("secrets"), name, err)
			}
			if err != nil {
				return fmt.Errorf("create secret %s: %w", name, err)
			}
			return nil
		}
		generated := sec.Annotations[kube.AnnGeneratedPrefix+key] != ""
		if roll = kube.SetSecretKey(sec, key, value); !roll.Owed() && !generated {
			return nil
		}
		if _, err := secrets.Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("update secret %s: %w", name, err)
		}
		return nil
	})
	return roll, err
}

// removeKey drops key. The Secret stays when it was the last one, until the
// pods run without it.
func (s *Service) removeKey(ctx context.Context, ns, name, key string) (roll kube.SecretRoll, empty bool, err error) {
	err = kube.RetryOnConflict(kube.DefaultBackoff, func() error {
		roll = kube.SecretRoll{}
		sec, err := s.read(ctx, ns, name)
		if err != nil || sec == nil {
			return err
		}
		if roll = kube.RemoveSecretKey(sec, key); !roll.Owed() {
			return nil
		}
		empty = len(sec.Data) == 0
		if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("update secret %s: %w", name, err)
		}
		return nil
	})
	return roll, empty, err
}

func (s *Service) deleteSecret(ctx context.Context, ns, name string) error {
	if err := s.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete secret %s: %w", name, err)
	}
	return nil
}

// DeleteForEnv removes the per-env secret for (project, service, env).
// Idempotent: a missing secret returns nil. Used by env-deletion paths
// (preview env teardown on PR close, custom env delete) so per-env
// secrets don't accumulate as orphans after their env CR is gone.
//
// The shared <project>-<service>-secrets is NOT touched here — it
// outlives any single env and is owned by the service, not the env.
func (s *Service) DeleteForEnv(ctx context.Context, project, service, env string) error {
	if env == "" {
		return fmt.Errorf("%w: env is required for per-env secret cleanup", ErrInvalid)
	}
	return s.deleteOwnedSecret(ctx, project, service, Name(project, service, env))
}

// deleteOwnedSecret deletes a derived Secret unless the name resolves to
// another project's objects. Cleanup runs after the env or service CR may
// already be gone, so a missing CR is fine; a CR (or Secret label) owned by
// another project is not.
func (s *Service) deleteOwnedSecret(ctx context.Context, project, service, name string) error {
	ns := s.nsFor(ctx, project)
	if s.Kube.Dynamic != nil {
		if _, err := s.Kube.GetOwnedService(ctx, ns, project, serviceCRName(project, service)); errors.Is(err, kube.ErrNotOwned) {
			return fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
		} else if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("check owner of service %s/%s: %w", project, service, err)
		}
	}
	if _, err := s.Kube.GetOwnedSecret(ctx, ns, project, name); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		if errors.Is(err, kube.ErrNotOwned) {
			return fmt.Errorf("%w: secret %s", ErrNotFound, name)
		}
		return fmt.Errorf("check owner of secret %s: %w", name, err)
	}
	if !slices.Contains(kube.ServiceHistorySecretNames(project, service), name) {
		if err := s.Kube.DeleteManagedSecret(ctx, ns, project, service, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete secret %s: %w", name, err)
		}
		return nil
	}
	return s.deleteSecret(ctx, ns, name)
}

// DeleteForService removes the service-level managed Secret
// (<project>-<service>-secrets) mounted on every env of the service.
// Called on service delete so recreating a service at the same name in
// the shared namespace doesn't inherit the dead one's secret values
// (HIGH-6b). Tolerant of NotFound.
func (s *Service) DeleteForService(ctx context.Context, project, service string) error {
	if service == "" {
		return fmt.Errorf("%w: service is required for service secret cleanup", ErrInvalid)
	}
	err := s.deleteOwnedSecret(ctx, project, service, Name(project, service, ""))
	for _, name := range kube.ServiceHistorySecretNames(project, service) {
		err = errors.Join(err, s.deleteOwnedSecret(ctx, project, service, name))
	}
	return err
}

// ---- env CR mutations ----------------------------------------------------

// attachToEnv and detachFromEnv edit the LIVE env with a resourceVersion-
// checked update, retried on conflict. They used to merge-patch the whole
// envFromSecrets list from the informer snapshot, so an addon refresh that
// landed inside the cache-lag window (swapping the production conn for the
// env's clone conn) was reverted: the env went back to mounting
// production's database. The result keeps the env's own clone conns last
// (kube.CloneConnsLast) so the appended name can't shadow them.
func (s *Service) attachToEnv(ctx context.Context, ns, envName, secretName string) error {
	return s.editEnvFrom(ctx, ns, envName, func(list []string) []string {
		for _, existing := range list {
			if existing == secretName {
				return list
			}
		}
		return append(list, secretName)
	})
}

func (s *Service) detachFromEnv(ctx context.Context, ns, envName, secretName string) error {
	return s.editEnvFrom(ctx, ns, envName, func(list []string) []string {
		next := make([]string, 0, len(list))
		for _, existing := range list {
			if existing != secretName {
				next = append(next, existing)
			}
		}
		return next
	})
}

func (s *Service) editEnvFrom(ctx context.Context, ns, envName string, edit func([]string) []string) error {
	_, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, envName, func(live *kube.KusoEnvironment) error {
		before := live.Spec.EnvFromSecrets
		next := kube.CloneConnsLast(edit(append([]string(nil), before...)), live.Labels[kube.LabelEnv],
			kube.ServiceSecretName(live.Labels[kube.LabelProject], live.Labels[kube.LabelService]))
		if slices.Equal(next, before) {
			return nil
		}
		live.Spec.EnvFromSecrets = next
		return nil
	})
	if err != nil {
		return fmt.Errorf("update envFromSecrets on env %s: %w", envName, err)
	}
	return nil
}

// attachToAllEnvs attaches a shared secret to every NON-preview env of
// a service. Previews are intentionally excluded — a PR branch should
// boot with no inherited config so reviewers see whether the change
// works against a fresh slate, and so production secrets never leak
// into a throwaway URL. If a preview needs vars, they're set per-env.
func (s *Service) attachToAllEnvs(ctx context.Context, project, service, secretName string) error {
	envs, err := s.envsForService(ctx, project, service)
	if err != nil {
		return err
	}
	ns := s.nsFor(ctx, project)
	for i := range envs {
		e := &envs[i]
		if e.Spec.Kind == "preview" || !kube.EnvMountsManagedSecret(project, e, secretName) {
			continue
		}
		if err := s.attachToEnv(ctx, ns, e.Name, secretName); err != nil {
			return err
		}
	}
	return nil
}

// detachFromAllEnvs removes a shared secret from every NON-preview env
// of a service. Symmetric with attachToAllEnvs — both paths skip
// previews so the attach/detach surface stays consistent. In practice
// the skip is a no-op today (previews never had the shared secret
// attached, so the envFromSecrets diff would already be empty), but
// keeping it explicit means future changes to the attach side can't
// silently desync from the detach side.
func (s *Service) detachFromAllEnvs(ctx context.Context, project, service, secretName string) error {
	envs, err := s.envsForService(ctx, project, service)
	if err != nil {
		return err
	}
	ns := s.nsFor(ctx, project)
	for _, e := range envs {
		if e.Spec.Kind == "preview" {
			continue
		}
		if err := s.detachFromEnv(ctx, ns, e.Name, secretName); err != nil {
			return err
		}
	}
	return nil
}

// bumpRev sets spec.secretsRev to a fresh timestamp so the helm-operator
// re-renders the Deployment template — without this, value-only Secret
// updates do NOT restart pods (§6.2 landmine).
func (s *Service) bumpRev(ctx context.Context, project, service, env string) error {
	ns := s.nsFor(ctx, project)
	if env != "" {
		envCR, err := s.findEnv(ctx, project, service, env)
		if err != nil {
			return err
		}
		return s.rollEnv(ctx, ns, envCR)
	}
	envs, err := s.envsForService(ctx, project, service)
	if err != nil {
		return err
	}
	for i := range envs {
		if err := s.rollEnv(ctx, ns, &envs[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) rollEnv(ctx context.Context, ns string, env *kube.KusoEnvironment) error {
	if err := s.Kube.BumpSecretsRev(ctx, ns, env); err != nil {
		return fmt.Errorf("patch env %s: %w", env.Name, err)
	}
	return nil
}

// findEnv resolves env (either short like "production" or fully-qualified
// like "<project>-<service>-production") to the matching KusoEnvironment.
func (s *Service) findEnv(ctx context.Context, project, service, env string) (*kube.KusoEnvironment, error) {
	envs, err := s.envsForService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	fqn := serviceCRName(project, service)
	// Exact name/label matches win across ALL envs before the suffix
	// fallback: "staging" is also a suffix of "<p>-<svc>-pre-staging".
	var suffixed []*kube.KusoEnvironment
	for i := range envs {
		e := &envs[i]
		// The label list is only a hint; spec decides ownership.
		if !kube.EnvOwnedBy(e, project, fqn) {
			continue
		}
		if e.DeletionTimestamp != nil {
			continue
		}
		if e.Name == env || e.Labels[kube.LabelEnv] == env {
			return e, nil
		}
		// "production" is also the suffix of a staging env moved off a copy.
		if env == "production" && e.Labels[kube.LabelEnv] != "" && !kube.IsLegacyCopyEnv(e) {
			continue
		}
		if strings.HasSuffix(e.Name, "-"+env) {
			suffixed = append(suffixed, e)
		}
	}
	if len(suffixed) == 1 {
		return suffixed[0], nil
	}
	return nil, fmt.Errorf("%w: env %s for %s/%s", ErrNotFound, env, project, service)
}

func (s *Service) envsForService(ctx context.Context, project, service string) ([]kube.KusoEnvironment, error) {
	// Cached typed list (pass-4 P1-1).
	return s.Kube.ListKusoEnvironmentsByLabels(ctx, s.nsFor(ctx, project), map[string]string{
		kube.LabelProject: project,
		kube.LabelService: service,
	})
}
