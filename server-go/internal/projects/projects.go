// Package projects orchestrates KusoProject + KusoService + KusoEnvironment
// CRDs against a single configured namespace (KUSO_NAMESPACE, default
// "kuso").
//
// Phase 3 scope: project CRUD, service CRUD (auto-create production
// environment on add), environment list/get/delete (preview-only),
// per-service plain env vars. Secrets, builds, addons, logs, and the
// preview-cleanup background loop come in later phases.
package projects

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// Service is the entrypoint Phase 3 handlers depend on. It holds a kube
// client, the home namespace where every KusoProject CR lives, and a
// small cache of project → execution-namespace lookups.
//
// Secrets is optional and only consulted on env-deletion paths so the
// per-env Secret CR (kuso-managed env vars for that env) is removed
// alongside the env. We carry it as a func to avoid an import cycle if
// secrets ever grows a back-reference into projects.
type Service struct {
	Kube      *kube.Client
	Namespace string

	// SecretsCleanupForEnv removes the per-env secret for
	// (project, service, env). nil = no-op (preserves single-tenant
	// servers booting without the secrets package wired).
	SecretsCleanupForEnv func(ctx context.Context, project, service, env string) error

	// SecretsCleanupForService removes the service-level managed secret
	// (<project>-<service>-secrets) on service delete, so a recreated
	// service at the same name doesn't inherit the old one's values
	// (HIGH-6b). nil = no-op. Backed by secrets.Service.DeleteForService.
	SecretsCleanupForService func(ctx context.Context, project, service string) error

	// BuildHistoryCleanupForService drops the archived build records +
	// logs (Postgres) for (project, short service name) on service and
	// project delete, so a recreated service doesn't show the dead one's
	// deployment history. nil = no-op (no DB wired).
	BuildHistoryCleanupForService func(ctx context.Context, project, service string) error

	// HistoryRenamed moves what is recorded about a service to its new name
	// (db.RenameServiceHistory). made is when the renamed service was
	// created. nil = no DB wired.
	HistoryRenamed func(ctx context.Context, project, from, to string, made, at time.Time) error

	// BuildHistoryCleanupForProject drops every archived build record +
	// log under a project name. Run on create: a reused name must not
	// inherit a deleted project's builds as rollback targets. nil = no-op.
	BuildHistoryCleanupForProject func(ctx context.Context, project string) error

	// RetainedBackups lists backup prefixes a deleted project left in the
	// backup bucket, for RetainedData. nil = not checked.
	RetainedBackups func(ctx context.Context, project string) ([]string, error)

	// Images resolves a tag in its registry before an image deploy. nil =
	// deploy by tag, unchecked.
	Images ImageResolver
	// ImageGate is the vulnerability promotion gate. nil = no gate.
	ImageGate builds.VulnGate
	// Promotions is the build side of promoting between environments.
	Promotions BuildPromotions

	// AddonConnSecrets returns the project's addon connection-secret
	// names so a freshly-created env starts with envFromSecrets
	// already pointing at every existing addon (DATABASE_URL etc.
	// are then auto-injected as env on the service pods). nil = the
	// env is created with empty envFromSecrets and the user has to
	// re-attach secrets manually after creating the addon.
	AddonConnSecrets func(ctx context.Context, project string) ([]string, error)
	// RefreshEnvAddons recomputes the addon mounts of the project's envs in
	// one scope. Nil in tests.
	RefreshEnvAddons func(ctx context.Context, project, scope string) error
	// AutoMountConnSecrets is AddonConnSecrets without addons that must be
	// subscribed to explicitly (point-in-time restore copies). It seeds
	// services that mount everything. nil = AddonConnSecrets.
	AutoMountConnSecrets func(ctx context.Context, project string) ([]string, error)

	// ReferenceableConnSecrets is AddonConnSecrets plus env-scoped clones,
	// used ONLY to resolve a ${{ <addon>.<KEY> }} the user wrote by hand.
	// Kept separate because AddonConnSecrets seeds new envs' envFromSecrets,
	// where a clone would mount one env's private database onto another.
	// Resolving a name mounts nothing. nil = fall back to AddonConnSecrets.
	ReferenceableConnSecrets func(ctx context.Context, project string) ([]string, error)

	// PreviewPROpen reports whether PR #prNumber is still open on any
	// of the project's repos. SweepExpiredPreviews consults it before
	// deleting a TTL-expired preview env: open PR → extend the TTL,
	// closed/vanished → delete, error → keep and retry next tick.
	// nil = legacy delete-on-expiry (no GitHub App configured).
	// Wired in main.go against the github client + installation cache.
	PreviewPROpen func(ctx context.Context, project string, prNumber int) (bool, error)

	// Notify sends the idle-preview reclaim notices (SweepIdlePreviews). It
	// returns an error when no channel got the event, so the warning is
	// retried before anything is deleted. nil = the reclaim runs silently.
	Notify func(notify.Event) error
	// PreviewRemoved ends the open problems of a preview env that was
	// deleted (notify.Dispatcher). nil = they stay until they age out.
	PreviewRemoved func(ctx context.Context, project, env string, services []string) error

	// ProvisionInstanceAddon provisions the per-project database +
	// <addon>-conn secret for an instance-shared addon (spec.useInstanceAddon)
	// whose CR was written directly — i.e. an env-group clone, which calls
	// Kube.CreateKusoAddon and so skips addons.Add's provisioning path. Without
	// this the clone has a CR but no DB and no conn secret, so the cloned
	// service's DATABASE_URL secretKeyRef fails with CreateContainerConfigError
	// (0/N ready). Idempotent. nil = skip (tests / servers without the addons
	// package wired). Backed by addons.Service.ProvisionInstanceAddon.
	ProvisionInstanceAddon func(ctx context.Context, project, addonShort, instanceName string) error

	// PreflightEnvAddonClone runs addons.Add's pre-create checks for an
	// env-group clone whose CR is written directly: it refuses when a
	// previous addon of the same name left data behind (retained PVC, conn
	// Secret or instance database). nil = skip (tests). Backed by
	// addons.Service.PreflightEnvClone.
	PreflightEnvAddonClone func(ctx context.Context, project, addonShort, instanceName string) error

	// CleanupInstanceAddon rolls back what ProvisionInstanceAddon created for
	// an instance-shared clone: the per-project DB + login role on the shared
	// server and the <addon>-conn secret. Called on env-group create partial
	// failure (rollback) so a mid-clone abort doesn't leak an empty DB + live
	// credential + ownerless secret. Best-effort + idempotent. nil = skip
	// (tests / servers without the addons package wired). Backed by
	// addons.Service.CleanupInstanceAddon.
	CleanupInstanceAddon func(ctx context.Context, project, addonShort string) error
	// KeepAddonData (addons.Service.KeepData) readies an addon that a project
	// delete removes with its data kept for a reattach.
	KeepAddonData func(ctx context.Context, ns, project string, a *kube.KusoAddon)
	// DropInstanceDatabase and PurgeRetainedDatabases (addons.Service) remove,
	// for a delete with data, what the project has on shared servers: an
	// addon's database, and those of addons deleted earlier.
	DropInstanceDatabase   func(ctx context.Context, ns, project string, a *kube.KusoAddon) error
	PurgeRetainedDatabases func(ctx context.Context, ns, project string) error

	// DefaultPodResources returns the instance's default pod-size preset as
	// a spec.resources map, applied by AddService when the request carries
	// none. nil result = no default. nil func = no default (tests / servers
	// without a DB). Backed by podsizes.DefaultResources.
	DefaultPodResources func(ctx context.Context) (map[string]any, error)
	// PodSizeResources resolves a named pod-size preset to its resources
	// map; ok=false when no preset has that name.
	PodSizeResources func(ctx context.Context, name string) (res map[string]any, ok bool, err error)

	// EnvAddons provisions per-env addon instances (own DB/redis/s3) for a new
	// named environment and returns the clones' conn-secret names, scoped by the
	// kuso.sislelabs.com/env label = envScope, plus the authoritative
	// source-conn -> clone-conn map. nil = the env shares the project's addons
	// (the legacy behavior). Backed by previewdb.Cloner.EnsureEnvAddonsMapped.
	EnvAddons func(ctx context.Context, project, envScope string, kinds []string, seedAll bool) (clones []string, cloneByOrigin map[string]string, err error)
	// EnvAddonsFrom is EnvAddons that also names the env whose data seeds
	// the clones (--seed-from). Preferred over EnvAddons when wired; without
	// it --seed-from always seeds from production.
	EnvAddonsFrom func(ctx context.Context, project, envScope string, kinds []string, seedAll bool, seedFrom string) (clones []string, cloneByOrigin map[string]string, err error)

	// RunEnvRelease runs an env's release hook (migrations) against its
	// current image. MUST return immediately — the implementation runs the
	// Job asynchronously and surfaces a failure itself (log + notify). nil =
	// skip. Used by CreateEnvGroup, whose clones inherit production's
	// already-released image but point at FRESH, empty addons.
	RunEnvRelease func(env *kube.KusoEnvironment)

	// RecordRevision is called after every successful spec mutation
	// (PatchService, SetEnv, …) with the patch payload that produced
	// the new state. The history tab reads these; revert replays the
	// stored snapshot back through the same patch path. nil = no
	// revision history (single-tenant servers booting without DB).
	RecordRevision func(ctx context.Context, project, kind, name, summary string, snapshot []byte)

	// ServiceRenames reads project's recorded renames, oldest first. nil
	// without a database.
	ServiceRenames func(ctx context.Context, project string) ([]ServiceRename, error)

	nsMu    sync.RWMutex
	nsCache map[string]nsCacheEntry

	// (Removed: describeCache. Describe's three list calls all go
	// through the cached list[T] helper in kube/crds.go, which is
	// informer-served. The 5s TTL only saved every third poll on a
	// 15s cadence while requiring an explicit invalidateDescribe()
	// contract at ~10 mutator sites — a manual invariant that's
	// easy to leak when adding new mutators. invalidateDescribe()
	// stays as a no-op so call sites compile; it can be deleted
	// once the codebase has been swept.)

	// svcMutexes guards delta-style mutations on a single
	// (project, service) pair. Operations like AddDomain and
	// SetEnvVar fetch the current spec, apply a delta, and write it
	// back; without serialisation, two concurrent AddDomain calls
	// would both read the pre-edit spec and one would stomp the
	// other's domain. The mutex is per-service so unrelated services
	// never block each other. Entries are GC'd by RunServiceLockGC —
	// preview-env churn would otherwise leak one mutex per ever-seen
	// (project, service) over the lifetime of the process.
	svcMutexesMu sync.Mutex
	svcMutexes   map[string]*svcMutexEntry

	// hostQueues has a one-place channel per parent domain; see queueForHosts.
	hostQueues sync.Map

	// metricsSF coalesces concurrent metrics.k8s.io list calls per
	// namespace so an open dashboard with N envs in the same project
	// doesn't fire N parallel metrics-server queries — they all share
	// one round-trip and the result fans out. Singleflight, not a
	// cache: the key window naturally collapses to one in-flight
	// request, so cache invalidation isn't a concern.
	metricsSF singleflight.Group

	// metricsCache keeps each namespace's last metrics list for
	// nsMetricsTTL. The singleflight above only dedupes CONCURRENT
	// callers; Describe walks envs serially, so without this every env
	// paid its own metrics-server LIST.
	metricsCacheMu sync.Mutex
	metricsCache   map[string]nsMetricsEntry
}

type nsMetricsEntry struct {
	at   time.Time
	pods []nsPodMetrics
}

type svcMutexEntry struct {
	mu         *sync.Mutex
	lastAccess time.Time
}

// nsPodMetrics is the minimum projection of a metrics.k8s.io
// PodMetrics item we need per pod: the env-instance label this pod
// belongs to, and the sum of per-container CPU usage in millicores.
type nsPodMetrics struct {
	instance string
	cpuMilli int64
}

// lockService returns the (project, service) mutex, creating it on
// first use and stamping lastAccess so the GC can identify idle
// entries. The caller is responsible for Unlock.
func (s *Service) lockService(project, service string) *sync.Mutex {
	key := project + "/" + service
	s.svcMutexesMu.Lock()
	if s.svcMutexes == nil {
		s.svcMutexes = map[string]*svcMutexEntry{}
	}
	e, ok := s.svcMutexes[key]
	if !ok {
		e = &svcMutexEntry{mu: &sync.Mutex{}}
		s.svcMutexes[key] = e
	}
	e.lastAccess = time.Now()
	s.svcMutexesMu.Unlock()
	e.mu.Lock()
	return e.mu
}

type heldServiceLockKey struct{}

// holdService takes the service lock for several operations in a row. The
// mutators called with the returned context (lockServiceHeld) run under it
// instead of taking it again.
func (s *Service) holdService(ctx context.Context, project, service string) (context.Context, func()) {
	mu := s.lockService(project, service)
	return context.WithValue(ctx, heldServiceLockKey{}, project+"/"+service), mu.Unlock
}

// lockServiceHeld is lockService for an operation holdService may wrap. It
// returns the unlock.
func (s *Service) lockServiceHeld(ctx context.Context, project, service string) func() {
	if ctx.Value(heldServiceLockKey{}) == project+"/"+service {
		return func() {}
	}
	return s.lockService(project, service).Unlock
}

// gcServiceLocks drops idle (project, service) mutexes that haven't
// been touched in maxAge and aren't currently held. Cheap (one
// TryLock per entry) so it's safe to run on a 15-min ticker.
func (s *Service) gcServiceLocks(maxAge time.Duration) int {
	now := time.Now()
	s.svcMutexesMu.Lock()
	defer s.svcMutexesMu.Unlock()
	var dropped int
	for key, e := range s.svcMutexes {
		if now.Sub(e.lastAccess) < maxAge {
			continue
		}
		if !e.mu.TryLock() {
			continue
		}
		e.mu.Unlock()
		delete(s.svcMutexes, key)
		dropped++
	}
	return dropped
}

// RunServiceLockGC starts the periodic cleanup. Call once after
// construction; exits on ctx cancel.
func (s *Service) RunServiceLockGC(ctx context.Context) {
	go func() {
		t := time.NewTicker(15 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.gcServiceLocks(2 * time.Hour)
			}
		}
	}()
}

type nsCacheEntry struct {
	namespace string
	expires   time.Time
}

const nsCacheTTL = 30 * time.Second

// New constructs a Service. namespace falls back to "kuso" when empty.
func New(k *kube.Client, namespace string) *Service {
	if namespace == "" {
		namespace = "kuso"
	}
	return &Service{
		Kube:      k,
		Namespace: namespace,
		nsCache:   map[string]nsCacheEntry{},
	}
}

// namespaceFor returns the execution namespace for project. KusoProject
// CRs always live in the home namespace; their spec.namespace tells us
// where the child resources (services, envs, addons, builds, secrets)
// for that project go. Empty spec.namespace means "use the home
// namespace" — the single-tenant default.
//
// Lookups are cached for nsCacheTTL to keep hot paths cheap; cache
// entries are invalidated on project create/update/delete.
func (s *Service) namespaceFor(ctx context.Context, project string) (string, error) {
	if project == "" {
		return s.Namespace, nil
	}
	s.nsMu.RLock()
	if e, ok := s.nsCache[project]; ok && time.Now().Before(e.expires) {
		s.nsMu.RUnlock()
		return e.namespace, nil
	}
	s.nsMu.RUnlock()

	p, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return "", fmt.Errorf("%w: project %s", ErrNotFound, project)
		}
		return "", err
	}
	ns := p.Spec.Namespace
	if ns == "" {
		ns = s.Namespace
	}
	s.nsMu.Lock()
	s.nsCache[project] = nsCacheEntry{namespace: ns, expires: time.Now().Add(nsCacheTTL)}
	s.nsMu.Unlock()
	return ns, nil
}

// invalidateNamespace drops a project's cached namespace mapping. Called
// on project create/update/delete so callers don't see stale routing
// after a write. Also clears the describe cache for the project so a
// re-namespaced project isn't read from the wrong execution namespace.
func (s *Service) invalidateNamespace(project string) {
	s.nsMu.Lock()
	delete(s.nsCache, project)
	s.nsMu.Unlock()
}

// ---- naming + labels -----------------------------------------------------

// Label keys are owned by the kube package now (so addons/secrets/
// builds reach for the same constants). Re-export here as locals so
// the rest of this package keeps reading naturally.
const (
	labelProject = kube.LabelProject
	labelService = kube.LabelService
	labelEnv     = kube.LabelEnv
)

// serviceCRName is the FQN convention "<project>-<service>". The CRD `metadata.name` must be RFC-1123, so callers should
// pass already-validated project/service names.
//
// Guards an already-FQN input: callers sometimes hand us the short name
// ("web") and sometimes the FQN ("kuso-demo-web"). Without this guard an
// FQN would double-prefix to "kuso-demo-kuso-demo-web" and every lookup
// would 404. Mirrors the HasPrefix guard used by the sibling delta
// helpers (services_deltas.go, wake.go, pods_ops.go).
func serviceCRName(project, service string) string {
	return kube.ServiceFQN(project, service)
}

// serviceOwnedByProject reports whether a fetched service CR actually
// belongs to project. serviceCRName tolerates pre-qualified input, so
// with overlapping project names ("foo" vs "foo-bar") a foo-authorized
// caller passing service="foo-bar-web" resolves to foo-bar's CR — the
// string layer cannot disambiguate; only the fetched CR's spec.project
// (or, for older CRs, its project label) can.
func serviceOwnedByProject(svc *kube.KusoService, project string) bool {
	if svc == nil {
		return false
	}
	if svc.Spec.Project != "" {
		return svc.Spec.Project == project
	}
	return svc.Labels[labelProject] == project
}

// getOwnedService fetches serviceCRName(project, service) and verifies
// ownership. A CR that exists but belongs to another project returns
// ErrNotFound — same as a missing CR, so existence isn't leaked.
func (s *Service) getOwnedService(ctx context.Context, ns, project, service string) (*kube.KusoService, error) {
	svc, err := s.Kube.GetKusoService(ctx, ns, serviceCRName(project, service))
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
		}
		return nil, err
	}
	if !serviceOwnedByProject(svc, project) {
		return nil, fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
	}
	return svc, nil
}

// updateOwnedServiceWithRetry is UpdateKusoServiceWithRetry with the
// ownership check run inside the mutate closure (so it re-applies on
// every optimistic-concurrency retry). Every write path that resolves
// a user-supplied service name MUST go through this — a bare
// UpdateKusoServiceWithRetry(serviceCRName(...)) call can write to a
// sibling project's CR when project names overlap.
func (s *Service) updateOwnedServiceWithRetry(ctx context.Context, ns, project, service string, mutate func(*kube.KusoService) error) (*kube.KusoService, error) {
	return s.Kube.UpdateKusoServiceWithRetry(ctx, ns, serviceCRName(project, service), func(svc *kube.KusoService) error {
		if !serviceOwnedByProject(svc, project) {
			return fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
		}
		return mutate(svc)
	})
}

// envOwnedByProject is the KusoEnvironment analogue of
// serviceOwnedByProject. Env CR names embed "<project>-<service>-…",
// which is just as ambiguous under overlapping project names.
func envOwnedByProject(env *kube.KusoEnvironment, project string) bool {
	if env == nil {
		return false
	}
	if env.Spec.Project != "" {
		return env.Spec.Project == project
	}
	return env.Labels[labelProject] == project
}

// updateOwnedEnvWithRetry mirrors updateOwnedServiceWithRetry for env
// CRs reached via user-supplied (project, service, env) tuples.
func (s *Service) updateOwnedEnvWithRetry(ctx context.Context, ns, project, name string, mutate func(*kube.KusoEnvironment) error) (*kube.KusoEnvironment, error) {
	return s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, name, func(env *kube.KusoEnvironment) error {
		if !envOwnedByProject(env, project) {
			return fmt.Errorf("%w: environment %s/%s", ErrNotFound, project, name)
		}
		return mutate(env)
	})
}

// updateNamedEnv is updateOwnedEnvWithRetry for an env the caller named:
// one that is missing or on its way out is refused by name.
func (s *Service) updateNamedEnv(ctx context.Context, ns, project, service, envName string, mutate func(*kube.KusoEnvironment) error) (*kube.KusoEnvironment, error) {
	updated, err := s.updateOwnedEnvWithRetry(ctx, ns, project, envCRNameFor(project, service, envName), func(env *kube.KusoEnvironment) error {
		if env.DeletionTimestamp != nil {
			return beingDeleted(project, service, envName)
		}
		return mutate(env)
	})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: service %s/%s has no environment %q", ErrNotFound, project, kube.ServiceShort(project, service), envName)
	}
	return updated, err
}

func beingDeleted(project, service, envName string) error {
	return fmt.Errorf("%w: environment %q of %s/%s is being deleted", ErrConflict, envName, project, kube.ServiceShort(project, service))
}

// productionEnvName is the well-known name for a service's production env.
func productionEnvName(project, service string) string {
	return fmt.Sprintf("%s-%s-production", project, service)
}

// labelSelector delegates to kube.LabelSelector, which encodes
// through labels.SelectorFromSet so a project/service name that
// somehow slipped past validation can't re-shape the selector at the
// apiserver.
func labelSelector(pairs map[string]string) string {
	return kube.LabelSelector(pairs)
}

// ---- errors --------------------------------------------------------------

// ErrNotFound is returned for missing resources. ErrConflict for already
// existing resources. ErrInvalid for bad input. The HTTP layer maps these
// to 404 / 409 / 400 respectively.
var (
	ErrNotFound = errors.New("projects: not found")
	// ErrCleanupOrphans: the delete itself succeeded but a cleanup step
	// left something behind. Callers treat it as success with a warning.
	ErrCleanupOrphans = errors.New("projects: deleted with leftovers")
	ErrConflict       = errors.New("projects: conflict")
	ErrInvalid        = errors.New("projects: invalid")
)
