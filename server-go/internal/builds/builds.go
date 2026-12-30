// Package builds owns the KusoBuild CR lifecycle: list/get/create plus a
// status poller that watches the rendered Job (via batch/v1) and
// promotes the image tag onto the production env on success.
//
// Create accepts an explicit ref, or a branch whose HEAD is resolved via
// the GitHub App (synthetic "<branch>-<ms>" ref when that isn't possible).
//
// FUTURE: this package + the helm-operator-driven Job rendering for
// KusoBuild are the most likely subsystem to move to a Go controller
// (controller-runtime + manager.Reconciler). The pressure points are:
//
//   - annotations-as-status races (the operator's helm-release status
//     and our own status patches interleave; a Go reconciler would
//     own both writes and avoid the merge dance);
//   - bulk-create paths (Coolify import commits ~50 KusoBuilds in
//     quick succession; the helm-operator's 3min reconcile + chart
//     render-per-CR is the slow path).
//
// Out of scope for v0.9; track in the followup review as A-P1-7.
package builds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/buildkittls"
	cronspkg "kuso/server/internal/crons"
	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
	"kuso/server/internal/metrics"
	"kuso/server/internal/registryauth"
	"kuso/server/internal/releaserun"
	"kuso/server/internal/serverstate"
)

// TokenMinter mints a short-lived GitHub installation token used by the
// build's clone init container. The builds package depends on the
// interface (not the github package directly) so the github client
// stays optional — when it's nil, builds still go out, but with an
// empty token (the clone will fail clearly instead of pods wedging on
// "secret not found").
//
// MintRepoScopedToken restricts the token to the single repo being built
// so a hostile/compromised build pod can't reach sibling repos in the
// same installation. The github.Client implements it; when a caller wires
// a legacy minter that only has MintInstallationToken, the build refuses
// to mint rather than hand out an installation-wide token.
type TokenMinter interface {
	MintInstallationToken(ctx context.Context, installationID int64) (string, error)
}

// RepoScopedTokenMinter is the optional narrower interface: when the wired
// TokenMinter also satisfies it, ensureCloneTokenSecret mints a token
// scoped to just (owner, repo) instead of the whole installation.
type RepoScopedTokenMinter interface {
	// also names more repos of owner the token may read.
	MintRepoScopedToken(ctx context.Context, installationID int64, owner, repo string, also ...string) (string, error)
}

// InstallationResolver looks up which GitHub App installation has
// access to a given repo. Lets the build path auto-bind a service
// to the right installation when the user didn't pin one explicitly.
//
// Returns (0, nil) when no match — caller falls through to unauth
// clone (works for public repos). Errors are logged but non-fatal.
type InstallationResolver interface {
	ResolveInstallationForRepo(ctx context.Context, owner, repo string) (int64, error)
}

// BranchSHAResolver resolves a branch to its HEAD commit via the GitHub
// App. Discovered by type-asserting RepoAccess / Tokens (the
// github.Client implements all three), so no extra wiring is needed.
type BranchSHAResolver interface {
	ResolveBranchSHA(ctx context.Context, installationID int64, owner, repo, branch string) (string, error)
}

// RepoAccessChecker preflights "can the GitHub App actually read this
// repo?" against the live API. Used to fail-fast before spinning up
// kaniko — without it, an unreachable repo costs the user a 30-60s
// pod-schedule + clone-fail cycle just to learn what one HTTP round-
// trip can answer in ~150ms.
//
// nil is fine — when wired we surface clearer errors; when unwired
// the build path falls through to the kaniko clone (which fails
// noisily but gets the same job done).
type RepoAccessChecker interface {
	CheckRepoAccess(ctx context.Context, installationID int64, owner, repo string) error
}

// RepoIdentifier is a RepoAccessChecker that also says which repository the
// name stands for now. The github.Client wired as RepoAccess implements it.
type RepoIdentifier interface {
	LookupRepo(ctx context.Context, installationID int64, owner, repo string) (id int64, fullName string, err error)
}

// RegistryHost is the in-cluster registry every build pushes to. The
// helm chart for kuso-registry exposes this as a Service.
const RegistryHost = "kuso-registry.kuso.svc.cluster.local:5000"

// Build phase + timing live on annotations because helm-operator owns
// .status on every CR and overwrites the whole stanza on each
// reconcile. Keys are namespaced under kuso.sislelabs.com/build-* so
// they don't collide with anything else that ends up on the object.
const (
	// AnnBuildPhase / AnnBuildCompletedAt / AnnBuildMessage are EXPORTED
	// because the buildcontroller's give-up path must stamp the exact
	// terminal contract markFailed writes (toBuildSummary reads these keys
	// to render a FAILED row). Hardcoding the strings there let the two
	// sites drift silently; a rename here now breaks the compile instead.
	AnnBuildPhase       = "kuso.sislelabs.com/build-phase"
	AnnBuildCompletedAt = "kuso.sislelabs.com/build-completed-at"
	AnnBuildMessage     = "kuso.sislelabs.com/build-message"

	annPhase       = AnnBuildPhase
	annCompletedAt = AnnBuildCompletedAt
	annStartedAt   = "kuso.sislelabs.com/build-started-at"
	// annDispatchedAt is when a queued build was promoted to pending. The
	// stuck-timeout counts from here, not from CR creation, so time spent
	// waiting in the queue (or behind the CI gate) isn't charged to it.
	annDispatchedAt = "kuso.sislelabs.com/build-dispatched-at"
	annMessage      = AnnBuildMessage
	annSupersededBy = "kuso.sislelabs.com/superseded-by"
	// annPromoteHold carries the atomic same-repo promotion gate's
	// hold reason (see promotion_group.go). Presence also signals "my
	// Job succeeded, awaiting the wave" to sibling builds' verdicts.
	annPromoteHold = "kuso.sislelabs.com/promote-hold"
	// annPromoteHoldSince is the RFC3339 timestamp of when the hold
	// first went on. The gate expires a hold that outlives
	// promoteHoldMaxAge so an unrecoverable sibling can't strand a
	// green build forever (see promotion_group.go).
	annPromoteHoldSince = "kuso.sislelabs.com/promote-hold-since"
	// annClassification carries the JSON-encoded failures.Classification
	// (kind + tab + summary + actionable Remediation) for a failed build,
	// so the Deployments tab can surface the fix when the user opens the
	// build — not just in the bell-popover notification.
	annClassification = "kuso.sislelabs.com/build-classification"
	// detectedEnv carries a JSON-encoded []string of env-var names
	// the build-time scanner surfaced from the source repo. UI uses
	// this to flag "you reference X but it isn't set" at the
	// EnvVarsEditor level. Stored at the build CR (not the service)
	// so re-builds refresh the list and we keep an audit trail.
	annDetectedEnv   = "kuso.sislelabs.com/detected-env"
	annDetectedEnvAt = "kuso.sislelabs.com/detected-env-at"
	// Trigger context — surfaces in BuildSummary so users can see who
	// kicked off a build and why. Helps when a teammate asks "who
	// broke prod at 3pm" — the deployments tab now answers that
	// without git/issue archaeology.
	annTriggerSource = "kuso.sislelabs.com/build-triggered-by"
	annTriggerUser   = "kuso.sislelabs.com/build-triggered-by-user"
	annCommitMessage = "kuso.sislelabs.com/build-commit-message"
	// annTriggeredAt is the sub-second creation time of a build.
	// creationTimestamp has 1s resolution, so two builds of one service
	// created in the same second tie on it.
	annTriggeredAt = "kuso.sislelabs.com/build-triggered-at"
	// annRefFromBranch marks a build whose ref was resolved from the
	// branch HEAD at trigger time (no explicit ref). Such builds used to
	// carry synthetic refs and keep that behaviour where the ref shape
	// mattered — see isBranchHeadBuild.
	annRefFromBranch = "kuso.sislelabs.com/ref-from-branch"
	// annImageTag is the tag a build pushes. It is not derivable from
	// spec.ref (rebuilds and cross-branch builds of one commit get their
	// own tag), so a queued build carries it until dispatch sets
	// spec.image.
	annImageTag = "kuso.sislelabs.com/image-tag"
	// annJobSucceeded marks a build whose Job completed successfully and
	// is now promoting (release hooks included). The Job is TTL-reaped
	// after an hour; a migration that outlives it must not read as a
	// build whose Job never appeared.
	annJobSucceeded = "kuso.sislelabs.com/build-job-succeeded"
	// annPromoting is stamped when the build's image starts going live; a
	// cancel is refused from then on (claimPromotion).
	annPromoting = "kuso.sislelabs.com/build-promoting"
	// annHoldExpired marks a build cancelled because its promotion hold
	// expired. Its image was built and pushed, so Rollback accepts it.
	annHoldExpired = "kuso.sislelabs.com/hold-expired"
	// AnnUnannounced marks a build the controller failed itself: it has no
	// notifier, so the poller archives and announces the build, then clears it.
	AnnUnannounced = "kuso.sislelabs.com/build-unannounced"
	// AnnPreviewEnv names the preview KusoEnvironment a build was made
	// for, and AnnPreviewPR its PR number. A preview build promotes only
	// into that env (and its PR's worker previews), never by branch name
	// onto a persistent env; a build without it never promotes into a
	// preview env. The PR-close path cancels by AnnPreviewEnv.
	AnnPreviewEnv = "kuso.sislelabs.com/preview-env"
	AnnPreviewPR  = "kuso.sislelabs.com/preview-pr"
	// AnnTargetEnv names the env group ("staging") a build was asked for.
	// It promotes only there (and to fromService workers of that group),
	// not to every env on its branch. Webhook builds carry none.
	AnnTargetEnv = "kuso.sislelabs.com/target-env"
)

// LabelBuildState is the terminal-state marker label on a KusoBuild CR.
// Its ABSENCE means "in-flight": admission's active-build check treats a
// CR without it as occupying the service's build slot, the poller keeps
// observing it, and retention sweeps (SweepFinishedBuilds /
// CapBuildsPerService select build-state=done) cannot delete it. EVERY
// terminal path — markSucceeded, markFailed, Cancel, release-failed, and
// buildcontroller.giveUp — must stamp LabelBuildState=BuildStateDone
// alongside spec.done=true, or the service's build queue wedges forever
// behind a phantom in-flight build.
const (
	LabelBuildState = "kuso.sislelabs.com/build-state"
	BuildStateDone  = "done"
)

// buildPhase returns the kuso-tracked phase annotation.
func buildPhase(b *kube.KusoBuild) string {
	if b == nil {
		return ""
	}
	return b.Annotations[annPhase]
}

// Phase is the exported reader for a build CR's kuso-tracked phase.
// The phase lives on an annotation (helm-operator owns .status and
// rewrites it every reconcile — see the const block above), so any
// consumer that holds a KusoBuild and wants its phase must come
// through here rather than poking .status or hardcoding the
// annotation key. Values: "queued", "pending", "running",
// "succeeded", "failed", "cancelled", "release-failed"; "" for CRs
// that predate phase tracking.
//
// Added for the projects describe-path service-state rollup, which
// lists build CRs via the informer and needs the phase without
// re-implementing the annotation contract.
func Phase(b *kube.KusoBuild) string {
	return buildPhase(b)
}

// Service handles the build domain. Construct via New.
type Service struct {
	Kube       *kube.Client
	Namespace  string
	NSResolver *kube.ProjectNamespaceResolver
	// Images lets Rollback check the target image still exists in the
	// in-cluster registry. Optional; nil skips the check.
	Images ImageDeleter
	// Archs looks up the CPU architectures of an image, nil when unknown
	// (imagecheck.Resolver). nil = images are never pinned to one.
	Archs ArchResolver
	// RegistryAuth, when it holds a minted kuso-registry credential,
	// gives in-cluster builds a push Secret. nil = anonymous pushes.
	RegistryAuth *registryauth.Store
	// BuildkitTLS mirrors the buildkitd client certificate into the
	// build's namespace. nil = builds connect in plaintext.
	BuildkitTLS *buildkittls.Store
	// ForgetFailedRehearsals lets RetryRelease rehearse an image again
	// whose rehearsal failed (rehearsal: the newest rehearsal decides).
	ForgetFailedRehearsals func(ctx context.Context, project, service, image string) error
	// Tokens mints fresh github installation tokens for the build's
	// clone init container. Optional — nil means we still create the
	// expected secret (empty value) so pods start, but private repos
	// will fail to clone.
	Tokens TokenMinter

	// InstallResolver maps a github.com repo URL to the App
	// installation that has access to it. Optional — nil falls
	// through to the project/service spec InstallationID (which may
	// also be 0 for public repos).
	InstallResolver InstallationResolver
	// Remote resolves a branch head straight from the git remote, for
	// repos no GitHub App installation covers (no App configured, a
	// non-GitHub host, a public repo the App isn't installed on).
	Remote RemoteHeadResolver

	// RepoAccess preflights "can this installation actually read the
	// repo?" before we spin up the kaniko Job. Optional — nil skips
	// the preflight and we get the same error after a slower failed
	// clone. The github.Client implements this interface.
	RepoAccess RepoAccessChecker

	// MaxConcurrentBuilds is the fallback cap when no Settings
	// provider is wired (CLI tests, legacy main.go). Production
	// reads the live value from Settings.GetBuildSettings on each
	// admission, so the admin's /settings change takes effect on
	// the next build without a server restart.
	//
	// 0 disables the cap (matches pre-v0.7.17 behaviour). Override
	// per project via the kuso.sislelabs.com/build-max-concurrent
	// annotation on the KusoProject CR.
	MaxConcurrentBuilds int
	// AdmitTimeout is how long Create waits for a build slot to open
	// before returning ErrConflict. Zero defaults to 60s — long
	// enough to absorb a monorepo push storm against a 1-min build,
	// short enough to bound webhook retry latency.
	AdmitTimeout time.Duration

	// Settings reads admin-tunable knobs from the DB. When non-nil,
	// build resource limits + the cluster-wide concurrent cap come
	// from here instead of the static MaxConcurrentBuilds field.
	// Cached for 30s per process so admin saves propagate quickly
	// without burning DB reads on every Create.
	Settings SettingsProvider

	// settingsCache memoizes the last read so per-Create reads
	// don't hit Postgres on every webhook tick.
	settingsMu       sync.Mutex
	settingsCache    *cachedBuildSettings
	settingsCacheTTL time.Duration

	// adaptiveCap, when above zero, replaces MaxConcurrentBuilds: the cap
	// sized to the build nodes there are now (SetAdaptiveCap).
	adaptiveCap atomic.Int64

	// inFlight dedupes concurrent Create calls keyed on
	// (project, service, sha). When a webhook retries (GitHub does so
	// on 5xx) or two callers race the same build, the second caller
	// waits on the first's outcome instead of creating a duplicate
	// KusoBuild + clone-token Secret. Keys live for the duration of
	// Create only; freed in defer regardless of outcome.
	inFlight sync.Map

	// serviceLocks serializes Create calls for the same (project,
	// service) regardless of SHA. Without this, two simultaneous
	// pushes of different commits both see "no active build" in the
	// active-check, both create CRs without the queued label, both
	// render kaniko Jobs in parallel — defeating the queue. The
	// per-service mutex closes the TOCTOU window between
	// findActiveForService and CreateKusoBuild.
	//
	// We use a map of *sync.Mutex (not sync.Map of mutexes) because
	// we need to lock for the duration of Create — sync.Map's value
	// retrieval is not lock-friendly. The outer mutex protects the
	// map; the per-service mutex protects the active-check + create
	// critical section. Hot-path cost: one map lookup + one Lock()
	// per Create, which is microseconds.
	serviceLocksMu sync.Mutex
	serviceLocks   map[string]*serviceLockEntry

	// (Removed in v0.8.10) admitOnce + admitSem — the in-memory
	// semaphore was replaced with a kube-list-based admission gate
	// in admitBuild. Cluster reality is the only source of truth
	// that survives kuso-server restarts and operator-rendered
	// Job pods that bypass Create.

	// admitMu serializes admission decisions. admitReserved holds the
	// slots of admitted Creates that haven't written their CR yet, and
	// admitRecent the builds this process started in the last
	// admitRecentTTL, so back-to-back admissions count each other before
	// the informer has seen the new CRs (see admission.go).
	admitMu       sync.Mutex
	admitReserved map[*admitSlot]struct{}
	admitRecent   map[string]admitSlot

	// Notifier receives build.superseded events when a new build for
	// the same (project, service) cancels an in-flight predecessor.
	// Optional: nil → silent. The Poller has its own Notifier slot
	// for build.{succeeded,failed} events.
	Notifier EventEmitter

	// RecordLookup resolves an archived build summary when the live
	// KusoBuild CR has been GC'd by retention — lets Rollback target a
	// build whose CR is gone but whose image still exists in the
	// registry (within imageRetentionWindow). Optional: nil → rollback
	// only works against live CRs (pre-v0.17.x behaviour).
	RecordLookup BuildRecordLookup

	// CI gates webhook builds of waitForCI services on the commit's
	// GitHub checks (ci_gate.go). Optional: nil → never gated.
	CI CIChecker
}

// BuildRecordLookup fetches one archived build's roll-back-relevant
// fields by CR name. Implemented by an adapter over db.DB. Returns
// ok=false when no record exists.
type BuildRecordLookup interface {
	GetBuildImage(ctx context.Context, project, buildName string) (ArchivedBuildImage, bool, error)
}

// ArchivedBuildImage is an archived build's image and where it came from.
// PreviewEnv is nil for a record archived before it was stored.
type ArchivedBuildImage struct {
	// Service is the short name now; Repo is where the image was pushed,
	// which a rename doesn't change.
	Service                  string
	Repo, Tag, Phase, Branch string
	PreviewEnv               *string
	PreviewPR, TargetEnv     string
}

// inFlightEntry is the value side of inFlight: a channel that closes
// when the leader's Create returns, plus its result. Followers block
// on done and read result/err. We don't bother coalescing the response
// (returning the leader's CR pointer to followers) because Create's
// caller treats the body as advisory — what matters is that we don't
// spawn a second build pod for the same SHA.
type inFlightEntry struct {
	done chan struct{}
}

// SettingsProvider is the read-side of the admin-tunable build
// settings (db.DB satisfies it). Held as an interface so the builds
// package doesn't pull in db, which would force every test to spin
// up Postgres just to construct a Service.
type SettingsProvider interface {
	GetBuildSettings(ctx context.Context) (BuildSettingsView, error)
}

// BuildSettingsView mirrors db.BuildSettings without importing db.
// Carried through this package as the hot-path config used by
// admitBuild + the chart-render path that overrides spec.resources.
type BuildSettingsView struct {
	MaxConcurrent int
	// MaxConcurrentSet reports whether an admin explicitly chose
	// MaxConcurrent. When false, the value is the conservative
	// built-in default and callers should prefer the server's
	// adaptive cap (Service.MaxConcurrentBuilds) instead — see
	// loadSettings.
	MaxConcurrentSet bool
	MemoryLimit      string
	MemoryRequest    string
	CPULimit         string
	CPURequest       string
	// External registry overrides. When RegistryAuthSecret is set,
	// builds push to RegistryHost using credentials from the named
	// Secret instead of the in-cluster anonymous kuso-registry. The
	// Secret must contain `.dockerconfigjson` (kaniko) AND
	// `cnb_registry_auth` (CNB lifecycle JSON env). Empty values
	// keep the in-cluster default.
	RegistryAuthSecret string
	RegistryHost       string
}

type cachedBuildSettings struct {
	view    BuildSettingsView
	expires time.Time
}

// loadSettings returns the live build settings, hitting the DB at
// most once per settingsCacheTTL (default 30s). When no Settings
// provider is wired the static MaxConcurrentBuilds + chart defaults
// are returned so the legacy code path keeps working.
func (s *Service) loadSettings(ctx context.Context) BuildSettingsView {
	fallback := s.MaxConcurrentBuilds
	if n := s.adaptiveCap.Load(); n > 0 {
		fallback = int(n)
	}
	if s.Settings == nil {
		return BuildSettingsView{MaxConcurrent: fallback}
	}
	ttl := s.settingsCacheTTL
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	// Hold the lock across the DB read so concurrent callers under a
	// build storm coalesce on the cache instead of all racing through
	// to GetBuildSettings — the previous unlock-read-relock pattern
	// defeated the whole purpose of the cache. One Postgres roundtrip
	// per TTL is fine; ten in parallel saturates the pool.
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if s.settingsCache != nil && time.Now().Before(s.settingsCache.expires) {
		return s.settingsCache.view
	}
	v, err := s.Settings.GetBuildSettings(ctx)
	if err != nil {
		// Fall back to static config; never fail a build because
		// we couldn't reach Postgres. The cache stays empty so the
		// next call retries.
		return BuildSettingsView{MaxConcurrent: fallback}
	}
	// No admin has chosen a concurrency cap → prefer the server's
	// adaptive sizing (max(2, allocatableCPU/4), set in main.go) over
	// the DB layer's conservative built-in default of 1.
	//
	// Without this, a fresh install has no `build.maxConcurrent` row,
	// GetBuildSettings returns DefaultBuildSettings(), and MaxConcurrent=1
	// silently won — so EVERY install serialized its builds cluster-wide
	// no matter how large the node, and the adaptive cap that main.go
	// computes was effectively dead code. An explicit admin choice still
	// wins, including an explicit 1 and an explicit 0 ("no cap").
	if !v.MaxConcurrentSet && fallback > 0 {
		v.MaxConcurrent = fallback
	}
	s.settingsCache = &cachedBuildSettings{view: v, expires: time.Now().Add(ttl)}
	return v
}

// SetAdaptiveCap replaces the fallback cap with one sized to the cluster
// as it is now; the settings cache picks it up when it next expires.
func (s *Service) SetAdaptiveCap(n int) {
	s.adaptiveCap.Store(int64(n))
}

// InvalidateSettingsCache drops the in-memory build-settings cache.
// Call from the settings handler after a successful write so the next
// build picks up the new memory limit / concurrency cap on the next
// Create instead of waiting up to 30s for the TTL. The settings
// admin who just bumped the limit shouldn't watch the next 10 builds
// OOM with the old value.
func (s *Service) InvalidateSettingsCache() {
	if s == nil {
		return
	}
	s.settingsMu.Lock()
	s.settingsCache = nil
	s.settingsMu.Unlock()
}

// inFlightKey produces the dedup key. SHA is the natural primary key
// for a build (image tag derives from it); project + service prevent
// false-positive collisions when two services in different projects
// happen to share a SHA (rare but possible with monorepos).
func inFlightKey(project, service, sha string) string {
	return project + "/" + service + "/" + sha
}

// serviceLockEntry pairs the per-service mutex with a last-access
// timestamp so the periodic GC can drop entries for services that
// haven't built in a long time. Without GC, the map grows by one
// entry per (project, service) ever seen — including ephemeral
// preview envs — and becomes a slow memory leak on churn-heavy
// clusters.
type serviceLockEntry struct {
	mu         *sync.Mutex
	lastAccess time.Time
}

// serviceLockFor returns the per-service mutex, creating it on first
// access. Stamps lastAccess so the GC can find idle entries. The
// returned mutex is safe to lock outside the map mutex; we only
// guard the map shape here.
func (s *Service) serviceLockFor(project, service string) *sync.Mutex {
	key := project + "/" + service
	s.serviceLocksMu.Lock()
	defer s.serviceLocksMu.Unlock()
	if s.serviceLocks == nil {
		s.serviceLocks = map[string]*serviceLockEntry{}
	}
	e, ok := s.serviceLocks[key]
	if !ok {
		e = &serviceLockEntry{mu: &sync.Mutex{}}
		s.serviceLocks[key] = e
	}
	e.lastAccess = time.Now()
	return e.mu
}

// findActiveForServiceLive returns the name of an in-flight KusoBuild
// for (project, fqn), or "" if none — same contract as
// findActiveForService, but reads LIVE from the apiserver instead of the
// informer cache.
//
// Why a live read: the queued/active decision at Create time must be
// read-your-writes. findActiveForService lists through the cache, which
// lags the apiserver by a watch round-trip; two Create calls ~50ms apart
// both see an empty cache, both decide queued=false, and both create
// active (render-eligible) CRs → two parallel kaniko builds for one
// service. The per-service mutex serializes the two Creates within THIS
// process, but the cache can still be stale inside the lock (the first
// Create's CR hasn't propagated to the informer yet). Listing directly
// against the API — the Dynamic client bypasses the cache the typed
// list[] helper would otherwise consult — closes the single-process
// window.
//
// NOTE: this only fixes single-process double-creation. Across replicas
// the per-service mutex is process-local, so two leaders (or a brief
// double-leadership window) can still both pass this check and create.
// Closing that needs leader-gating the Create path or server-side
// enforcement (a uniqueness admission webhook / a status-subresource
// lease) — out of scope for this pass.
func (s *Service) findActiveForServiceLive(ctx context.Context, ns, project, fqn string) (string, error) {
	if s.Kube == nil || s.Kube.Dynamic == nil {
		return "", nil
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).List(lctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{
			kube.LabelProject: project,
			kube.LabelService: clampLabelValue(fqn),
		}),
	})
	if err != nil {
		return "", fmt.Errorf("live-list active builds: %w", err)
	}
	for i := range raw.Items {
		var b kube.KusoBuild
		if derr := runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Items[i].Object, &b); derr != nil {
			continue
		}
		// "In-flight" = no build-state label yet (running/pending/queued
		// carry no terminal marker; done builds carry build-state=done).
		if occupiesServiceSlot(&b) {
			return b.Name, nil
		}
	}
	return "", nil
}

// gcServiceLocks drops lock entries older than `maxAge` whose mutex
// can be acquired in non-blocking mode (i.e. nobody is currently
// using it). Safe to call on a timer; cheap (one TryLock per entry).
func (s *Service) gcServiceLocks(maxAge time.Duration) int {
	now := time.Now()
	s.serviceLocksMu.Lock()
	defer s.serviceLocksMu.Unlock()
	var dropped int
	for key, e := range s.serviceLocks {
		if now.Sub(e.lastAccess) < maxAge {
			continue
		}
		// Only drop if currently unlocked — TryLock returns true
		// when it acquires; we drop the entry while holding it,
		// which is fine because no other path can grab the same
		// pointer (the map mutex is held).
		if !e.mu.TryLock() {
			continue
		}
		e.mu.Unlock()
		delete(s.serviceLocks, key)
		dropped++
	}
	return dropped
}

// RunServiceLockGC starts a goroutine that periodically GCs idle
// service-lock entries. Call once in main.go after constructing the
// builds.Service. Exits cleanly when ctx is canceled.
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

// New constructs a builds.Service with a default namespace fallback.
//
// MaxConcurrentBuilds + AdmitTimeout are zero on the bare struct, but
// main.go ALWAYS sets them before the service is used: MaxConcurrentBuilds
// from KUSO_BUILD_MAX_CONCURRENT or the adaptive default (max(2,
// allocatableCPU/4)), and AdmitTimeout from KUSO_BUILD_ADMIT_TIMEOUT_SECONDS
// (default 60s). Do not treat the zero-value here as the production
// default — it is not.
//
// Precedence for the live cap (see loadSettings): an explicit
// `build.maxConcurrent` Setting row wins; with no row, MaxConcurrentBuilds
// (this adaptive value) wins. It previously lost to the DB layer's
// conservative built-in default of 1, which serialized builds on every
// fresh install regardless of node size.
func New(k *kube.Client, namespace string) *Service {
	if namespace == "" {
		namespace = "kuso"
	}
	return &Service{Kube: k, Namespace: namespace}
}

// admitBuild gates Create against the cluster-wide concurrent-build
// cap. Returns ErrConflict immediately when at-or-over the cap (i.e.
// don't queue at the admission layer — the queue model already
// handles "wait for capacity" by stamping new CRs as queued). Returns
// nil on admission with a no-op release function (we no longer hold
// a semaphore slot for the duration of CR creation; cluster reality
// is the source of truth).
//
// Why we replaced the in-memory semaphore (v0.8.10):
//
//   - The buffered-channel semaphore lived in one kuso-server replica's
//     memory. After a kuso-server restart, the new pod started with
//     an empty semaphore even though build pods from before the
//     restart were still consuming node resources. On v0.8.9 a
//     redeploy-after-roll triggered 3 simultaneous builds that
//     OOM-thrashed the host because the new replica thought capacity
//     was free.
//   - Operator-rendered Job pods (queued→pending→running by the
//     dispatcher tick) bypassed admitBuild entirely.
//   - With per-service queueing, the only thing left to gate is the
//     promote rate, which the dispatcher already does (one promote
//     per tick per service). The cluster-wide cap is a final
//     safety belt against pathological cross-service storms.
//
// New strategy: count actual running build pods cluster-wide. The
// label app.kubernetes.io/component=kusobuild tags every kaniko Job
// pod the chart renders; one apiserver list per Create is cheap
// (~5ms on a small cluster) and is always correct.
// admitBuild reports whether the cluster is currently at its
// build-concurrency ceiling. Returns capHit=true when full so the
// caller can stamp the new CR as queued; the dispatcher promotes it
// later. Pre-fix this returned ErrConflict on cap-hit, which made
// Redeploy fail with 409 instead of queueing — the user saw "cluster
// at build concurrency cap (1 active, cap 1)" toasts and had to wait
// + retry manually. Now we always admit and let the queue absorb the
// burst.

// BuildpacksUnsupported explains why runtime=buildpacks is refused. The
// build Job runs the CNB lifecycle image, which ships no buildpacks and
// no builder, so such a build can never produce an image.
const BuildpacksUnsupported = "runtime \"buildpacks\" is not supported: its builds cannot produce an image. Use runtime \"nixpacks\" (auto-detected builds) or \"dockerfile\" instead"

// Errors mirroring the rest of the codebase.
var (
	ErrNotFound = errors.New("builds: not found")
	ErrInvalid  = errors.New("builds: invalid")
	// ErrBuildsNothing is the ErrInvalid of a service that has no builds of
	// its own: a push refused with it lost nothing.
	ErrBuildsNothing = fmt.Errorf("%w", ErrInvalid)
	// ErrNoRepoAccess is GitHub's definite answer that the App can't read a
	// repository. RepoAccess implementations return errors that match it.
	ErrNoRepoAccess = errors.New("no access to the repository")
	// ErrGitHubUnavailable means GitHub gave no usable answer (5xx, timeout,
	// rate limit): the same build may be accepted a minute later.
	ErrGitHubUnavailable = errors.New("GitHub could not be asked about the repository, try again in a few minutes")
	// ErrConflict is returned when an identical build (same project,
	// service, and resolved SHA) is already being created. The HTTP
	// layer maps this to 409; the GitHub webhook dispatcher swallows
	// it because a retried delivery hitting an in-flight build is a
	// success, not a failure.
	ErrConflict = errors.New("builds: conflict")
	// ErrForbidden is a request the caller's project role doesn't cover.
	ErrForbidden = errors.New("builds: forbidden")
	// ErrFollowersBehind: the environment moved, but a worker or cron that
	// runs its image did not; doing the same again moves them.
	ErrFollowersBehind = errors.New("the environment moved, but not everything that runs its image did; do the same again to retry")
)

// CreateBuildRequest is the body of POST /api/projects/:p/services/:s/builds.
// Trigger context fields are populated by the handler (user from
// session, webhook from the github controller) — they're not user-
// supplied through the JSON body.
type CreateBuildRequest struct {
	Branch          string `json:"branch,omitempty"`
	Ref             string `json:"ref,omitempty"`
	TriggeredBy     string `json:"-"` // user|webhook|api|system
	TriggeredByUser string `json:"-"`
	CommitMessage   string `json:"-"`
	// DryRun runs the build through compile + image-layer assembly
	// but skips the registry push and env promotion. The build CR
	// carries spec.dryRun=true; the buildkit container picks up
	// `output=type=image,push=false` from that; the poller treats
	// a successful dry-run as terminal-with-no-promotion. Surfaces
	// "does this PR build?" feedback without burning registry
	// storage or rolling prod.
	DryRun bool `json:"dryRun,omitempty"`
	// PreviewEnv, when set, names the preview KusoEnvironment CR
	// (`<serviceFQN>-pr-<N>`) this build is for. It is populated by the
	// dispatcher's ensurePreviewEnv path only — never from the user-
	// supplied JSON body — so a caller can't spoof a build into reading
	// another env's vars.
	//
	// SECURITY (HIGH-2): for a preview build we must NOT bake the parent
	// service's PRODUCTION env (its live DATABASE_URL / API keys) into the
	// image layers. When PreviewEnv is set, Create resolves spec.BuildEnv
	// from the PREVIEW env's own already-isolated vars (subscription-
	// filtered + PG-clone-swapped by ensurePreviewEnv) instead of the
	// parent service's production vars.
	PreviewEnv string `json:"-"`
	// Retry gives a webhook build its own suffixed CR name instead of the
	// SHA-keyed one. Set by the PR dispatcher when the SHA-keyed build
	// already ended without succeeding (cancelled by a PR close, or
	// failed), so a reopen or redelivery can rebuild that commit.
	Retry bool `json:"-"`
	// Forced marks a force push, which may legitimately move a branch back
	// to an older commit (see supersededBy).
	Forced bool `json:"-"`
	// Env targets one environment by env-group label ("staging",
	// "preview-pr-7"): the build uses that env's branch when Branch is
	// empty and bakes that env's build-time vars instead of production's.
	Env string `json:"env,omitempty"`
	// TrackedBranchOnly refuses a branch no environment of the service
	// deploys, and a Ref that is not a commit of the built branch. Such a
	// build bakes the production env's build-time secrets, so the handlers
	// set this for callers who can't read those secrets (SEC-1). Never read
	// from the JSON body.
	TrackedBranchOnly bool `json:"-"`
	// CommitStatusContext pins the build's commit status context from the
	// start (BuildCheckContext for a bump build check). "" = derived from
	// the build's target envs on the first post.
	CommitStatusContext string `json:"-"`
	// BumpMajor marks a build check of a major bump PR.
	BumpMajor bool `json:"-"`
}

// shaRE matches a full 40-char git SHA.
var shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// List returns the builds for a project (and optionally for a single
// service inside it), newest first.
func (s *Service) List(ctx context.Context, project, service string) ([]kube.KusoBuild, error) {
	pairs := map[string]string{kube.LabelProject: project}
	if service != "" {
		pairs[kube.LabelService] = clampLabelValue(project + "-" + service)
	}
	out, err := s.Kube.ListKusoBuildsByLabels(ctx, s.nsFor(ctx, project), pairs)
	if err != nil {
		return nil, fmt.Errorf("list builds: %w", err)
	}
	// Newest first by creationTimestamp; ties break on name lexically so
	// the order is stable across calls.
	sort.SliceStable(out, func(i, j int) bool {
		ti := out[i].CreationTimestamp
		tj := out[j].CreationTimestamp
		if ti.Equal(&tj) {
			return out[i].Name > out[j].Name
		}
		return ti.After(tj.Time)
	})
	return out, nil
}

// RemoteHeadResolver reads a branch's head commit from a git remote.
// token is the service's stored clone token, "" for public repos.
type RemoteHeadResolver interface {
	HeadSHA(ctx context.Context, repoURL, branch, token string) (string, error)
}

// branchResolver finds the optional BranchSHAResolver on the wired
// GitHub collaborators.
func (s *Service) branchResolver() BranchSHAResolver {
	if r, ok := s.RepoAccess.(BranchSHAResolver); ok {
		return r
	}
	if r, ok := s.Tokens.(BranchSHAResolver); ok {
		return r
	}
	return nil
}

// resolveBranchHead returns the HEAD SHA of branch, or "" when it can't
// be resolved (the caller then synthesizes a ref). Every "" is logged
// with its reason — a synthetic ref silently hides which commit shipped.
func (s *Service) resolveBranchHead(ctx context.Context, installationID int64, repoURL, branch, project, service, ns, tokenSecret string) string {
	log := slog.Default().With("project", project, "service", service, "branch", branch, "repo", repoURL)
	owner, repo := splitGithubURL(repoURL)
	if owner == "" || installationID == 0 {
		return s.resolveBranchHeadFromRemote(ctx, log, repoURL, branch, ns, tokenSecret)
	}
	r := s.branchResolver()
	if r == nil {
		log.Warn("build: no GitHub client wired for branch resolution, using synthetic ref")
		return ""
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sha, err := r.ResolveBranchSHA(rctx, installationID, owner, repo, branch)
	if err != nil {
		log.Warn("build: branch HEAD resolution failed, using synthetic ref", "installation", installationID, "err", err)
		return ""
	}
	if !shaRE.MatchString(sha) {
		log.Warn("build: branch HEAD resolution returned no SHA, using synthetic ref", "installation", installationID, "got", sha)
		return ""
	}
	return sha
}

// resolveBranchHeadFromRemote is the no-installation path: ask the git
// remote itself, with the service's stored token when it has one.
func (s *Service) resolveBranchHeadFromRemote(ctx context.Context, log *slog.Logger, repoURL, branch, ns, tokenSecret string) string {
	if s.Remote == nil {
		log.Info("build: no GitHub App installation and no remote resolver, using synthetic ref")
		return ""
	}
	token := ""
	if tokenSecret != "" {
		l, err := s.readRepoLogin(ctx, ns, tokenSecret)
		if err != nil {
			log.Warn("build: could not read the repo token for branch resolution, using synthetic ref", "err", err)
			return ""
		}
		repoURL, token = l.Into(repoURL)
	}
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sha, err := s.Remote.HeadSHA(rctx, repoURL, branch, token)
	if err != nil || !shaRE.MatchString(sha) {
		log.Warn("build: branch HEAD resolution from the remote failed, using synthetic ref", "err", err)
		return ""
	}
	return sha
}

// CreateOutcome is Create's result with the coalescing verdict exposed:
// Existing=true means no new build was made — an in-flight build for the
// same service+branch was returned instead.
type CreateOutcome struct {
	Build    *kube.KusoBuild
	Existing bool
}

// Create persists a new KusoBuild (or returns a coalesced in-flight one;
// use CreateWithOutcome to tell which).
//   - explicit `ref` (40-char SHA) → image tag = first 12 chars
//   - explicit `ref` (anything else) → image tag = ref verbatim
//   - empty ref → branch HEAD resolved via the GitHub App when an
//     installation can read the repo; otherwise a synthetic
//     "<branch>-<unix-millis>" ref (kaniko clones HEAD of the branch)
//
// The KusoBuild CR carries the resolved image repository + tag. The
// build controller renders its Job; the poller picks up its outcome.
func (s *Service) Create(ctx context.Context, project, service string, req CreateBuildRequest) (*kube.KusoBuild, error) {
	out, err := s.CreateWithOutcome(ctx, project, service, req)
	return out.Build, err
}

// CreateWithOutcome is Create plus whether the build was newly created.
func (s *Service) CreateWithOutcome(ctx context.Context, project, service string, req CreateBuildRequest) (_ CreateOutcome, err error) {
	start := time.Now()
	defer func() { metrics.ObserveBuildCreate(start, err) }()
	b, existing, err := s.create(ctx, project, service, req)
	return CreateOutcome{Build: b, Existing: existing}, err
}

func (s *Service) create(ctx context.Context, project, service string, req CreateBuildRequest) (_ *kube.KusoBuild, _ bool, err error) {
	fqn := project + "-" + service
	ns := s.nsFor(ctx, project)
	svcCR, err := s.Kube.GetOwnedService(ctx, ns, project, fqn)
	if kube.IsNotFoundOrNotOwned(err) {
		return nil, false, fmt.Errorf("%w: service %s/%s", ErrNotFound, project, service)
	}
	if err != nil {
		return nil, false, fmt.Errorf("preflight service: %w", err)
	}
	// KusoProject CR always lives in the home namespace.
	proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if apierrors.IsNotFound(err) {
		return nil, false, fmt.Errorf("%w: project %s", ErrNotFound, project)
	}
	if err != nil {
		return nil, false, fmt.Errorf("preflight project: %w", err)
	}

	if err := checkBuildable(svcCR, project, service); err != nil {
		return nil, false, err
	}

	repoURL, repoPath, err := buildRepo(proj, svcCR)
	if err != nil {
		return nil, false, err
	}

	defaultBranch := EffectiveDefaultBranch(proj, svcCR)
	var targetEnv *kube.KusoEnvironment
	if req.Env != "" {
		if targetEnv, err = s.resolveEnv(ctx, ns, project, service, req.Env); err != nil {
			return nil, false, err
		}
		if err := kube.EnvWritable(targetEnv); err != nil {
			return nil, false, err
		}
		want := envBranch(targetEnv, defaultBranch)
		if req.Branch != "" && req.Branch != want {
			return nil, false, fmt.Errorf("%w: environment %s deploys branch %q, not %q — drop the branch or the env", ErrInvalid, req.Env, want, req.Branch)
		}
		req.Branch = want
	}
	branch := req.Branch
	if branch == "" {
		branch = defaultBranch
	}
	if err := ValidateGitRef(branch); err != nil {
		return nil, false, fmt.Errorf("%w: branch: %s", ErrInvalid, err.Error())
	}
	if req.TrackedBranchOnly && req.PreviewEnv == "" && branch != defaultBranch {
		envs, lerr := s.serviceEnvs(ctx, ns, project, service)
		if lerr != nil {
			return nil, false, fmt.Errorf("list envs for branch check: %w", lerr)
		}
		if !branchTracked(envs, branch, defaultBranch) {
			return nil, false, fmt.Errorf("%w: no environment of %s deploys branch %q, so its build would run with production's build-time secrets; that requires the project admin role. Open a pull request for a preview build, or ask an admin to add an environment for the branch", ErrForbidden, service, branch)
		}
	}

	installationID := GithubInstallationID(proj, svcCR)
	// A GitHub App installation only applies to github.com repos. Any other
	// host must never see a GitHub token (git sends it after a 401).
	if owner, _ := splitGithubURL(repoURL); owner == "" {
		installationID = 0
	}
	// Auto-resolve from the GH-app cache when the user didn't pin
	// one. Catches the common "I installed the App on my org but
	// forgot to plumb the installation ID into the project" case —
	// the cache already has the installation→repo map from the
	// install-callback flow, so we can look it up without a network
	// round-trip. Best-effort: a resolver miss falls through to the
	// existing unauth-clone path.
	if installationID == 0 && s.InstallResolver != nil {
		if owner, repoName := splitGithubURL(repoURL); owner != "" {
			if id, err := s.InstallResolver.ResolveInstallationForRepo(ctx, owner, repoName); err == nil && id > 0 {
				installationID = id
			}
		}
	}

	sha := req.Ref
	// manual = no explicit ref (CLI/UI trigger, system redeploy). The
	// webhook path always carries the pushed SHA.
	manual := req.Ref == ""
	// userRef = a person or API client named the commit. Webhooks carry
	// GitHub's own SHA and keep the SHA-keyed CR name for redelivery dedup.
	userRef := !manual && (req.TriggeredBy == "user" || req.TriggeredBy == "api")
	if userRef {
		// Some UIs copy SHAs in uppercase; git treats them the same.
		req.Ref = strings.ToLower(strings.TrimSpace(req.Ref))
		sha = req.Ref
	}
	if userRef && !shaRE.MatchString(req.Ref) {
		return nil, false, fmt.Errorf("%w: ref %q is not a full 40-character commit SHA (use branch to build a branch head)", ErrInvalid, req.Ref)
	}
	refOnBranch := req.TrackedBranchOnly && shaRE.MatchString(req.Ref)
	if refOnBranch && (targetEnv == nil || targetEnv.Spec.Kind != "preview") {
		if err := s.checkRefOnBranch(ctx, installationID, repoURL, branch, req.Ref); err != nil {
			return nil, false, err
		}
	}
	if manual {
		sha = s.resolveBranchHead(ctx, installationID, repoURL, branch, project, service, ns, repoTokenSecretOf(svcCR))
	}
	syntheticRef := !shaRE.MatchString(sha)
	if syntheticRef {
		// Slugify the branch first: it flows straight into spec.Ref, the
		// image tag (ImageTag), and the kuso.sislelabs.com/build-ref Job
		// label. A branch like "deploy/kuso" carries a '/', which is
		// illegal in both a Docker tag and a kube label value — the Job
		// create then fails ("a valid label must consist of alphanumeric
		// characters, '-', '_' or '.'"), no build pod ever appears, and
		// the service is stuck at 0 replicas. shortRef is the same
		// slugifier buildCRName already applies to keep the CR name legal.
		sha = suffixedRef(branch, strconv.FormatInt(time.Now().UnixMilli(), 36))
	}
	// identity separates builds of one commit that promote to different
	// branches or bake a different preview env's vars.
	identity := buildIdentitySuffix(branch, req.PreviewEnv)

	// Dedup concurrent Create calls for the same (project, service, sha).
	// A retried GitHub webhook (or two webhooks racing the same push) used
	// to spawn duplicate KusoBuild + clone-token secrets — kaniko would
	// fail on the second one with "secret already exists" or worse, both
	// would race to push the same image tag. We only dedup on real SHAs;
	// synthetic refs already carry a unix-ms suffix so they're already
	// unique-by-construction. Manual triggers skip it too: they get a
	// unique CR name below and coalesce under the service lock instead.
	if !syntheticRef && !manual {
		key := inFlightKey(project, service, sha+"/"+identity)
		entry := &inFlightEntry{done: make(chan struct{})}
		if existing, loaded := s.inFlight.LoadOrStore(key, entry); loaded {
			// Another goroutine is already creating this build. Wait for
			// it and return Conflict so the caller treats this as "no-op,
			// already running" — which is exactly what GitHub's retry
			// path needs.
			prev := existing.(*inFlightEntry)
			select {
			case <-prev.done:
			case <-ctx.Done():
				return nil, false, ctx.Err()
			}
			return nil, false, fmt.Errorf("%w: build for %s/%s@%s already in flight",
				ErrConflict, project, service, shortRef(sha))
		}
		defer func() {
			s.inFlight.Delete(key)
			close(entry.done)
		}()
	}

	// Admission control: cap cluster-wide simultaneous builds so a
	// monorepo push storm doesn't OOM the single-box node. Blocks up
	// to AdmitTimeout for a slot; ErrConflict on timeout. Released
	// when the build CR is created (the kaniko Job pod is what
	// actually consumes node resources, but we hold the slot until
	// CR creation so the operator's helm render is bounded too).
	release, capHit, err := s.admitBuild(ctx, project)
	if err != nil {
		return nil, false, err
	}
	defer release()

	// tagRef names both the CR and the pushed image tag.
	tagRef := sha
	if (manual || userRef || req.Retry) && !syntheticRef {
		// A resolved HEAD is usually already built (redeploying an
		// unchanged branch), and that build owns the SHA-keyed name; the
		// same goes for a commit someone asks to rebuild by SHA.
		// Suffix like a synthetic ref so the manual build gets its own CR
		// AND its own image tag: pushing over the tag production already
		// runs changed nothing in the env spec, so pods never rolled and
		// nodes with the old layers cached kept serving the old build.
		tagRef = sha[:12] + "-" + strconv.FormatInt(time.Now().UnixMilli(), 36)
	}
	buildName := buildCRName(project, service, tagRef)
	// Per-service serialization. Without this, two simultaneous Create
	// calls (different SHAs) both pass findActiveForService with no
	// active build, both decide queued=false, both render Jobs in
	// parallel — defeating the queue model. The mutex covers the
	// active-check through CR creation so the queued/active decision
	// is atomic w.r.t. the etcd state. SHA-level dedup happens above
	// (inFlight); this is the broader serialization needed for
	// different-SHA-same-service.
	svcLock := s.serviceLockFor(project, service)
	svcLock.Lock()
	defer svcLock.Unlock()

	if !manual && !userRef && !req.Retry && !syntheticRef {
		name, ref, nerr := s.webhookBuildName(ctx, ns, project, service, sha, branch, defaultBranch, req.PreviewEnv, identity)
		if errors.Is(nerr, ErrConflict) && req.PreviewEnv == "" {
			head := func() string {
				return s.resolveBranchHead(ctx, installationID, repoURL, branch, project, service, ns, repoTokenSecretOf(svcCR))
			}
			back, again, berr := s.pushBack(ctx, ns, project, service, sha, branch, defaultBranch, head, req.TriggeredByUser, nerr)
			if berr != nil || back != nil {
				return back, back != nil, berr
			}
			name, ref, nerr = buildCRName(project, service, again), again, nil
		}
		if nerr != nil {
			return nil, false, nerr
		}
		buildName, tagRef = name, ref
	}

	// Coalesce rapid synthetic-ref redeploys. A user spam-clicking
	// Redeploy generates one synthetic ref per click (each carries a
	// unix-ms suffix → unique). Without coalescing, all 10 clicks
	// queue and the user sees a stack of ghost rows. We treat
	// "another build for the same (project, service, branch) created
	// in the last 30s that's still queued/pending/running" as the
	// same-intent retry → return that build, no new CR.
	//
	// Only applies when the caller did NOT specify an explicit ref —
	// webhook-triggered builds carry a real SHA and dedup via the
	// inFlight map above. The 30s window is roughly "two redeploy
	// clicks within human reaction time"; longer windows risk
	// coalescing genuinely-distinct intents.
	// A resolved HEAD only coalesces into a build of that same commit
	// (or a synthetic one, whose commit is unknown); an in-flight build
	// of an older commit is a different intent.
	previewTarget, targetGroup := req.PreviewEnv, ""
	switch {
	case targetEnv == nil || previewTarget != "":
	case targetEnv.Spec.Kind == "preview":
		previewTarget = targetEnv.Name // a manual redeploy of a preview env
	default:
		targetGroup = envGroupName(targetEnv, fqn)
	}
	if manual {
		if existing, err := s.findRecentForBranch(ctx, ns, project, fqn, branch, req.DryRun, previewTarget, targetGroup, 30*time.Second); err == nil && existing != nil {
			if syntheticRef || !shaRE.MatchString(existing.Spec.Ref) || existing.Spec.Ref == sha {
				return existing, true, nil
			}
		}
	}

	// Coolify-aligned queueing: if another build is in flight for this
	// service OR the cluster/project cap is full, mark the new CR as
	// queued instead of refusing it. The build poller's dispatcher
	// (see Poller.dispatchQueued) promotes the queued build once an
	// active slot frees up. The chart doesn't render a Job until the
	// build-state=queued label is removed, so a queued CR consumes
	// no node resources.
	gateCI := s.shouldGateOnCI(svcCR, req, repoURL, sha, installationID)
	queued := capHit || gateCI
	if !queued {
		// LIVE read (not the informer cache) inside the per-service lock so
		// the active-check is read-your-writes: a Create ~50ms earlier whose
		// CR hasn't reached the cache yet is still seen here, closing the
		// single-process double-active-CR TOCTOU. See findActiveForServiceLive
		// — cross-replica double-creation still needs leader-gating /
		// server-side enforcement and is out of scope for this pass.
		// A failed check queues too: starting anyway could run two builds
		// of one service at once, while a queued build is dispatched as
		// soon as the poller can see the slot is free.
		if active, err := s.findActiveForServiceLive(ctx, ns, project, fqn); err != nil || (active != "" && active != buildName) {
			queued = true
		}
	}
	imageRepo := fmt.Sprintf("%s/%s/%s", RegistryHost, project, service)

	// Strategy mirrors KusoService.spec.runtime. The chart switches on
	// `strategy: dockerfile|nixpacks` to pick the kaniko args + the
	// optional nixpacks-plan init container. Empty defaults to dockerfile.
	//
	// `worker` is a *runtime*, not a build strategy — it means "run
	// with a custom command, no Ingress". A worker that builds its own
	// repo (no FromService — guarded above) still produces an image
	// from a Dockerfile; the KusoBuild.spec.strategy CRD enum only
	// accepts dockerfile|nixpacks|buildpacks|static, so mapping the
	// literal "worker" through here produced an invalid CR and a 500.
	// Self-building workers build from a Dockerfile.
	strategy := svcCR.Spec.Runtime
	if strategy == "" || strategy == "worker" {
		strategy = "dockerfile"
	}

	// Preflight: when we have a github URL + an installation, verify
	// the App can actually see the repo. Costs one HTTP round-trip
	// (~150ms); saves the user a 30-60s "kaniko spins, fails to
	// clone, helm uninstalls, status=failed" cycle when the App was
	// never installed on the repo's owner. We never block on a
	// resolver miss for public github URLs (installationID still 0)
	// — those clone unauthenticated and that's fine.
	if _, ok := s.RepoAccess.(RepoIdentifier); ok {
		var err error
		if repoURL, err = s.identifyRepo(ctx, ns, proj, svcCR, installationID, repoURL); err != nil {
			return nil, false, err
		}
	} else if installationID > 0 && s.RepoAccess != nil {
		if owner, repoName := splitGithubURL(repoURL); owner != "" {
			if err := s.RepoAccess.CheckRepoAccess(ctx, installationID, owner, repoName); err != nil {
				return nil, false, repoLookupError(owner, repoName, err)
			}
		}
	}

	// Taken before the check below, so a newer commit's build created after
	// it also carries the later trigger.
	triggeredAt := time.Now().UTC().Format(time.RFC3339Nano)
	if req.TriggeredBy == "webhook" && req.PreviewEnv == "" && !req.Forced && !syntheticRef && installationID > 0 {
		if newer := s.supersededBy(ctx, ns, project, service, branch, sha, repoURL, installationID, defaultBranch); newer != "" {
			slog.Default().Info("push build skipped: a newer commit of the branch is already built",
				"project", project, "service", service, "branch", branch, "ref", sha, "newer", newer)
			return nil, false, fmt.Errorf("%w: %s is older than %s, which is already built for branch %s", ErrConflict, shortRef(sha), shortRef(newer), branch)
		}
	}

	buildEnvVars, builtFor, err := s.buildEnvVarsFor(ctx, ns, project, service, branch, defaultBranch, svcCR, req.PreviewEnv, targetEnv)
	if err != nil {
		return nil, false, err
	}

	buildEnv, err := s.resolveBuildEnv(ctx, ns, buildEnvVars)
	if err != nil {
		return nil, false, err
	}

	// The chart's clone init container reads $GITHUB_INSTALLATION_TOKEN
	// from a secret named "<release>-token" with key "token". The
	// release name == the KusoBuild CR name. Mint a fresh installation
	// token and write the secret BEFORE creating the CR so the operator's
	// helm render finds it the moment the Job pod schedules.
	tokenOwner, tokenRepo := splitGithubURL(repoURL)
	// Carry provider + tokenSecret onto the build CR so the clone
	// init container knows GitHub vs GitLab and where the GitLab
	// token lives. Dropping these would make a GitLab private clone
	// fall back to a token-less (and thus failing) clone.
	buildRepo := &kube.KusoRepoRef{URL: repoURL, Path: repoPath, Provider: repoProviderOf(svcCR), TokenSecret: repoTokenSecretOf(svcCR)}
	// A pull request's .gitmodules is its author's, who may not be able to
	// read these repos.
	if previewTarget == "" && !req.DryRun && svcCR.Spec.Repo != nil {
		buildRepo.PrivateSubmodules = kube.SubmodulesOf(repoURL, svcCR.Spec.Repo.PrivateSubmodules)
	}
	if err := s.ensureCloneTokenSecret(ctx, ns, buildName, installationID, tokenOwner, tokenRepo, buildRepo); err != nil {
		return nil, false, fmt.Errorf("clone token secret: %w", err)
	}
	// Ensure the per-service build cache PVC exists. Kept best-effort:
	// the kusobuild chart's cache mount is gated on .Values.cache.enabled
	// (set true when the PVC name is non-empty). If the PVC create
	// fails for any reason, we proceed without caching — the build is
	// slower but still correct.
	cachePVC := ""
	if !queued && !buildCacheDisabled(proj) && strategyUsesCachePVC(strategy) {
		// Only ensure the PVC for the build that will actually run.
		// Queued CRs don't render Jobs, and the PVC is only consumed
		// at Job render time anyway. The dispatcher promote path
		// re-runs ensure when it patches in spec.image (so a queued
		// CR promoted later still gets the cache).
		preview := req.PreviewEnv != "" || (targetEnv != nil && targetEnv.Spec.Kind == "preview")
		cachePVC = s.ensureBuildCachePVC(ctx, ns, fqn, svcCR, 5, preview)
	}

	labels := map[string]string{
		"kuso.sislelabs.com/project": project,
		// Clamped: project (≤40) + "-" + service (≤32) can reach 73, past
		// kube's 63-byte label ceiling, and the apiserver rejects the
		// whole Create with a 422 rather than truncating.
		"kuso.sislelabs.com/service":   clampLabelValue(fqn),
		"kuso.sislelabs.com/build-ref": shortRef(sha),
	}
	annos := map[string]string{}
	if queued {
		// build-state=queued tells the operator's watch selector to
		// skip reconciling this CR — no Job rendered, no resources
		// consumed. Poller.dispatchQueued promotes it (removes the
		// label, stamps phase=pending) when the active build for the
		// same service finishes.
		labels["kuso.sislelabs.com/build-state"] = "queued"
		annos[annPhase] = "queued"
	}
	if gateCI {
		annos[annCIGate] = ciGateWaiting
		annos[annCIGateSince] = time.Now().UTC().Format(time.RFC3339)
		annos[annMessage] = "waiting for GitHub CI checks to pass"
	}
	// Trigger context — captured from the request handler. user/api/
	// webhook/system distinguishes the four valid sources; the user
	// field is the username for "user" source (otherwise the bot/
	// webhook identity). commitMessage comes from the GitHub webhook
	// when available.
	if req.TriggeredBy != "" {
		annos[annTriggerSource] = req.TriggeredBy
	}
	if req.TriggeredByUser != "" {
		annos[annTriggerUser] = req.TriggeredByUser
	}
	if req.CommitMessage != "" {
		annos[annCommitMessage] = req.CommitMessage
	}
	if manual && !syntheticRef {
		annos[annRefFromBranch] = "true"
	}
	// A fork's commit is served by the repo's own URL, so one that gets the
	// private submodules must be on the branch whoever asks for it.
	if refOnBranch || len(buildRepo.PrivateSubmodules) > 0 && shaRE.MatchString(sha) {
		annos[AnnRefOnBranch] = "true"
	}
	annos[annImageTag] = ImageTag(tagRef)
	annos[annTriggeredAt] = triggeredAt
	if req.CommitStatusContext != "" {
		annos[annCommitStatusContext] = req.CommitStatusContext
	}
	if req.BumpMajor {
		annos[annBumpMajor] = "true"
	}
	if targetGroup != "" {
		annos[AnnTargetEnv] = targetGroup
	}
	if previewTarget != "" {
		annos[AnnPreviewEnv] = previewTarget
		if penv, perr := s.Kube.GetKusoEnvironment(ctx, ns, previewTarget); perr == nil && penv != nil && penv.Spec.PullRequest != nil {
			annos[AnnPreviewPR] = strconv.Itoa(penv.Spec.PullRequest.Number)
		}
	}
	spec := kube.KusoBuildSpec{
		Project:              project,
		Service:              fqn,
		Ref:                  sha,
		Branch:               branch,
		Repo:                 buildRepo,
		GithubInstallationID: installationID,
		Strategy:             strategy,
		Dockerfile:           svcCR.Spec.Dockerfile,
		DryRun:               req.DryRun,
		// Carry strategy-specific configuration from the service
		// spec onto the build CR so the helm chart can render the
		// right command line. Empty pointers leave the chart on
		// its defaults.
		Static:     svcCR.Spec.Static,
		Buildpacks: svcCR.Spec.Buildpacks,
		// Build-time env config (see KusoServiceSpec): --build-arg inputs
		// and the sentinel-baked public-env names. Plain pass-through —
		// the build Job + env chart consume these.
		BuildArgs: buildArgsFor(svcCR, builtFor),
		PublicEnv: svcCR.Spec.PublicEnv,

		StrictBuildSecrets: svcCR.Spec.StrictBuildSecrets,
	}
	if len(buildEnv) > 0 {
		spec.BuildEnv = buildEnv
	}
	if !queued {
		spec.Image = &kube.KusoImage{Repository: imageRepo, Tag: ImageTag(tagRef)}
	}
	if cachePVC != "" {
		spec.Cache = &kube.KusoBuildCache{PVCName: cachePVC}
	}
	s.applyBuildSettings(ctx, ns, &spec)
	// Note: when queued, spec.Image is intentionally nil. The kusobuild
	// chart's job.yaml gates Job rendering on `.Values.image.tag` —
	// without the image set, no Job is rendered and the CR sits idle
	// until the dispatcher patches in the image (Poller.dispatchQueued).
	// This is what keeps queued CRs cheap (no kaniko pod, no resources)
	// without needing operator-side changes that require an operator-
	// image rebuild to ship.
	// OwnerReferences: cascade-delete the build CR when its parent
	// KusoService is deleted. Without this, deleting a service leaves
	// orphan KusoBuild records (and any queued builds whose Job never
	// rendered) accumulating in the namespace forever. The
	// kusoservice CRD's helm release stays a peer of the build, so
	// the operator's own uninstall finalizer doesn't conflict.
	owners := []metav1.OwnerReference{}
	if svcCR != nil && svcCR.UID != "" {
		owners = append(owners, metav1.OwnerReference{
			APIVersion: "application.kuso.sislelabs.com/v1alpha1",
			Kind:       "KusoService",
			Name:       svcCR.Name,
			UID:        svcCR.UID,
			// blockOwnerDeletion=false: don't block service delete on
			// build cleanup. controller=false: build CR is not
			// reconciled because of its owner relationship; helm-
			// operator picks it up on its own watch.
		})
	}
	build := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{
			Name:            buildName,
			Labels:          labels,
			Annotations:     annos,
			OwnerReferences: owners,
		},
		Spec: spec,
	}
	created, cerr := s.Kube.CreateKusoBuild(ctx, ns, build)
	if apierrors.IsAlreadyExists(cerr) {
		// The token Secret under this name belongs to the existing build.
		return nil, false, fmt.Errorf("%w: build %s already exists", ErrConflict, buildName)
	}
	if cerr != nil {
		// No CR will ever adopt the token minted above; drop it now
		// rather than leave a live installation token behind.
		s.deleteCloneTokenSecret(ns, buildName)
		return nil, false, fmt.Errorf("create build %s: %w", buildName, cerr)
	}
	if !queued {
		s.noteBuildStarted(ns, buildName, project)
	}
	// Adopt the clone-token Secret under the freshly-created KusoBuild CR
	// so it cascade-deletes with the build (retention sweep, project
	// delete, or manual CR delete). The Secret had to be created BEFORE
	// the CR (the operator's helm render needs it the moment the Job
	// pod schedules), so its ownerRef can only be stamped now that the
	// CR's UID exists. Without this the Secret leaks whenever the
	// terminal-transition delete is skipped (build stuck, poller missed
	// the terminal edge) — the Job's TTL does NOT reap it (the Secret is
	// not owned by the Job). Best-effort: a failure here just falls back
	// to the explicit delete on terminal transition.
	if created != nil && created.UID != "" {
		s.adoptCloneTokenSecret(ctx, ns, buildName, string(created.UID))
	}
	return created, false, nil
}

// checkBuildable refuses the services that never get a KusoBuild.
func checkBuildable(svcCR *kube.KusoService, project, service string) error {
	// runtime=image services don't go through kaniko at all — the
	// chart pulls the image straight from the registry. A "redeploy"
	// click for one of these is handled at the env level (image tag
	// re-stamp + helm reconcile) and never lands here. Refusing
	// keeps the build pipeline honest: KusoBuild CRs only exist for
	// services that actually build.
	if svcCR.Spec.RegistryImage() {
		return fmt.Errorf("%w: runtime=image services don't build — change image.tag and save the service spec to redeploy", ErrBuildsNothing)
	}
	// A runtime=worker service with FromService set reuses a sibling
	// service's image — it has nothing of its own to build. Refusing
	// here (same as runtime=image) keeps KusoBuild CRs only for
	// services that genuinely produce an image.
	if svcCR.Spec.Runtime == "worker" && svcCR.Spec.FromService != "" {
		return fmt.Errorf("%w: worker %q reuses %q's image — trigger a build on %q instead", ErrBuildsNothing, service, svcCR.Spec.FromService, svcCR.Spec.FromService)
	}
	// The buildpacks Job runs the CNB lifecycle without any buildpacks or
	// builder image, so it can never produce an image. Refuse instead of
	// starting a build that is guaranteed to fail.
	if svcCR.Spec.Runtime == "buildpacks" {
		return fmt.Errorf("%w: %s", ErrInvalid, BuildpacksUnsupported)
	}

	// The kubelet pulls the static builder image with the node credential,
	// which no BuildKit source policy covers.
	if st := svcCR.Spec.Static; st != nil && registryauth.ForeignBuildImage(project, st.BuilderImage) {
		return fmt.Errorf("%w: %s", ErrInvalid, registryauth.ForeignRepoReason("static.builderImage", project))
	}
	return nil
}

// buildRepo returns the validated clone URL and the path in it that service
// builds from.
func buildRepo(proj *kube.KusoProject, svcCR *kube.KusoService) (string, string, error) {
	repoURL := ""
	repoPath := "."
	if svcCR.Spec.Repo != nil {
		repoURL = svcCR.Spec.Repo.URL
		if svcCR.Spec.Repo.Path != "" {
			repoPath = svcCR.Spec.Repo.Path
		}
	}
	if repoURL == "" && proj.Spec.DefaultRepo != nil {
		repoURL = proj.Spec.DefaultRepo.URL
	}
	if repoURL == "" {
		return "", "", fmt.Errorf("%w: service has no repo URL configured", ErrInvalid)
	}
	// SECURITY: repoURL and branch are interpolated into the clone
	// init-container's /bin/sh script (buildcontroller/render.go). That
	// code single-quotes them via shellQuote, and shellQuote's own doc
	// comment claims "the kuso-server boundary validates repo URLs,
	// branches, and refs before stamping the CR" — which was NOT true:
	// nothing validated either field, leaving shellQuote as the only
	// barrier where the comment promised two. These checks make that
	// stated contract real, so a future edit to the quoting (or a new
	// interpolation site) isn't a single point of failure.
	if err := ValidateRepoURL(repoURL); err != nil {
		return "", "", fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	repoURL = NormalizeRepoURL(repoURL)
	return repoURL, repoPath, nil
}

// buildArgsFor is the service's build args with env's own over them. env is
// nil for a build that is no environment's in particular.
func buildArgsFor(svc *kube.KusoService, env *kube.KusoEnvironment) map[string]string {
	if env == nil || env.Spec.Overrides == nil || len(env.Spec.Overrides.BuildArgs) == 0 {
		return svc.Spec.BuildArgs
	}
	out := maps.Clone(svc.Spec.BuildArgs)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, env.Spec.Overrides.BuildArgs)
	return out
}

// buildEnvVarsFor returns the env vars a build resolves its build-time env
// from, and the environment they are of when it isn't the service itself.
func (s *Service) buildEnvVarsFor(ctx context.Context, ns, project, service, branch, defaultBranch string, svcCR *kube.KusoService, previewEnv string, targetEnv *kube.KusoEnvironment) ([]kube.KusoEnvVar, *kube.KusoEnvironment, error) {
	// Build-time env: stamp env vars onto the CR so the build job can use
	// them. Literals pass verbatim (baked as build args / ENV — apps that
	// read env at build, e.g. Next.js NEXT_PUBLIC_*, require this);
	// secret-sourced vars are stamped as kuso-secret-ref:// references that
	// the buildcontroller exposes only via non-persisting buildkit secret
	// mounts — plaintext secrets must never land on the CR or in image
	// layers (registry-read recoverable). Unresolvable refs are omitted,
	// not fatal.
	//
	// SECURITY (HIGH-2): for a PREVIEW build we must not resolve the parent
	// service's PRODUCTION env — that would bake the live production
	// DATABASE_URL / API keys into a PR-preview image, defeating the per-PR
	// isolation the dispatcher applies to the runtime pod (subscription
	// filtering + per-PR PG-clone secret swaps). Instead we resolve from
	// the preview KusoEnvironment's OWN env vars, whose secretKeyRefs
	// already point at the per-PR clone secrets. A preview thus gets its
	// own preview DB creds (or nothing) exposed to the build — never
	// production's.
	buildEnvVars := svcCR.Spec.EnvVars
	var from *kube.KusoEnvironment
	if previewEnv == "" {
		// A redeploy of a staging / custom / preview env (branch-matched or
		// asked for by name) bakes that env's vars, not production's.
		// When they can't be read the build is refused: which env's
		// credentials it needs is unknown, and the service's are production's.
		var envs []kube.KusoEnvironment
		if targetEnv == nil {
			var err error
			if envs, err = s.serviceEnvs(ctx, ns, project, service); err != nil {
				return nil, nil, fmt.Errorf("read the environments the build takes its variables from: %w", err)
			}
		}
		if src := buildEnvSource(envs, branch, defaultBranch, targetEnv); src != nil {
			buildEnvVars, from = src.Spec.EnvVars, src
		}
	}
	if previewEnv != "" {
		if penv, perr := s.Kube.GetKusoEnvironment(ctx, ns, previewEnv); perr == nil && penv != nil {
			// Use the preview env's isolated, post-swap vars.
			buildEnvVars, from = penv.Spec.EnvVars, penv
		} else {
			// Preview env not readable — refuse to fall back to the
			// service's production vars, which would leak prod secrets.
			// Drop build-time secret env entirely; plain build args still
			// flow via spec.BuildArgs. A preview that genuinely needs a
			// build-time DB URL gets it from its own env once the env CR
			// is readable on the next resync.
			slog.Default().Warn("preview build: preview env unreadable, skipping build-env resolution to avoid baking prod secrets",
				"env", previewEnv, "err", perr)
			buildEnvVars = nil
		}
	}
	return buildEnvVars, from, nil
}

// applyBuildSettings sets the registry transport, credentials and resources.
func (s *Service) applyBuildSettings(ctx context.Context, ns string, spec *kube.KusoBuildSpec) {
	// Admin-tunable build resources. When the operator has saved
	// non-default values via the Settings UI we stamp them onto the
	// CR so the chart's `.Values.resources` picks them up; missing
	// fields fall through to the chart's values.yaml defaults.
	settings := s.loadSettings(ctx)
	// Registry transport. The default in-cluster kuso-registry runs
	// plain HTTP on the cluster Service network, so kaniko needs
	// --insecure to push there. External registries (set via
	// settings.RegistryAuthSecret) MUST be HTTPS — flip allowInsecure
	// off in that case.
	spec.Registry = &kube.KusoBuildRegistry{
		AllowInsecure: settings.RegistryAuthSecret == "",
	}
	if settings.RegistryAuthSecret != "" {
		spec.Auth = &kube.KusoBuildAuth{
			SecretName: settings.RegistryAuthSecret,
			Registry:   settings.RegistryHost,
		}
	} else if s.RegistryAuth != nil {
		// Mirror the kuso-registry credential into the build's namespace
		// so the push still works once the registry requires auth. A
		// failure here leaves the build anonymous, which is still correct
		// while auth is off.
		if name, aerr := s.RegistryAuth.EnsurePushSecret(ctx, ns); aerr != nil {
			slog.Default().Warn("build: registry push secret unavailable; pushing anonymously", "ns", ns, "err", aerr)
		} else if name != "" {
			spec.Auth = &kube.KusoBuildAuth{SecretName: name, Registry: RegistryHost}
		}
	}
	if s.BuildkitTLS != nil {
		// The Job mounts this Secret optionally and falls back to
		// plaintext without it, so a failure only matters once the
		// daemon requires TLS; the build then fails to connect.
		if _, terr := s.BuildkitTLS.EnsureClientSecret(ctx, ns); terr != nil {
			slog.Default().Warn("build: buildkit client certificate unavailable", "ns", ns, "err", terr)
		}
	}
	if settings.MemoryLimit != "" || settings.MemoryRequest != "" ||
		settings.CPULimit != "" || settings.CPURequest != "" {
		spec.Resources = &kube.KusoBuildResources{}
		if settings.MemoryRequest != "" || settings.CPURequest != "" {
			spec.Resources.Requests = &kube.KusoResourceQty{
				CPU: settings.CPURequest, Memory: settings.MemoryRequest,
			}
		}
		if settings.MemoryLimit != "" || settings.CPULimit != "" {
			spec.Resources.Limits = &kube.KusoResourceQty{
				CPU: settings.CPULimit, Memory: settings.MemoryLimit,
			}
		}
	}
}

// webhookBuildName picks the CR name and tag ref for a webhook build of
// sha. The SHA-keyed name stays the common case for production (default
// branch, no preview), so a redelivery of the same push lands on an
// existing CR and is reported as ErrConflict before any token is minted.
// Every other branch and every preview is qualified by identity, always:
// each bakes its own build-time env, and the CR whose existence used to
// trigger the suffix is swept after 24h while its image lives on in the
// registry (BLOB-1: a staging build then pushed over production's tag).
//
// The chosen tag is then checked against the registry. A tag that exists
// with no CR claiming it was pushed by a build whose CR was swept;
// pushing over it changes what every cold pull of a running env gets
// without the env spec changing, so the build gets a unique tag instead.
//
// Callers hold the per-service lock, so the live reads here see every
// earlier Create for this service from this process.
func (s *Service) webhookBuildName(ctx context.Context, ns, project, service, sha, branch, defaultBranch, previewEnv, identity string) (string, string, error) {
	name := buildCRName(project, service, sha)
	existing, err := s.Kube.GetKusoBuild(ctx, ns, name)
	switch {
	case apierrors.IsNotFound(err):
		existing = nil
	case err != nil:
		return "", "", fmt.Errorf("check existing build %s: %w", name, err)
	}
	if existing != nil && existing.Spec.Branch == branch && existing.Annotations[AnnPreviewEnv] == previewEnv {
		return "", "", fmt.Errorf("%w: build %s already exists for this commit", ErrConflict, name)
	}
	ref := sha
	if existing != nil || branch != defaultBranch || previewEnv != "" {
		ref = sha[:12] + "-" + identity
		name = buildCRName(project, service, ref)
		if _, err := s.Kube.GetKusoBuild(ctx, ns, name); err == nil {
			return "", "", fmt.Errorf("%w: build %s already exists for this commit and branch", ErrConflict, name)
		} else if !apierrors.IsNotFound(err) {
			return "", "", fmt.Errorf("check existing build %s: %w", name, err)
		}
	}
	if s.registryTagTaken(ctx, project, service, ImageTag(ref)) {
		ref = sha[:12] + "-" + strconv.FormatInt(time.Now().UnixMilli(), 36)
		name = buildCRName(project, service, ref)
	}
	return name, ref, nil
}

// registryTagTaken reports whether project/service:tag already exists in
// the in-cluster registry. A failed probe counts as taken: a fresh unique
// tag costs one cache miss, an overwrite can't be undone. Without a
// registry client (external registry) nothing can be known and the
// identity suffix is the only protection.
func (s *Service) registryTagTaken(ctx context.Context, project, service, tag string) bool {
	if s.Images == nil {
		return false
	}
	repo := project + "/" + service
	dg, err := s.Images.ResolveTagDigest(ctx, repo, tag)
	if err != nil {
		slog.Default().Warn("build: registry tag probe failed; using a unique tag", "repo", repo, "tag", tag, "err", err)
		return true
	}
	return dg != ""
}

// adoptCloneTokenSecret stamps an ownerReference to the KusoBuild CR onto
// the <buildName>-token Secret so kube garbage-collects it when the build
// CR is deleted. Best-effort; logged at warn on failure.
func (s *Service) adoptCloneTokenSecret(ctx context.Context, ns, buildName, buildUID string) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return
	}
	patch := fmt.Sprintf(
		`{"metadata":{"ownerReferences":[{"apiVersion":"application.kuso.sislelabs.com/v1alpha1","kind":"KusoBuild","name":%q,"uid":%q,"blockOwnerDeletion":false,"controller":false}]}}`,
		buildName, buildUID,
	)
	if _, err := s.Kube.Clientset.CoreV1().Secrets(ns).Patch(
		ctx, buildName+"-token", types.MergePatchType, []byte(patch), metav1.PatchOptions{},
	); err != nil && !apierrors.IsNotFound(err) {
		slog.Default().Warn("adopt clone-token secret", "build", buildName, "ns", ns, "err", err)
	}
}

// ImageTag returns the canonical image tag for a ref: 12-char SHA prefix
// for full SHAs, otherwise the ref verbatim. Exported for the GitHub
// webhook handler in Phase 6.
// (ImageTag / buildCRName / shortRef / buildCacheDisabled /
// GithubInstallationID / splitGithubURL moved to refs.go alongside
// containerNames / completedCondition. This file keeps the
// stateful Service surface; refs.go holds the pure helpers.)

// ---- Status poller -------------------------------------------------------

// Poller watches kaniko Jobs rendered for KusoBuilds and stamps their
// outcome onto KusoBuild.status. On success it patches the production
// KusoEnvironment with the new image tag.
// EventEmitter is the (notify.Dispatcher.Emit) signature the poller
// calls when a build transitions. Kept as an interface here so the
// builds package doesn't pull in notify (avoids an import cycle if
// notify ever wants build types). Nil emitter = silent.

// tailBuildLogLines grabs the last `lines` log lines from the build's
// container pods, split for the failure classifier (which walks them in
// reverse looking for known patterns) and the failure card's excerpt.
// Best-effort: bounded by a 5s deadline, kube errors are swallowed, nil
// when no pod / no logs are available; falls back to init containers when
// the main container has no logs.
func (p *Poller) tailBuildLogLines(ctx context.Context, ns string, b *kube.KusoBuild, lines int) []string {
	if p == nil || p.Svc == nil || p.Svc.Kube == nil || b == nil || lines <= 0 {
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pods, err := p.Svc.Kube.Clientset.CoreV1().Pods(ns).List(lctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{"app.kubernetes.io/instance": b.Name}),
	})
	if err != nil || len(pods.Items) == 0 {
		return nil
	}
	// Sort: most-recently-created pod first. Failed builds with retries
	// can leave older pods behind, and the latest one is where the
	// actual failure lives.
	pod := &pods.Items[0]
	for i := 1; i < len(pods.Items); i++ {
		if pods.Items[i].CreationTimestamp.After(pod.CreationTimestamp.Time) {
			pod = &pods.Items[i]
		}
	}
	tail := int64(lines)
	tryNames := buildLogContainerOrder(pod)
	for _, c := range tryNames {
		req := p.Svc.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pod.Name, &corev1.PodLogOptions{
			Container: c,
			TailLines: &tail,
		})
		stream, err := req.Stream(lctx)
		if err != nil {
			continue
		}
		buf := make([]byte, 4096)
		var data []byte
		for {
			n, rerr := stream.Read(buf)
			if n > 0 {
				data = append(data, buf[:n]...)
			}
			if rerr != nil {
				break
			}
		}
		stream.Close()
		s := strings.TrimSpace(string(data))
		if s != "" {
			ls := strings.Split(failures.StripEscapes(s), "\n")
			if len(ls) > lines {
				ls = ls[len(ls)-lines:]
			}
			return ls
		}
	}
	return nil
}

// buildLogContainerOrder lists the build pod's containers in the order
// their logs are worth reading: any that exited non-zero first (the one
// that actually failed), then the main container (build output), then
// init containers. Without the first group a clone failure was read off
// cache-init, which prints disk-usage lines and always succeeds, so the
// classifier never saw the git error.
func buildLogContainerOrder(pod *corev1.Pod) []string {
	failed := map[string]bool{}
	var out []string
	statuses := append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...)
	for _, cs := range statuses {
		if t := cs.State.Terminated; t != nil && t.ExitCode != 0 && !failed[cs.Name] {
			failed[cs.Name] = true
			out = append(out, cs.Name)
		}
	}
	for _, n := range append(containerNames(pod.Spec.Containers), containerNames(pod.Spec.InitContainers)...) {
		if !failed[n] {
			out = append(out, n)
		}
	}
	return out
}

// joinLastN joins the last n lines (or all of them if fewer) with
// newlines. Used to turn the classifier's tail slice back into the
// short string the Discord card embeds — keeping the slice as the
// source of truth means the card and the classifier never disagree
// about what "the tail" was.
func joinLastN(lines []string, n int) string {
	if len(lines) == 0 || n <= 0 {
		return ""
	}
	if n > len(lines) {
		n = len(lines)
	}
	return strings.Join(lines[len(lines)-n:], "\n")
}

// buildFailureURL composes the failed-build deep-link. Same shape as
// buildEventURL but appends a tab hint so the click lands the user
// directly inside the right tab of the service overlay (Variables for
// missing-env, Logs for build_command_failed, Settings for image-pull).
// Empty project/service falls back to "" — the popover row renders a
// non-clickable card in that case.
func buildFailureURL(project, service string, c failures.Classification) string {
	base := buildEventURL(project, service)
	if base == "" {
		return ""
	}
	if c.Tab == "" {
		return base
	}
	url := base + "?tab=" + string(c.Tab) + "&kind=" + string(c.Kind)
	if c.LineNum > 0 {
		url += "&highlight=" + strconv.Itoa(c.LineNum)
	}
	return url
}

// LogArchiver persists, at terminal-phase transition, the artifacts the
// deployments-tab needs to survive KusoBuild CR + pod GC:
//   - SaveBuildLog: the last N lines of the build pod's logs.
//   - SaveBuildRecord: the build SUMMARY (commit/image/status/timing/
//     who) so the tab still lists the build after retention deletes the
//     CR. Takes the already-derived summary fields so builds doesn't
//     import the db package's record type.
//
// Implemented by db.DB; kept as a small interface so tests don't have to
// spin up Postgres.
type LogArchiver interface {
	SaveBuildLog(ctx context.Context, buildName, project, service, phase, logs string) error
	SaveBuildRecord(ctx context.Context, r BuildArchiveRecord) error
}

// BuildArchiveRecord is the summary the poller hands to the archive. A
// builds-package-local mirror of db.BuildRecord so the LogArchiver
// interface doesn't drag the db package into builds.
type BuildArchiveRecord struct {
	BuildName string
	Project   string
	Service   string
	// BuiltAs is the service's name when the image was pushed, "" when that
	// is Service.
	BuiltAs         string
	Branch          string
	CommitSha       string
	CommitMessage   string
	ImageTag        string
	Status          string
	StartedAt       string
	FinishedAt      string
	TriggeredBy     string
	TriggeredByUser string
	ErrorMessage    string
	// PreviewEnv, PreviewPR and TargetEnv keep AnnPreviewEnv, AnnPreviewPR
	// and AnnTargetEnv, so a rollback to the archived build can check them.
	PreviewEnv string
	PreviewPR  string
	TargetEnv  string
	// BuildCheck: a dry run that only checks a dependency bump builds.
	BuildCheck bool
}

type Poller struct {
	Svc      *Service
	Interval time.Duration
	Logger   *slog.Logger
	// Notifier receives build.{started,succeeded,failed} events.
	// Optional: nil → no notifications.
	Notifier EventEmitter
	// LogArchive snapshots the kaniko pod's tail logs into SQLite at
	// terminal phase. Optional: nil → no archive (pod logs vanish on
	// TTL as before).
	LogArchive LogArchiver
	// ReleaseRunner runs the pre-deploy release Job (KusoService.spec.
	// release.command) before promoting the new image tag onto an env's
	// deployment. Optional: nil → release hooks are silently skipped
	// (test fixtures, legacy main.go). Production wires this from
	// releaserun.New(kube.Client).
	ReleaseRunner ReleaseRunner

	// Snapshotter takes a pre-deploy backup of subscribed postgres addons
	// before the release hook runs, when the env opts in via
	// spec.snapshotBeforeDeploy. Optional: nil → snapshots skipped.
	Snapshotter Snapshotter

	// ImageDeleter unties registry image tags for builds that age out of
	// the rollback window (imageRetentionWindow). ImageRecords supplies
	// archived build summaries so the window spans builds whose CR is
	// already gone. Both optional: nil → image-retention sweep is
	// skipped (CR/log retention still runs). Wired in main.go to the
	// in-cluster registry + db adapter.
	ImageDeleter ImageDeleter
	ImageRecords ImageRecordLister

	// podsByInstance replaces the pod cache in tests.
	podsByInstance func(ns, env string) ([]*corev1.Pod, bool)

	// ImageCopier copies a sibling build's image for builds that reuse it
	// (reuse.go). nil → every reusing build falls back to a real build.
	ImageCopier ImageCopier

	// VulnGate scans a built image before promotion (vulngate.go).
	// Optional: nil → promote without scanning.
	VulnGate VulnGate
	// VulnGateBlockOnTimeout: a build whose scan hasn't finished within
	// vulnGateMaxWait ends failed (not promoted) instead of promoting
	// unscanned with a failed-open flag and a scan_failed notification.
	// Off by default so a slow scanner never freezes deploys; set via
	// KUSO_VULN_GATE_ON_TIMEOUT=block.
	VulnGateBlockOnTimeout bool
	// vulnGateSeen: ns/build → when this process first gated it, the
	// fallback clock when the since-annotation doesn't stick.
	vulnGateMu   sync.Mutex
	vulnGateSeen map[string]time.Time
	vulnClock    func() time.Time // tests; nil = time.Now

	// CommitStatuses posts GitHub commit statuses as builds transition
	// (commit_status.go). Optional: nil → no statuses.
	CommitStatuses CommitStatusReporter
	// DeployVerdicts holds a bump build's deploy check at pending until
	// its verdict is in (commit_status.go). Optional: nil → off.
	DeployVerdicts DeployVerdictReader
	// OnBuildCheck hears a bump build check's success or failure once,
	// after its status was posted. It runs on the posting goroutine, so it
	// must not block. Optional.
	OnBuildCheck func(BuildCheckResult)
	statusMu     sync.Mutex
	statusPosted map[string]string // ns/build → key posted, until the informer shows the stamp
	statusRetry  map[string]statusRetryState
	// detached runs status posts + CI gate checks off the tick goroutine.
	detached detachedRunner

	// promoting tracks builds whose markSucceeded is running on a
	// detached goroutine, so successive poller ticks don't start a
	// second promotion for the same build. Keyed "<ns>/<build>".
	//
	// Why detached at all: markSucceeded runs the release hook
	// (ReleaseRunner.Run), which BLOCKS polling the migration Job to
	// completion — up to spec.release.timeoutSeconds + 30s, default
	// 930s. On the tick goroutine that stalled every other build's
	// status updates, the queue dispatcher, and the retention sweeps
	// cluster-wide; worse, the poller heartbeat is only stamped
	// between ticks, and readyz fails the leader after just 30s of
	// staleness (internal/http/probes.go) — so a slow migration made
	// the leader unready and got the pod recycled mid-migration.
	promotingMu sync.Mutex
	promoting   map[string]struct{}

	// waveMu guards waves: terminal results of push-wave members, so the
	// last member of a monorepo push posts one card (wave_notify.go).
	waveMu sync.Mutex
	waves  map[string]*waveRecord

	// archiveQueue dispatches archiveLogs work to a bounded worker
	// pool so a tick that finds 15 builds finishing simultaneously
	// doesn't block the leader poller for tens of seconds while it
	// streams pod logs serially. The buffer is sized for one tick
	// of typical concurrency; on overflow we drop the snapshot, log
	// at warn, and increment a metric — the build's terminal phase
	// is already persisted, only the log archive (a UX nice) is at
	// risk.
	archiveOnce  sync.Once
	archiveQueue chan archiveTask
}

// capTickInterval is how many poller intervals pass between per-service
// retention sweeps (runRetention). With the default 5s tick this works out to once
// every ~6min — short enough that a runaway redeploy loop can't
// outgrow retention in a typical leader-down window, long enough that
// the kube LIST cost is negligible.
const capTickInterval = 72

// capBuildsPerServiceMax is the per-service KusoBuild retention cap.
// History lives in BuildRecord (the Deployments tab) and rollback depth
// is imageRetentionWindow, so CRs past that only cost: every retained
// done build is decoded on each ~6 min sweep and held in the build
// informer (25k CRs at 500 services x 50, SCL-9). Overridable via
// KUSO_BUILD_RETENTION_PER_SERVICE.
const capBuildsPerServiceMax = 15

// imageRetentionWindow is how many of the most-recent SUCCEEDED builds
// of a service's production branch keep their registry image (the
// "rollback depth"), and how many of all its other builds together do. Older
// builds remain in the Deployments list (DB record) but their image tag
// is pruned, so they can't be rolled back to and don't consume registry
// space. Distinct from capBuildsPerServiceMax (which bounds CR count /
// reconcile cost): this bounds registry storage + rollback depth.
// Overridable via KUSO_BUILD_IMAGE_RETENTION.
const imageRetentionWindow = 5

// archiveTask is one queued snapshot job. The full ctx is captured
// rather than the request ctx because the worker outlives the
// markSucceeded/markFailed callsite.
type archiveTask struct {
	ns    string
	build *kube.KusoBuild
	phase string
}

// archiveWorkers is the size of the bounded pool that drains
// archiveQueue. Four workers cover the steady-state shape (up to
// four builds finishing in the same tick) without piling up enough
// concurrent kube round-trips to look like a stampede on a small
// apiserver.
const archiveWorkers = 4

// archiveBuffer caps the queue depth. Beyond this we drop newer
// snapshots to keep memory bounded. The same upper bound also acts
// as the per-tick coalescing window.
const archiveBuffer = 64

// startArchiveWorkers lazily spins up the bounded pool the first
// time the poller dispatches an archive task. Workers shut down
// when the poller's parent context fires.
func (p *Poller) startArchiveWorkers(ctx context.Context) {
	p.archiveOnce.Do(func() {
		p.archiveQueue = make(chan archiveTask, archiveBuffer)
		for i := 0; i < archiveWorkers; i++ {
			go p.archiveWorker(ctx)
		}
	})
}

func (p *Poller) archiveWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case t, ok := <-p.archiveQueue:
			if !ok {
				return
			}
			// Detached timeout per task — workers shouldn't share a
			// single ctx deadline across many in-flight snapshots.
			tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			p.archiveLogs(tctx, t.ns, t.build, t.phase)
			cancel()
		}
	}
}

// queueArchive submits an archive task to the pool. Non-blocking
// when the queue has headroom; on overflow we run synchronously as
// a last-resort fallback so a backed-up pool doesn't lose snapshots
// silently. (synchronous fallback shares the original poller goroutine
// — the same shape this whole change avoids — so we also log at
// warn so operators notice the saturation.)
func (p *Poller) queueArchive(ctx context.Context, ns string, b *kube.KusoBuild, phase string) {
	if p.LogArchive == nil {
		return
	}
	// Archive the build SUMMARY synchronously here (cheap, no I/O beyond
	// one upsert) so deployment history survives the CR's eventual
	// retention delete. Done at the terminal edge regardless of whether
	// the log-stream snapshot below succeeds — a build whose pods are
	// already GC'd still gets its record. Best-effort; a failure just
	// means the tab won't backfill this build after the CR is gone.
	p.archiveRecord(ctx, b, phase)
	// Run starts the pool with the poller's lifetime ctx; this fallback
	// only fires for callers that never went through Run. Never bind the
	// workers to the caller's per-task ctx (markSucceeded passes a 30-min
	// promote ctx) or they all exit when it expires and never restart.
	p.startArchiveWorkers(context.WithoutCancel(ctx))
	// archiveLogs writes b.Annotations on the worker goroutine while the
	// caller (markFailed) keeps reading b — hand the worker its own copy.
	t := archiveTask{ns: ns, build: copyBuild(b), phase: phase}
	select {
	case p.archiveQueue <- t:
	default:
		slog.Default().Warn("builds: archive queue saturated; running inline",
			"build", b.Name, "phase", phase, "depth", len(p.archiveQueue))
		p.archiveLogs(ctx, ns, b, phase)
	}
}

// archiveRecord snapshots the build's summary into the durable
// BuildRecord store at terminal phase, so the deployments tab can list
// the build after retention deletes its KusoBuild CR. Field extraction
// mirrors the handler's toBuildSummary (spec + annotation reads) so a
// record-derived row is indistinguishable from a live-CR-derived one.
func (p *Poller) archiveRecord(ctx context.Context, b *kube.KusoBuild, phase string) {
	ann := b.Annotations
	get := func(k string) string {
		if ann == nil {
			return ""
		}
		return ann[k]
	}
	rec := BuildArchiveRecord{
		BuildName:       b.Name,
		Project:         b.Spec.Project,
		Service:         strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-"),
		Branch:          b.Spec.Branch,
		CommitSha:       b.Spec.Ref,
		CommitMessage:   get(annCommitMessage),
		Status:          phase,
		StartedAt:       get(annStartedAt),
		FinishedAt:      get(annCompletedAt),
		TriggeredBy:     get(annTriggerSource),
		TriggeredByUser: get(annTriggerUser),
		ErrorMessage:    get(annMessage),
		PreviewEnv:      get(AnnPreviewEnv),
		PreviewPR:       get(AnnPreviewPR),
		TargetEnv:       get(AnnTargetEnv),
		BuildCheck:      isBuildCheck(b),
	}
	// A dry run pushes nothing; a tag here would hold a slot in the image
	// retention window once the CR is gone.
	if b.Spec.Image != nil && !b.Spec.DryRun {
		rec.ImageTag = b.Spec.Image.Tag
		if as := builtAs(b); as != rec.Service {
			rec.BuiltAs = as
		}
	}
	// Terminal-phase records must never archive with an empty
	// FinishedAt: the annotation lives on the API-server copy and the
	// in-memory `b` can predate the stamp (the transition paths mirror
	// it now, but any future caller can regress). Archive time IS the
	// terminal edge, so "now" is accurate to within a poll tick.
	if rec.FinishedAt == "" {
		switch phase {
		case "succeeded", "failed", "cancelled", "release-failed":
			rec.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		}
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := p.LogArchive.SaveBuildRecord(rctx, rec); err != nil {
		slog.Default().Warn("builds: archive record", "err", err, "build", b.Name)
	}
}

// Run blocks until ctx is cancelled, ticking every Interval and updating
// any KusoBuild whose phase is not yet succeeded/failed. Returns ctx.Err
// on shutdown. Errors from individual ticks are logged at warn so we
// never silently lose state changes — the previous "_ = err" silenced a
// real bug for an entire test cycle.
func (p *Poller) Run(ctx context.Context) error {
	if p.Interval <= 0 {
		// 5s default: the poller filters by !build-state=done, so each
		// tick only touches in-flight builds (single-digit count even
		// on busy clusters) — cost is negligible. The previous 30s
		// default meant pending → running transitions surfaced ~30s
		// after the kaniko Job actually started, leaving the
		// deployments tab showing PENDING while the WS already
		// streamed "Building stage..." kaniko output. With 5s ticks
		// the chip flips within one UI poll of reality.
		p.Interval = 5 * time.Second
	}
	if p.Logger == nil {
		p.Logger = slog.Default()
	}
	p.startArchiveWorkers(ctx)
	go p.runRetention(ctx)
	tick := time.NewTicker(p.Interval)
	defer tick.Stop()
	for {
		if err := p.tick(ctx); err != nil && !errors.Is(err, context.Canceled) {
			p.Logger.Warn("build poller tick", "err", err)
		}
		// Heartbeat after every tick (even a tick that logged an error —
		// the loop is alive, which is what readyz cares about). A poller
		// goroutine that dies/panics stops stamping; readyz on the
		// leader then goes unready and the pod is recycled, releasing
		// leadership to a healthy replica.
		serverstate.PollerHeartbeat()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (p *Poller) tick(ctx context.Context) error {
	// Walk every project's execution namespace, deduped + including the
	// home namespace so single-tenant clusters keep working.
	//
	// We exclude builds the operator already considers terminal
	// (build-state=done). The label is stamped by markSucceeded /
	// markFailed below and is the same selector the helm-operator
	// watch (operator/watches.yaml) uses to skip reconciliation. With
	// 1000 historical builds in a busy cluster, this turns a full-table
	// list into an indexed scan over the few in-flight rows — and
	// matches what the operator side already does.
	namespaces := p.Svc.ScanNamespaces(ctx)
	for _, ns := range namespaces {
		p.observeNamespace(ctx, ns)
		p.watchRollouts(ctx, ns)
	}
	// After the sweeps, so a build that finished THIS tick has its queued
	// sibling promoted on the next one: keeps the state machine simple at
	// the cost of one tick of latency.
	p.dispatchQueued(ctx, namespaces...)
	return nil
}

// retentionPassTimeout bounds one retention pass. Each untag can cost
// several 15s registry calls, so a stalled registry must end the pass
// rather than run into the next one.
const retentionPassTimeout = 4 * time.Minute

// runRetention runs the per-service build cap and the image-retention
// sweep every capTickInterval poller intervals (~6 min), on its own
// goroutine. They used to run inline in tick, before the poller
// heartbeat: a registry that accepted connections but stalled held the
// tick past readyz's 30s poller window and took the API out of the
// Service. The sweeps need no liveness signal of their own; a missed
// pass only delays cleanup. Runs on every replica regardless of
// leadership: it's idempotent (delete-by-name), and the leader-gated
// daily SweepFinished covers the age-based path.
func (p *Poller) runRetention(ctx context.Context) {
	t := time.NewTicker(time.Duration(capTickInterval) * p.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, retentionPassTimeout)
		p.retentionPass(pctx)
		cancel()
	}
}

func (p *Poller) retentionPass(ctx context.Context) {
	max := capBuildsPerServiceMax
	if v := os.Getenv("KUSO_BUILD_RETENTION_PER_SERVICE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			max = n
		}
	}
	imgKeep := imageRetentionWindow
	if v := os.Getenv("KUSO_BUILD_IMAGE_RETENTION"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			imgKeep = n
		}
	}
	for _, ns := range p.Svc.ScanNamespaces(ctx) {
		if ctx.Err() != nil {
			p.Logger.Warn("build retention pass cut short", "err", ctx.Err())
			return
		}
		if n, err := CapBuildsPerService(ctx, p.Svc.Kube, ns, max, LogAdapter(p.Logger)); err != nil {
			p.Logger.Warn("build retention sweep", "ns", ns, "err", err)
		} else if n > 0 {
			p.Logger.Info("build retention swept", "ns", ns, "deleted", n, "cap", max)
		}
		// Image-retention sweep: untag images past the rollback window so
		// the registry doesn't grow unbounded. Skipped when the deleter
		// isn't wired (external-registry clusters, stripped test setups).
		if p.ImageDeleter != nil {
			if n, err := SweepImagesPastWindow(ctx, p.Svc.Kube, ns, p.ImageRecords, p.ImageDeleter, imgKeep, LogAdapter(p.Logger)); err != nil {
				p.Logger.Warn("image retention sweep", "ns", ns, "err", err)
			} else if n > 0 {
				p.Logger.Info("image retention swept", "ns", ns, "untagged", n, "keep", imgKeep)
			}
		}
	}
}

// observeNamespace is one poller observe pass over a single namespace:
// list the in-flight builds and advance each through checkBuild. Extracted from tick so its latency can be
// timed as a unit (kuso_reconcile_observe_duration_seconds) — a
// regression here (a slow apiserver, a checkBuild that started blocking
// on log tailing) shows up as a p99 climb on this histogram.
func (p *Poller) observeNamespace(ctx context.Context, ns string) {
	start := time.Now()
	// Only in-flight builds are decoded, plus the few done ones that
	// still have poller work (doneBuildNeedsPoll). Decoding every
	// retained build every 5s was 0.1–1 CPU-s at a few thousand CRs.
	raw, err := p.Svc.Kube.ListKusoBuildsFiltered(ctx, ns, LabelBuildState+"!="+BuildStateDone, nil)
	if err != nil {
		p.Logger.Warn("build poller list", "ns", ns, "err", err)
		metrics.ObserveReconcileObserve(start, err)
		return
	}
	now := time.Now()
	done, err := p.Svc.Kube.ListKusoBuildsFiltered(ctx, ns, LabelBuildState+"="+BuildStateDone,
		func(u *unstructured.Unstructured) bool { return doneBuildNeedsPoll(u, now) })
	if err != nil {
		p.Logger.Warn("build poller list done", "ns", ns, "err", err)
	}
	raw = append(raw, done...)
	for i := range raw {
		b := &raw[i]
		if b.Annotations[annRetryRelease] != "" {
			_ = p.promoteDetached(ctx, ns, b, p.retryRelease)
			continue
		}
		if b.Labels["kuso.sislelabs.com/build-state"] == "done" {
			if b.Annotations[AnnUnannounced] != "" {
				p.announceGivenUp(ctx, ns, b)
			}
			continue
		}
		// Defensive: the selector excludes done builds, but a
		// build mid-mark could land here on a race. Keep the
		// in-memory phase check so we skip it cleanly.
		phase := buildPhase(b)
		if phase == "succeeded" || phase == "failed" {
			continue
		}
		// A queued build has no Job BY DESIGN — dispatchQueued (below)
		// promotes it only once the per-service slot frees. Feeding it to
		// checkBuild sends it down the no-Job branch, where the
		// stuck-timeout force-FAILS it with "build job never appeared".
		// Any queue that drains slower than the stuck-timeout therefore
		// red-failed every waiting build. Queued builds age in the queue,
		// not against the render deadline.
		if phase == "queued" {
			continue
		}
		if err := p.checkBuild(ctx, ns, b); err != nil && !apierrors.IsNotFound(err) {
			p.logger().Warn("build poller checkBuild", "build", b.Name, "ns", ns, "err", err)
		}
	}
	p.syncCommitStatuses(ctx, ns, raw)
	p.evaluateCIGates(ctx, ns, raw)
	metrics.ObserveReconcileObserve(start, nil)
}

// dispatchQueued promotes queued builds to running, one per project and tick,
// the project served longest ago first (waitingProjects). It looks at every
// execution namespace together: running it per namespace let whatever came
// first take each free slot.
//
// At most one queued build is promoted per (project, service) per tick. The
// caps admission enforces are enforced again here, because a queued CR starts
// through this path and never through admission.
//
// Best-effort: kube errors are warn-logged and the next tick retries.
func (p *Poller) dispatchQueued(ctx context.Context, namespaces ...string) {
	waiting, err := p.Svc.waitingProjects(ctx, namespaces)
	if err != nil {
		p.logger().Warn("build poller queue list", "err", err)
	}
	if len(waiting) == 0 {
		return
	}
	// Cap promotions per tick: stops a tick from promoting 100 queued builds
	// at once on a fresh, empty cluster.
	cfg := p.Svc.loadSettings(ctx)
	maxPerTick := cfg.MaxConcurrent
	if maxPerTick <= 0 {
		maxPerTick = 8 // uncapped clusters: still a sane upper bound
	}
	// clusterCap is the cluster-wide concurrent-build cap (0 = uncapped).
	// runningCluster is the current count of running/pending build pods
	// across every namespace; each successful promote below increments
	// it so a single tick can't blow past the cap.
	clusterCap := cfg.MaxConcurrent
	runningCluster := 0
	if clusterCap > 0 {
		runningCluster = p.Svc.countRunningBuildPodsCluster(ctx)
	}
	promoted := 0
	for _, w := range waiting {
		if promoted >= maxPerTick || (clusterCap > 0 && runningCluster >= clusterCap) {
			break
		}
		projCap := p.Svc.projectBuildCap(ctx, w.project)
		if projCap > 0 && p.Svc.countActiveBuildsForProject(ctx, w.project) >= projCap {
			continue
		}
		for _, q := range w.services {
			ns := q[0].Namespace
			fqn := q[0].Spec.Service
			// Active check per service. If anything's running, skip
			// this service this tick.
			active, err := p.Svc.findActiveForService(ctx, ns, w.project, fqn)
			if err != nil {
				p.logger().Warn("build poller queue active check", "ns", ns, "service", fqn, "err", err)
				continue
			}
			if active != "" {
				continue
			}
			if p.promoteOne(ctx, ns, w.project, fqn, q[0]) {
				promoted++
				runningCluster++
				break
			}
		}
	}
}

// promoteOne is the meat of what was inline in the old dispatchQueued
// loop. Returns true on a successful patch (caller advances the
// cursor); false on any kube error (caller logs and tries the next
// service).
func (p *Poller) promoteOne(ctx context.Context, ns, project, fqn string, next *kube.KusoBuild) bool {
	// Re-read the queued CR right before promoting. `next` is a stale
	// snapshot from the dispatch scan; a user Cancel that landed between
	// the scan and here stamped phase=cancelled + build-state=done +
	// spec.done=true. The MergePatch below would un-cancel it — clearing
	// build-state, stamping phase=pending, and patching spec.image back in
	// — resurrecting the CR into a render-eligible zombie the operator then
	// spins a kaniko Job for. Bail if the fresh CR is already terminal.
	cur, gerr := p.Svc.Kube.GetKusoBuild(ctx, ns, next.Name)
	if gerr != nil {
		p.logger().Warn("build poller re-read queued", "build", next.Name, "ns", ns, "err", gerr)
		return false
	}
	if ph := buildPhase(cur); ph == "cancelled" || ph == "succeeded" || ph == "failed" || ph == "release-failed" ||
		cur.Labels["kuso.sislelabs.com/build-state"] == "done" || cur.Spec.Done {
		p.logger().Info("queued build already terminal; skipping promote",
			"build", next.Name, "phase", ph)
		return false
	}
	// The clone token minted at Create is a 1h GitHub installation
	// token; a build that sat queued or CI-gated past that would clone
	// with an expired credential. Re-mint right before the Job renders.
	// A mint failure is logged, not fatal: the old secret still works
	// for a build that waited less than an hour.
	if next.Spec.Repo != nil {
		owner, repo := splitGithubURL(next.Spec.Repo.URL)
		if terr := p.Svc.ensureCloneTokenSecret(ctx, ns, next.Name, next.Spec.GithubInstallationID, owner, repo, next.Spec.Repo); terr != nil {
			p.logger().Warn("build poller: refresh clone token at dispatch", "build", next.Name, "err", terr)
		}
	}
	// Promote: remove the queued label (operator's selector now
	// matches it), stamp phase=pending, AND patch in spec.image
	// (the chart's render gate). The image is computed the same
	// way Create computes it for an immediate build — repo +
	// service short name + the Ref's image tag.
	shortName := strings.TrimPrefix(fqn, project+"-")
	imageRepo := fmt.Sprintf("%s/%s/%s", RegistryHost, project, shortName)
	// Ensure the build cache PVC exists at promote time too — if
	// the queued CR was created during a window where the PVC
	// briefly didn't exist (or the Create-time ensure failed),
	// catch it here so the promoted build still gets the cache.
	// Best-effort; empty pvcName means the chart skips the cache
	// mount and runs cold.
	var svcCR *kube.KusoService
	if s, err := p.Svc.Kube.GetKusoService(ctx, ns, fqn); err == nil {
		svcCR = s
	}
	var projCR *kube.KusoProject
	if pp, err := p.Svc.Kube.GetKusoProject(ctx, p.Svc.Namespace, project); err == nil {
		projCR = pp
	}
	cachePVC := ""
	if !buildCacheDisabled(projCR) && strategyUsesCachePVC(next.Spec.Strategy) {
		cachePVC = p.Svc.ensureBuildCachePVC(ctx, ns, fqn, svcCR, 5, next.Annotations[AnnPreviewEnv] != "")
	}
	cachePatch := ""
	if cachePVC != "" {
		cachePatch = fmt.Sprintf(`,"cache":{"pvcName":%q}`, cachePVC)
	}
	tag := next.Annotations[annImageTag]
	if tag == "" {
		tag = ImageTag(next.Spec.Ref) // queued before the tag annotation existed
	}
	// The resourceVersion precondition makes a cancel that lands after the
	// re-read win; the next tick re-evaluates.
	patch := fmt.Sprintf(
		`{"metadata":{"resourceVersion":%q,"labels":{"kuso.sislelabs.com/build-state":null},"annotations":{%q:"pending",%q:%q}},"spec":{"image":{"repository":%q,"tag":%q}%s}}`,
		cur.ResourceVersion, annPhase, annDispatchedAt, time.Now().UTC().Format(time.RFC3339), imageRepo, tag, cachePatch,
	)
	if _, perr := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
		Patch(ctx, next.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); perr != nil {
		p.logger().Warn("build poller promote queued", "build", next.Name, "ns", ns, "err", perr)
		// A cancel deleted the clone token before it was re-minted above.
		if now, err := p.Svc.Kube.GetKusoBuild(ctx, ns, next.Name); apierrors.IsNotFound(err) || (err == nil && now.Spec.Done) {
			p.deleteCloneTokenSecret(ns, next.Name)
		}
		return false
	}
	p.Svc.noteBuildStarted(ns, next.Name, project)
	p.logger().Info("build poller promoted queued build", "build", next.Name, "service", fqn)
	return true
}

// buildStuckTimeout bounds how long a non-terminal build may sit with no
// observable Job before the poller force-fails it. A build whose Job never
// rendered (operator down, chart-render reject) or was TTL-reaped before the
// poller saw its terminal condition would otherwise stay pending/running
// forever — and because findActiveForService treats it as active, it blocks
// every subsequent build of the same service behind a zombie. Override via
// KUSO_BUILD_STUCK_TIMEOUT (Go duration, e.g. "45m").
func buildStuckTimeout() time.Duration {
	if v := os.Getenv("KUSO_BUILD_STUCK_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return 30 * time.Minute
}

// checkBuild reads the kaniko Job for one build and reconciles status.
// ns is the namespace the KusoBuild + Job live in (determined by the
// project's spec.namespace, looked up by the caller).
func (p *Poller) checkBuild(ctx context.Context, ns string, b *kube.KusoBuild) error {
	// Serve from the shared Job informer when it's warm. This runs for
	// every in-flight build on a 5s tick across every namespace, so it
	// was a steady per-build apiserver Get.
	//
	// A cache MISS must fall through to the live Get, not be treated as
	// NotFound: the whole not-found branch below drives stuck-build
	// force-failure, and a cold cache must never trip that.
	job, err := p.getJobCached(ctx, ns, b.Name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			// A promotion-held build (atomic same-repo gate) whose Job
			// was TTL-reaped is NOT stuck: the hold annotation is only
			// ever stamped from markSucceeded after the Job completed
			// successfully, so route straight back to markSucceeded to
			// re-check the gate. Without this, any hold outliving the
			// Job's 1h TTL fell into the stuck-timeout below and was
			// force-FAILED — converting a green, waiting build into a
			// false build.failed page and poisoning its whole wave.
			// Same for a build still promoting after its Job succeeded:
			// a release hook longer than the Job TTL was force-failed
			// mid-migration and then promoted anyway.
			if b.Annotations[annPromoteHold] != "" || b.Annotations[annJobSucceeded] != "" {
				return p.markSucceededAsync(ctx, ns, b)
			}
			// A reusing build never gets a Job of its own while it waits
			// on its source, so the stuck-timeout below doesn't apply;
			// checkReuse bounds the wait itself.
			if b.Annotations[AnnReuseFrom] != "" {
				return p.checkReuse(ctx, ns, b)
			}
			// No Job for this build. Either it hasn't rendered yet (young
			// CR — keep waiting for the operator) or it never will / was
			// TTL-reaped after completing during a poller outage (old CR —
			// force-fail so it stops blocking the per-service queue and
			// becomes eligible for retention sweeps). Without this a build
			// with no Job is polled forever and never reaches a terminal
			// state. See findActiveForService — a non-terminal build counts
			// as active and serializes the whole service's build queue.
			// Defence in depth: never force-fail a QUEUED build. It has no
			// Job because it has not been dispatched yet, so the
			// stuck-timeout (which measures render latency) does not apply.
			// observeNamespace already filters these out; this guard keeps
			// any future caller of checkBuild from re-opening the bug.
			if buildPhase(b) == "queued" {
				return nil
			}
			if age := buildAge(b); age > buildStuckTimeout() {
				if b.Annotations[annStartedAt] != "" {
					return p.markFailed(ctx, ns, b, "the build ran, but its Job was removed before kuso recorded the result; run the build again")
				}
				p.logger().Warn("build force-failed: no Job and CR past stuck-timeout",
					"build", b.Name, "ns", ns, "age", age.String())
				return p.markFailed(ctx, ns, b,
					"build job never appeared (operator unavailable or render rejected) and the build exceeded the stuck-timeout")
			}
			// Young CR, Job not yet rendered — not an error, just wait.
			return nil
		}
		return err
	}
	if cond := completedCondition(job); cond != nil {
		if cond.Type == batchv1.JobComplete {
			p.noteJobSucceeded(ctx, ns, b)
			return p.markSucceededAsync(ctx, ns, b)
		}
		return p.markFailed(ctx, ns, b, cond.Message)
	}
	// A failed pod (backoffLimit reached) is terminal even in the brief
	// window before the Job controller stamps the Failed condition. Catch
	// it here so a Job that's TTL-reaped in that window doesn't lose the
	// failure (it would otherwise fall through to the no-op return below
	// and then hit the stuck-timeout path above on a later tick).
	if job.Status.Failed > 0 && job.Status.Active == 0 {
		return p.markFailed(ctx, ns, b, "build pod failed")
	}
	// A pod that can't pull its builder image retries until the Job's 1h
	// deadline; fail it sooner and say it's kuso's problem, not the code.
	if failed, err := p.failStalledStart(ctx, ns, b, job.Status.Ready, time.Now()); failed {
		return err
	}
	if job.Status.Active > 0 {
		return p.markRunning(ctx, ns, b)
	}
	return nil
}

// noteJobSucceeded stamps annJobSucceeded once. Best-effort: until it
// lands, a reaped Job falls back to the stuck-timeout as before.
func (p *Poller) noteJobSucceeded(ctx context.Context, ns string, b *kube.KusoBuild) {
	if b.Annotations[annJobSucceeded] != "" {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, annJobSucceeded, now)
	if _, err := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
		Patch(ctx, b.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		p.logger().Warn("stamp build job succeeded", "build", b.Name, "ns", ns, "err", err)
		return
	}
	if b.Annotations == nil {
		b.Annotations = map[string]string{}
	}
	b.Annotations[annJobSucceeded] = now
}

// buildAge returns how long ago the build was dispatched: the
// dispatched-at stamp for a build that sat in the queue, else CR creation.
// A zero creationTimestamp (unusual — only in tests with hand-built
// objects) yields 0 so the stuck-timeout never trips spuriously.
func buildAge(b *kube.KusoBuild) time.Duration {
	if b == nil {
		return 0
	}
	if t, err := time.Parse(time.RFC3339, b.Annotations[annDispatchedAt]); err == nil {
		return time.Since(t)
	}
	if b.CreationTimestamp.IsZero() {
		return 0
	}
	return time.Since(b.CreationTimestamp.Time)
}

// Build phase + timing live on annotations, not .status. helm-operator
// owns .status on every CR it manages (it overwrites the whole stanza
// with conditions + deployedRelease on each reconcile, every 1m for
// kusobuilds), so any .status.phase we write gets obliterated within
// a minute. Annotations are part of metadata, ignored by helm-operator,
// and we read them back the same way we used to read .status.phase.
//
// We also stamp a label `kuso.sislelabs.com/build-state=done` so the
// helm-operator's watch selector (operator/watches.yaml) excludes the
// CR from further reconciles. Without it, completed KusoBuilds get
// reconciled every 60s forever — burning ~10% of one core in a busy
// cluster on dead work.
// archiveLogs snapshots the tail (archiveTailLines lines, at most
// archiveMaxBytes) of the build pod's logs
// into the BuildLog table. Best-effort: kube errors are logged at
// warn and swallowed — the build's terminal phase is the load-bearing
// patch, log archiving is a UX nice-to-have. Selects the pod by the
// helm release-instance label the chart sets to the build CR name;
// concatenates all pods (init container + main container split).
func (p *Poller) archiveLogs(ctx context.Context, ns string, b *kube.KusoBuild, phase string) {
	if p.LogArchive == nil || p.Svc == nil || p.Svc.Kube == nil {
		return
	}
	const tailLines = archiveTailLines
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pods, err := p.Svc.Kube.Clientset.CoreV1().Pods(ns).List(lctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{"app.kubernetes.io/instance": b.Name}),
	})
	if err != nil {
		slog.Default().Warn("builds: archive list pods", "err", err, "build", b.Name)
		return
	}
	// Pull the kubelet's terminated reason from container status BEFORE
	// streaming logs — it's the authoritative answer when a build dies
	// in a way that doesn't reach stdout (OOMKilled, evicted, signal
	// before flush). The log-pattern scan still runs after, but
	// terminatedReason wins for the user-facing message because it's
	// the "real" cause.
	terminatedReason := extractTerminatedReason(pods.Items)
	var combined strings.Builder
	tail := int64(tailLines)
	for i := range pods.Items {
		pod := &pods.Items[i]
		// Each pod has a clone init container + a main kaniko container.
		// We pull from each container individually so failures in init
		// (git clone bad ref, missing token) survive too — the operator
		// would otherwise lose them.
		for _, c := range append(append([]string{}, containerNames(pod.Spec.InitContainers)...), containerNames(pod.Spec.Containers)...) {
			req := p.Svc.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pod.Name, &corev1.PodLogOptions{
				Container: c,
				TailLines: &tail,
			})
			stream, err := req.Stream(lctx)
			if err != nil {
				continue
			}
			data := make([]byte, 0, 8192)
			buf := make([]byte, 4096)
			for {
				n, rerr := stream.Read(buf)
				if n > 0 {
					data = append(data, buf[:n]...)
				}
				if rerr != nil {
					break
				}
			}
			stream.Close()
			if len(data) == 0 {
				continue
			}
			if combined.Len() > 0 {
				combined.WriteString("\n")
			}
			combined.WriteString("--- container: ")
			combined.WriteString(c)
			combined.WriteString(" ---\n")
			combined.Write(data)
		}
	}
	if combined.Len() == 0 && b.Annotations[AnnReuseFrom] != "" && b.Spec.Image != nil {
		fmt.Fprintf(&combined, "kuso: no build ran for this service. The image %s:%s was copied from build %s, which built the same repo, path, commit and build config.\n",
			b.Spec.Image.Repository, b.Spec.Image.Tag, b.Annotations[AnnReuseFrom])
	}
	// Postgres can't hold NULs; dropped before redacting, so none of them
	// splits a secret.
	secretVals, known := p.Svc.secretValuesToStore(ctx, ns, b)
	lctx, cancelSave := context.WithTimeout(ctx, 10*time.Second)
	defer cancelSave()
	logs := ""
	if known {
		logs = redactLog(strings.ReplaceAll(combined.String(), "\x00", ""), secretVals)
	}
	// Extract detected-env BEFORE the tail truncation: the env-detect
	// init container emits its sentinel block early in the build, so
	// it'd get cut off when a long kaniko stage drowns the tail.
	if detected := parseDetectedEnv(logs); detected != nil {
		// Stash on the build CR's status. Best-effort; a failure here
		// just means the UI won't see the suggestion list — the build
		// itself is unaffected.
		if err := p.persistDetectedEnv(lctx, ns, b, detected); err != nil {
			slog.Default().Warn("builds: persist detectedEnv", "err", err, "build", b.Name)
		}
	}
	// Tail cap. A noisy build (apt-get progress, nix derivations) can
	// print 5k+ lines; the tail is where the failure usually is.
	logs = capLogTail(logs, tailLines, archiveMaxBytes)
	stored := logs
	if !known {
		stored = logWithheldNote
	}
	if err := p.LogArchive.SaveBuildLog(lctx, b.Name, b.Spec.Project,
		strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-"), phase, stored); err != nil {
		slog.Default().Warn("builds: archive save", "err", err, "build", b.Name)
	}
	// On failed builds, replace the generic "Job has reached the
	// specified backoff limit" message with the actual error pulled
	// from the logs. Without this, the dashboard shows a useless
	// blanket message and the user has to spelunk pod logs (which
	// are gone after helm uninstalls the build) to find out what
	// went wrong.
	if phase == "failed" && !isPlatformFailure(b) {
		// Priority: kubelet's terminated reason > log-pattern match.
		// The kubelet sees signals + OOM kills the application stream
		// can't observe; trust it first.
		reason := terminatedReason
		// A bare exit code says less than the classifier, which already
		// named the cause (a missing branch fails the clone with exit 1).
		if c, ok := specificClassification(b); ok && (reason == "" || strings.HasPrefix(reason, bareExitPrefix)) {
			reason = c.Summary
		} else if reason == "" {
			reason = extractFailureReason(failures.StripEscapes(logs))
		}
		if reason != "" {
			if err := p.Svc.Kube.PatchCR(lctx, kube.GVRBuilds, ns, b.Name, kube.CRPatch{Annotations: map[string]any{annMessage: reason}}); err != nil {
				slog.Default().Warn("builds: patch failure reason", "err", err, "build", b.Name)
			}
			// Re-stamp the durable BuildRecord with the REFINED message.
			// queueArchive already wrote a record synchronously (via
			// archiveRecord) reading annMessage BEFORE this refinement
			// existed — so it holds the generic "backoff limit" message.
			// Without this re-save the Deployments-tab archived view would
			// forever show the generic cause even though the live CR (just
			// patched above) shows the good one. Update the local
			// annotation so archiveRecord's upsert carries the refined
			// message. Best-effort; a failure just leaves the generic
			// message in the record.
			if b.Annotations == nil {
				b.Annotations = map[string]string{}
			}
			b.Annotations[annMessage] = reason
			p.archiveRecord(lctx, b, phase)
		}
	}
}

// The archive keeps enough of the log for the dashboard to fold it into
// BuildKit steps (a 200-line tail started mid-build and lost every step
// header), bounded in bytes so one chatty build can't bloat the table.
const (
	archiveTailLines = 2000
	archiveMaxBytes  = 384 << 10
)

// capLogTail keeps the last maxLines lines of logs, then drops whole
// leading lines until it fits in maxBytes.
func capLogTail(logs string, maxLines, maxBytes int) string {
	if lines := strings.Split(logs, "\n"); len(lines) > maxLines {
		logs = strings.Join(lines[len(lines)-maxLines:], "\n")
	}
	if len(logs) <= maxBytes {
		return logs
	}
	cut := logs[len(logs)-maxBytes:]
	if i := strings.IndexByte(cut, '\n'); i >= 0 {
		return cut[i+1:]
	}
	return cut
}

// extractTerminatedReason inspects the build pod's containerStatuses
// for the kubelet's authoritative termination reason. Catches the
// failure modes that don't make it to stdout:
//
//   - OOMKilled — kernel killed the container; logs end mid-step
//   - Error with exit code 137 (SIGKILL, often OOM)
//   - Error with exit code 143 (SIGTERM, often eviction)
//   - Evicted — node ran out of disk / memory pressure
//
// Walks both LastTerminationState (when the container restarted) and
// State.Terminated (final state). Returns "" when no terminated
// container is found, letting the log scan take over.
//
// We format with the exit code when present so a user can grep for
// "exit 137" → OOM, "exit 1" → app error, etc.
func extractTerminatedReason(pods []corev1.Pod) string {
	for i := range pods {
		pod := &pods[i]
		// Prefer the main containers; init container failures usually
		// already wrote a clear reason to stdout (git fatal, etc.).
		for _, allStatuses := range [][]corev1.ContainerStatus{
			pod.Status.ContainerStatuses,
			pod.Status.InitContainerStatuses,
		} {
			for _, cs := range allStatuses {
				if t := terminatedFromState(cs); t != "" {
					return t
				}
			}
		}
		// Pod-level status reason (Evicted, etc.) covers cases where
		// containers never started — disk-pressure eviction, kubelet
		// rejecting a too-large request.
		if pod.Status.Reason != "" && pod.Status.Phase == corev1.PodFailed {
			return "pod " + pod.Status.Reason + ": " + pod.Status.Message
		}
	}
	return ""
}

// extractTerminatedSignal returns the structured (reason, exitCode) for
// the build pod's failing container, for feeding failures.Classify. This
// is the machine-readable sibling of extractTerminatedReason (which
// produces the human message). Without it the build-failure classifier
// runs on log lines ALONE — so an OOMKilled build (kernel kills the
// process mid-step, often with no telltale log line) classifies as a
// generic "see logs" instead of KindOOM with a "bump memory" CTA.
// Returns ("", 0) when no container terminated abnormally.
func extractTerminatedSignal(pods []corev1.Pod) (string, int32) {
	for i := range pods {
		pod := &pods[i]
		for _, allStatuses := range [][]corev1.ContainerStatus{
			pod.Status.ContainerStatuses,
			pod.Status.InitContainerStatuses,
		} {
			for _, cs := range allStatuses {
				t := cs.State.Terminated
				if t == nil {
					t = cs.LastTerminationState.Terminated
				}
				if t == nil || t.ExitCode == 0 {
					continue
				}
				return t.Reason, t.ExitCode
			}
		}
		if pod.Status.Reason != "" && pod.Status.Phase == corev1.PodFailed {
			return pod.Status.Reason, 0
		}
	}
	return "", 0
}

func terminatedFromState(cs corev1.ContainerStatus) string {
	t := cs.State.Terminated
	if t == nil {
		t = cs.LastTerminationState.Terminated
	}
	if t == nil || t.ExitCode == 0 {
		return ""
	}
	switch t.Reason {
	case failures.ReasonContainerLost:
		return failures.BuildInterruptedSummary
	case "OOMKilled":
		// Settings → Build raises the limit on THIS container only. For
		// dockerfile/nixpacks/static that container is a thin buildctl
		// client and the compile runs in the shared BuildKit daemon, so
		// the heap cap belongs in the Dockerfile (NODE_OPTIONS et al) —
		// keep this consistent with the failures.KindBuildOOM text.
		return fmt.Sprintf("OOMKilled — build container hit its memory limit (exit %d). Cap the toolchain's heap in your Dockerfile (e.g. ENV NODE_OPTIONS=--max-old-space-size=3072); Settings → Build only raises the limit for buildpacks builds.", t.ExitCode)
	case "Error", "":
		// Bare "Error" is a non-zero exit; format with code so users
		// can map 137 → SIGKILL, 143 → SIGTERM, 1 → app error, etc.
		return fmt.Sprintf("%s %d (%s)", bareExitPrefix, t.ExitCode, cs.Name)
	default:
		return fmt.Sprintf("%s (exit %d, container %s)", t.Reason, t.ExitCode, cs.Name)
	}
}

// extractFailureReason scans build logs for the most useful single-
// line summary of why the build failed. Pattern-matches the four
// failure shapes that account for ~95% of real-world cases:
//
//   - git clone errors (private repo without auth, branch not found,
//     repository moved/deleted)
//   - kaniko/buildpacks "build step N: failed" lines
//   - Dockerfile / nix syntax errors (the parser emits a clear
//     "ERROR: parse error" line)
//   - registry push failures (unauthorized, quota exceeded)
//
// Returns "" when no specific reason is found — caller falls back to
// the kube Job condition message. Bounded at 256 chars so a runaway
// stack trace doesn't bloat the build CR's annotations beyond the
// kube etcd 1MiB-per-object soft limit.
func extractFailureReason(logs string) string {
	if logs == "" {
		return ""
	}
	patterns := []*regexp.Regexp{
		// git clone failures
		regexp.MustCompile(`(?m)^.*fatal: (?:repository .+ not found|could not read Username|Authentication failed|.+ not exists|.+ unable to access).*$`),
		regexp.MustCompile(`(?m)^.*Repository not found.*$`),
		regexp.MustCompile(`(?m)^.*remote: Invalid username or password.*$`),
		regexp.MustCompile(`(?m)^.*ERROR: GITHUB_INSTALLATION_TOKEN must be set.*$`),
		// kaniko / buildpacks
		regexp.MustCompile(`(?m)^error building image:.*$`),
		regexp.MustCompile(`(?m)^.*ERROR: failed to build:.*$`),
		regexp.MustCompile(`(?m)^.*executor failed running.*: exit code: \d+.*$`),
		// Dockerfile / nixpacks parse
		regexp.MustCompile(`(?m)^.*Dockerfile parse error.*$`),
		regexp.MustCompile(`(?m)^.*nixpacks .* failed.*$`),
		// registry push
		regexp.MustCompile(`(?m)^.*denied: requested access to the resource is denied.*$`),
		regexp.MustCompile(`(?m)^.*push failed:.*$`),
	}
	for _, re := range patterns {
		if m := re.FindString(logs); m != "" {
			m = strings.TrimSpace(m)
			if len(m) > 256 {
				m = strings.ToValidUTF8(m[:256], "")
			}
			return m
		}
	}
	return ""
}

// detectedEnvRe matches the env-detect init container's sentinel-fenced
// JSON block. The init writes the block in one go so we don't need to
// reassemble across ANSI/timestamp prefixes.
var detectedEnvRe = regexp.MustCompile(`(?s)KUSO_ENV_DETECT_BEGIN\s*\n(\[.*?\])\s*\nKUSO_ENV_DETECT_END`)

// parseDetectedEnv extracts the var-name list from build logs. Returns
// nil when the sentinel isn't present (e.g. older build pod, build
// failed before env-detect ran). The list is JSON-decoded so a malformed
// block is just dropped rather than corrupting the build status.
func parseDetectedEnv(logs string) []string {
	m := detectedEnvRe.FindStringSubmatch(logs)
	if len(m) < 2 {
		return nil
	}
	var names []string
	if err := json.Unmarshal([]byte(m[1]), &names); err != nil {
		return nil
	}
	// Empty list is meaningful (= scan ran, found nothing); preserve it.
	if names == nil {
		names = []string{}
	}
	return names
}

// persistDetectedEnv stamps the parsed list onto KusoBuild's
// annotations. Annotations (not .status) because helm-operator owns
// the status subresource on these CRs and would clobber a write race.
// Same pattern used by the build-phase tracker (annPhase). The chart
// doesn't read this — it's purely consumed by the API surface for the
// EnvVarsEditor's "missing vars" suggestion.
//
// Encoding: JSON-serialised array under
// `kuso.sislelabs.com/detected-env`, plus a sibling timestamp at
// `kuso.sislelabs.com/detected-env-at` so the UI can show "detected
// at <build trigger time>".
func (p *Poller) persistDetectedEnv(ctx context.Context, ns string, b *kube.KusoBuild, names []string) error {
	if p.Svc == nil || p.Svc.Kube == nil {
		return nil
	}
	if names == nil {
		names = []string{}
	}
	encoded, err := json.Marshal(names)
	if err != nil {
		return err
	}
	return p.Svc.Kube.PatchCR(ctx, kube.GVRBuilds, ns, b.Name, kube.CRPatch{Annotations: map[string]any{
		annDetectedEnv:   string(encoded),
		annDetectedEnvAt: time.Now().UTC().Format(time.RFC3339),
	}})
}

// containerNames extracts pod container names. Wrapped because the
// init+main split needs concatenating and a tiny helper makes
// archiveLogs readable.
func (p *Poller) markSucceeded(ctx context.Context, ns string, b *kube.KusoBuild) error {
	// Re-read the CR right before stamping. A user Cancel between
	// "kaniko exited 0" and this patch would otherwise be undone:
	// we'd flip phase=cancelled back to succeeded and the promote
	// path further down would push the cancelled image to prod.
	// Cancel writes phase=cancelled atomically; the lookup here
	// turns "user hit stop" into a no-op in this code path.
	if cur, gerr := p.Svc.Kube.GetKusoBuild(ctx, ns, b.Name); gerr == nil {
		if buildPhase(cur) == "cancelled" {
			p.logger().Info("build cancelled mid-flight; skipping promote", "build", b.Name)
			return nil
		}
	}
	// SEC-6: promote the image to the target env(s) BEFORE marking the
	// build terminal. Previously this order was inverted — we stamped
	// spec.done=true + build-state=done first and promoted last, so a
	// promotion failure (CAS exhausted, apiserver blip on the env
	// Update) left the build looking green in the UI while production
	// kept running the old image forever: observeNamespace skips
	// build-state=done builds, so checkBuild → markSucceeded →
	// promoteImage never re-ran. Now promotion runs first; only on
	// success do we stamp the terminal markers below. On failure we
	// return the error WITHOUT stamping done, so the build stays active
	// and the next poller tick retries the promotion (idempotent via
	// the last-trigger-wins guard). The narrow operator-resurrection
	// window that spec.done=true guards against is recoverable; a
	// silently-stranded production is not — so retriability wins.
	//
	// DryRun builds never push an image, so there's nothing to promote
	// and they're terminal immediately (handled after the stamp).
	//
	// Atomic same-repo promotion gate (promotion_group.go): a webhook
	// build whose same-repo siblings aren't all green yet stays
	// non-terminal with a hold annotation; the next tick re-checks.
	// A held build superseded by a newer build of its own service is
	// stamped terminal-not-promoted so its queue advances.
	// Vulnerability gate (vulngate.go): runs BEFORE the same-repo hold
	// so a build still waiting on its scan is never mistaken by its
	// siblings for "green, waiting on the wave". While scanning it holds
	// with VulnScanHoldMessage, which promotionHoldVerdict treats as not
	// green; any other hold reason means the scan cleared. A vuln-blocked
	// build is terminal failed and holds its wave like any failed sibling.
	if stop, err := p.runVulnGate(ctx, ns, b); stop || err != nil {
		return err
	}
	if !b.Spec.DryRun && shaRE.MatchString(b.Spec.Ref) {
		all, lerr := p.Svc.Kube.ListKusoBuildsByLabels(ctx, ns, map[string]string{
			kube.LabelProject: b.Spec.Project,
		})
		if lerr != nil {
			return fmt.Errorf("list project builds for promotion gate: %w", lerr)
		}
		if hold := promotionHoldVerdict(b, all); hold != "" {
			if newer := newerBuildOf(b, all); newer != "" {
				return p.stampHeldSuperseded(ctx, ns, b, newer)
			}
			// A hold older than promoteHoldMaxAge means the wave has
			// stopped making progress (a permanently-failed sibling
			// nobody retried). Give up rather than wait forever.
			if holdExpired(b, time.Now()) {
				return p.stampHoldExpired(ctx, ns, b, hold)
			}
			p.notePromotionHold(ctx, ns, b, hold)
			return nil // stays active; re-checked next tick
		}
	}
	p.clearPromotionHold(ctx, ns, b)
	notDeployed := false
	if !b.Spec.DryRun {
		matched, err := p.promoteImageCount(ctx, ns, b)
		if err != nil {
			if promoteRetryExhausted(b, err, time.Now()) {
				return p.stampPromoteAbandoned(ctx, ns, b, err)
			}
			p.logger().Error("build promote failed; leaving build non-terminal for retry",
				"build", b.Name, "ns", ns, "err", err)
			return fmt.Errorf("promote image (build stays retriable): %w", err)
		}
		// promoteImage may have set its own terminal phase — a failed
		// release hook stamps phase=release-failed + done=true via
		// markReleaseFailed and the image is deliberately NOT promoted.
		// In that case this build is already terminal; stamping
		// "succeeded" over it would both lie about the outcome and
		// resurrect the build for the operator. Re-read and bail if a
		// terminal non-succeeded phase was written.
		if cur, gerr := p.Svc.Kube.GetKusoBuild(ctx, ns, b.Name); gerr == nil {
			switch buildPhase(cur) {
			case "release-failed", "failed", "cancelled":
				p.logger().Info("build reached terminal non-succeeded phase during promote; not stamping succeeded",
					"build", b.Name, "phase", buildPhase(cur))
				return nil
			}
		}
		notDeployed = matched == 0
	}
	// spec.done=true gates the kusobuild chart to render zero objects
	// from this point forward. Without it, an operator restart's
	// initial cache sync would helm-install a fresh release for this
	// CR (the build-state=done watch selector skips events but not
	// the startup re-sync) and resurrect the Job we already cleaned
	// up. We OOMKilled a 4 GB host once on this — two nixpacks
	// builds resurrected on top of each other.
	completedAt := time.Now().UTC().Format(time.RFC3339)
	// A release or daemon retry parks "retrying release hook" / "building
	// again" in the message; left in place it reads as the reason on a build
	// that then succeeded.
	annotations := map[string]any{annPhase: "succeeded", annCompletedAt: completedAt}
	labels := map[string]any{LabelBuildState: BuildStateDone}
	if b.Annotations[annRetryRelease] != "" || b.Annotations[AnnDaemonRetry] != "" {
		annotations[annMessage] = nil
		delete(b.Annotations, annMessage)
	}
	if notDeployed {
		annotations[annMessage], annotations[annNotDeployed] = notDeployedMessage, "true"
		if b.Annotations == nil {
			b.Annotations = map[string]string{}
		}
		b.Annotations[annMessage] = notDeployedMessage
		b.Annotations[annNotDeployed] = "true"
	}
	watch := !b.Spec.DryRun && !notDeployed && p.watchesRollouts(ns)
	if watch {
		labels[labelRolloutWatch] = rolloutPending
	}
	if err := p.Svc.Kube.PatchCR(ctx, kube.GVRBuilds, ns, b.Name, kube.CRPatch{
		Annotations: annotations, Labels: labels, Spec: map[string]any{"done": true},
	}); err != nil {
		return fmt.Errorf("patch build status: %w", err)
	}
	// Mirror the stamp onto the in-memory object: archiveRecord below
	// reads b.Annotations, and this copy predates the patch — without
	// the mirror every archived record carried FinishedAt:"".
	if b.Annotations == nil {
		b.Annotations = map[string]string{}
	}
	b.Annotations[annCompletedAt] = completedAt
	// Delete the per-build clone-token Secret immediately rather
	// than waiting for the Job TTL (1h) to clean it up. The Secret
	// carries a short-lived GitHub installation token; any pod with
	// secrets:get in the build namespace during that window can
	// clone the repo. Best-effort: kube errors are logged, never
	// block the status patch.
	p.deleteCloneTokenSecret(ns, b.Name)
	// Snapshot the pod logs BEFORE the kaniko Job's TTL reaper can
	// delete them. 1h is the chart's default ttlSecondsAfterFinished,
	// but a slow tick interleaved with a slow apiserver could miss
	// the window — taking the snapshot synchronously here costs ~1s
	// and removes that race.
	p.queueArchive(ctx, ns, b, "succeeded")
	// A bump build check's verdict lives on its PR as a commit status;
	// every Renovate rebase starts another one, so a card per check
	// floods the channel.
	if p.Notifier != nil && !watch && !isBuildCheck(b) && !p.noteWaveMember(ctx, ns, b, p.waveResultFor(ctx, ns, b, "succeeded", notDeployed)) {
		short := strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-")
		// Title shows the cosmetic displayName when set (slug fallback);
		// URLs + the Service field below stay the slug for deep-links.
		var kc *kube.Client
		var homeNS string
		if p.Svc != nil {
			kc, homeNS = p.Svc.Kube, p.Svc.Namespace
		}
		label := serviceDisplayLabel(ctx, kc, ns, b.Spec.Service, short)
		targets := lookupBuildTargets(ctx, kc, ns, homeNS, b)
		title, desc, fields := buildRichCard(b, label, "succeeded", "", targets)
		if notDeployed {
			desc = notDeployedMessage
			title = strings.Replace(title, "✓ Deployed", "✓ Built", 1)
		}
		p.Notifier.Emit(EventEnvelope{
			Type:        eventBuildSucceeded,
			Title:       title,
			Description: desc,
			Project:     b.Spec.Project,
			Service:     short,
			Env:         singleTargetEnv(targets),
			URL:         withEnvParam(buildEventURL(b.Spec.Project, short), targets),
			Severity:    "info",
			DurationMs:  buildDurationMs(b),
			Fields:      fields,
			Links:       buildCardLinks(b.Spec.Project, short, "succeeded", targets, nil),
			Extra:       deployedExtra(short, targets, notDeployed || b.Spec.DryRun),
		})
	}
	// Promotion already ran (and succeeded) above, before the terminal
	// stamp — see the SEC-6 block near the top of markSucceeded. DryRun
	// builds skipped it entirely (no image was pushed) but still emit
	// the success notification + log archive so the caller can confirm
	// the dry-run completed cleanly.
	if b.Spec.DryRun {
		p.logger().Info("dry-run build succeeded (no promote)", "build", b.Name)
	}
	return nil
}

func (p *Poller) markFailed(ctx context.Context, ns string, b *kube.KusoBuild, msg string) error {
	return p.markFailedClassified(ctx, ns, b, msg, nil)
}

// markFailedClassified is markFailed with the classification decided by
// the caller (class != nil) instead of read off the build log.
func (p *Poller) markFailedClassified(ctx context.Context, ns string, b *kube.KusoBuild, msg string, class *failures.Classification) error {
	// Re-read the CR right before stamping, mirroring markSucceeded's
	// pre-patch guard. markFailed writes a non-CAS MergePatch off a stale
	// poller snapshot; a user Cancel that lands between the Job-failed
	// observation and this patch would otherwise be clobbered — we'd flip
	// phase=cancelled back to failed and page @here (build.failed) for a
	// build the user intentionally stopped. If the fresh CR already reached
	// a terminal state (cancelled, or any build-state=done / spec.done=true
	// stamp from a concurrent writer), turn this into a no-op.
	if cur, gerr := p.Svc.Kube.GetKusoBuild(ctx, ns, b.Name); gerr == nil {
		if ph := buildPhase(cur); ph == "cancelled" || ph == "succeeded" || ph == "failed" || ph == "release-failed" ||
			cur.Labels["kuso.sislelabs.com/build-state"] == "done" || cur.Spec.Done {
			p.logger().Info("build already terminal; skipping mark-failed",
				"build", b.Name, "phase", ph)
			return nil
		}
		// A promotion-held build's Job SUCCEEDED — no failure path may
		// stamp it failed (belt to checkBuild's no-Job routing; also
		// guards any future caller). The gate resolves it: promote,
		// supersede, or operator cancel.
		if cur.Annotations[annPromoteHold] != "" || cur.Annotations[annJobSucceeded] != "" {
			p.logger().Info("build job already succeeded (promotion held or in progress); refusing mark-failed",
				"build", b.Name, "reason", msg)
			return nil
		}
	}
	// Classify the failure ONCE, up front, so both the persisted build
	// record (read by the Deployments tab to render the hint + the
	// copy-pasteable remediation) and the notify card below share one
	// classification. Pull the last 50 lines — the classifier walks the
	// tail in reverse for a known failure regex; a 5-line window misses
	// errors that print 10-30 lines before the end of buildkit/nixpacks
	// output. Feed the pod's terminated reason/exit too: an OOMKilled
	// build leaves little in the logs (kernel kills it mid-step), so
	// reason="OOMKilled"/exit=137 is what reaches KindOOM/KindBuildOOM.
	//
	// Done BEFORE stamping phase=failed so a clone-ref-missing build can be
	// diverted to CANCELLED instead — the ref was deleted/force-pushed
	// while the build sat queued, nothing is actually broken, and a
	// build.failed here would page @here for a non-event.
	secretVals, known := p.Svc.secretValuesToStore(ctx, ns, b)
	var classifyLines []string
	if known {
		classifyLines = redactLines(p.tailBuildLogLines(ctx, ns, b, 50), secretVals)
	}
	msg = redactSecrets(failures.StripEscapes(msg), secretVals)
	var sig failures.Signal
	if bp, perr := p.Svc.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{"app.kubernetes.io/instance": b.Name}),
	}); perr == nil {
		reason, exit := extractTerminatedSignal(bp.Items)
		sig.Reason, sig.ExitCode = reason, exit
	}
	classification := failures.Classify(classifyLines, sig)
	if class != nil {
		classification = *class
	}

	// Divert clone-of-deleted-ref failures to cancelled: no build.failed,
	// no @here. cancelBuild stamps phase=cancelled with a "ref deleted"
	// reason and emits build.cancelled at severity=info. On cancel error
	// (e.g. the build already went terminal in a race) fall through to the
	// normal failed path so the build never silently disappears.
	// A missing production branch is not "deleted while queued": the
	// service points at a branch the repo doesn't have (a repo on
	// `master` built as `main`). Cancelling that with "nothing to fix"
	// hid a Redeploy button that could never deploy.
	if classification.Kind == failures.KindCloneRefMissing && b.Spec.Branch != "" &&
		b.Spec.Branch == p.Svc.defaultBranchIn(ctx, ns, b.Spec.Project, b.Spec.Service) {
		failures.BranchMissing(&classification, b.Spec.Branch)
	} else if classification.Kind == failures.KindCloneRefMissing {
		if cerr := p.Svc.cancelBuild(ctx, b.Spec.Project, b.Name, refMissingReason(b.Spec.Branch)); cerr == nil {
			failures.RefDeletedWhileQueued(&classification, b.Spec.Branch)
			// Persist the classification so an explicit `kuso build why
			// <id>` still explains a ref-deleted cancel (the auto-pick only
			// scans failed builds; this one is cancelled). Best-effort.
			if cj, mErr := json.Marshal(classification); mErr == nil {
				if pErr := p.Svc.Kube.PatchCR(ctx, kube.GVRBuilds, ns, b.Name, kube.CRPatch{Annotations: map[string]any{annClassification: string(cj)}}); pErr != nil {
					p.logger().Warn("persist ref-missing classification", "build", b.Name, "err", pErr)
				}
			}
			p.logger().Info("build cancelled: clone ref no longer exists",
				"build", b.Name, "branch", b.Spec.Branch, "project", b.Spec.Project)
			return nil
		} else {
			p.logger().Warn("clone-ref-missing cancel failed; falling through to failed",
				"build", b.Name, "err", cerr)
		}
	}

	if p.retryLostDaemon(ctx, ns, b, classification) {
		return nil
	}
	// "Job has reached the specified backoff limit" says only that it failed.
	if (strings.HasPrefix(msg, "Job ") || msg == "build pod failed") && classification.Kind != failures.KindGeneric {
		msg = classification.Summary
	}

	// See markSucceeded for why spec.done=true is set — same operator
	// initial-cache-sync resurrection bug.
	completedAt := time.Now().UTC().Format(time.RFC3339)
	if err := p.Svc.Kube.PatchCR(ctx, kube.GVRBuilds, ns, b.Name, kube.CRPatch{
		Annotations: map[string]any{annPhase: "failed", annCompletedAt: completedAt, annMessage: msg},
		Labels:      map[string]any{LabelBuildState: BuildStateDone},
		Spec:        map[string]any{"done": true},
	}); err != nil {
		return fmt.Errorf("patch build failed: %w", err)
	}
	// Mirror onto the in-memory object for archiveRecord (see
	// markSucceeded — the stale copy is what gets archived).
	if b.Annotations == nil {
		b.Annotations = map[string]string{}
	}
	b.Annotations[annCompletedAt] = completedAt
	// Same rationale as markSucceeded: drop the clone-token Secret
	// the moment the build is terminal instead of leaving it for the
	// Job TTL to harvest.
	p.deleteCloneTokenSecret(ns, b.Name)
	// archiveLogs reads this to keep the classified message instead of
	// "refining" it into a bare exit code or the (clone-only) log.
	if cj, mErr := json.Marshal(classification); mErr == nil {
		b.Annotations[annClassification] = string(cj)
	}
	p.queueArchive(ctx, ns, b, "failed")
	// Persist the classification (incl. any actionable Remediation) on
	// the build CR so the Deployments tab can render the fix when the
	// user opens the failed build — not just in the bell popover. JSON
	// in an annotation keeps the wire shape intact across the build-
	// summary API + the durable archive. Best-effort: a failed marshal/
	// patch must not block the failure flow.
	if cj, mErr := json.Marshal(classification); mErr == nil {
		if pErr := p.Svc.Kube.PatchCR(ctx, kube.GVRBuilds, ns, b.Name, kube.CRPatch{Annotations: map[string]any{annClassification: string(cj)}}); pErr != nil {
			p.logger().Warn("persist build classification", "build", b.Name, "err", pErr)
		}
	}

	// Discord-card tail is the last 5 — keep the card tight.
	p.announceFailed(ctx, ns, b, msg, joinLastN(classifyLines, 5), classification)
	return nil
}

// announceGivenUp is the notification and archive record of a build the
// controller failed (AnnUnannounced). The mark goes first: a failed write
// then delays the card by a tick instead of repeating it on every one.
func (p *Poller) announceGivenUp(ctx context.Context, ns string, b *kube.KusoBuild) {
	if err := p.Svc.Kube.PatchCR(ctx, kube.GVRBuilds, ns, b.Name, kube.CRPatch{Annotations: map[string]any{AnnUnannounced: nil}}); err != nil {
		p.logger().Warn("announce failed build: clear mark", "build", b.Name, "err", err)
		return
	}
	msg := b.Annotations[annMessage]
	p.queueArchive(ctx, ns, b, "failed")
	p.announceFailed(ctx, ns, b, msg, "", failures.Classification{Kind: failures.KindGeneric, Tab: failures.TabLogs, Summary: msg})
}

// announceFailed sends the build.failed card and counts the build in its wave.
func (p *Poller) announceFailed(ctx context.Context, ns string, b *kube.KusoBuild, msg, logTail string, classification failures.Classification) {
	if p.Notifier != nil && !isBuildCheck(b) {
		short := strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-")
		// Build-failed events never have a healthy site URL to link to
		// (the prior image is still live but unrelated). Build the
		// deep-link with ?tab=<hint> instead so the click lands the
		// user directly inside the service overlay.
		deepLink := buildFailureURL(b.Spec.Project, short, classification)
		var kc *kube.Client
		var homeNS string
		if p.Svc != nil {
			kc, homeNS = p.Svc.Kube, p.Svc.Namespace
		}
		label := serviceDisplayLabel(ctx, kc, ns, b.Spec.Service, short)
		targets := lookupBuildTargets(ctx, kc, ns, homeNS, b)
		title, desc, fields := buildRichCard(b, label, "failed", msg, targets)
		p.Notifier.Emit(EventEnvelope{
			Type:           eventBuildFailed,
			Title:          title,
			Description:    desc,
			Body:           msg, // kept for back-compat sinks (raw webhook)
			LogTail:        logTail,
			Project:        b.Spec.Project,
			Service:        short,
			Env:            singleTargetEnv(targets),
			URL:            withEnvParam(deepLink, targets),
			Severity:       buildSeverity(targets),
			Extra:          failedExtra(targets),
			DurationMs:     buildDurationMs(b),
			Fields:         fields,
			Links:          buildCardLinks(b.Spec.Project, short, "failed", targets, &classification),
			Classification: &classification,
		})
		// The failure posts now; it also counts toward the wave's
		// summary, which posts once the held siblings resolve.
		p.noteWaveMember(ctx, ns, b, waveMemberResult{
			Phase: "failed", Label: label, DurationMs: buildDurationMs(b),
		})
	}
}

func (p *Poller) markRunning(ctx context.Context, ns string, b *kube.KusoBuild) error {
	if buildPhase(b) == "running" {
		return nil
	}
	// b may be a stale informer snapshot: a Cancel (or any terminal stamp)
	// that landed since must not be overwritten back to "running", or the
	// build reads running forever while the poller skips it as done.
	cur, err := p.Svc.Kube.GetKusoBuild(ctx, ns, b.Name)
	if err != nil {
		return fmt.Errorf("re-read build before running: %w", err)
	}
	if cur.Spec.Done || cur.Labels[LabelBuildState] == "done" || buildPhase(cur) == "running" {
		return nil
	}
	// Stamp started-at the first time we see the kaniko Job pod active.
	// Without this the build-summary endpoint has no startedAt for the
	// running build, the deployments panel can't compute a live duration,
	// and the row shows just "12s ago" with no elapsed timer. Set it
	// once on the queued→running transition; markSucceeded/markFailed
	// don't touch it so finished builds keep their started-at intact.
	// The resourceVersion precondition closes the window between the
	// re-read and the patch; a conflict means something else wrote the
	// CR, and the next tick re-evaluates from fresh state.
	patch := []byte(fmt.Sprintf(
		`{"metadata":{"resourceVersion":%q,"annotations":{%q:"running",%q:%q}}}`,
		cur.ResourceVersion, annPhase, annStartedAt, time.Now().UTC().Format(time.RFC3339),
	))
	_, err = p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
		Patch(ctx, b.Name, types.MergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsConflict(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("patch build running: %w", err)
	}
	return nil
}

// logger returns the configured Logger or slog.Default(). Used so the
// poller's helper paths work in unit tests that construct a Poller
// directly without going through Run().
func (p *Poller) logger() *slog.Logger {
	if p.Logger != nil {
		return p.Logger
	}
	return slog.Default()
}

// CloneTokenSecretName is the per-build Secret carrying the GitHub
// installation token the clone step uses (created by Create).
func CloneTokenSecretName(buildName string) string { return buildName + "-token" }

// DeleteCloneTokenSecret removes a build's clone-token Secret. Every
// terminal transition calls it (directly or via the Poller/Service
// wrappers): the Secret holds a live installation token that any pod with
// secrets:get in the namespace can read until the Job TTL reaps it, and
// the TTL never runs for a build whose Job was never created. NotFound is
// success.
func DeleteCloneTokenSecret(ctx context.Context, k *kube.Client, ns, buildName string) error {
	if k == nil || k.Clientset == nil {
		return nil
	}
	err := k.Clientset.CoreV1().Secrets(ns).Delete(ctx, CloneTokenSecretName(buildName), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete clone-token secret %s/%s: %w", ns, CloneTokenSecretName(buildName), err)
	}
	return nil
}

// deleteCloneTokenSecret is DeleteCloneTokenSecret for Service-side
// terminal paths (cancel, supersede): bounded, logged, never fails the
// caller.
func (s *Service) deleteCloneTokenSecret(ns, buildName string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := DeleteCloneTokenSecret(ctx, s.Kube, ns, buildName); err != nil {
		slog.Default().Warn("builds: delete clone-token secret", "build", buildName, "err", err)
	}
}

// deleteCloneTokenSecret removes the per-build token Secret once the
// build is terminal. Detaches from the caller's context (which may be
// about to return) so a slow apiserver doesn't block the build-marker
// patch; errors are logged and swallowed.
func (p *Poller) deleteCloneTokenSecret(ns, buildName string) {
	if p.Svc == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := DeleteCloneTokenSecret(ctx, p.Svc.Kube, ns, buildName); err != nil {
			p.logger().Warn("delete clone-token secret", "build", buildName, "ns", ns, "err", err)
		}
	}()
}

// annPromotedBuild + annPromotedAt stamp on the env CR record which
// build last won the promote race. A staler concurrent promote
// (Build A finished after Build B, but B was triggered later)
// otherwise silently shadows the newer image — under back-to-back
// pushes, production runs the older code. Compare-and-set on these
// annotations gives last-trigger-wins semantics regardless of which
// finishes first.
const (
	annPromotedBuild = kube.AnnPromotedBuild
	annPromotedAt    = kube.AnnPromotedAt
)

// buildTriggerTimestamp returns the wall-clock the build was created
// at, fallback to "" if unset (older CRs). Used as the comparator for
// the promote-CAS check. CR creationTimestamp is monotonic per build
// pod within a single apiserver, which is good enough — we only need
// to order builds for the same service against each other.
func buildTriggerTimestamp(b *kube.KusoBuild) string {
	if at := b.Annotations[annTriggeredAt]; at != "" {
		if _, err := time.Parse(time.RFC3339Nano, at); err == nil {
			return at
		}
	}
	if !b.CreationTimestamp.IsZero() {
		return b.CreationTimestamp.UTC().Format(time.RFC3339Nano)
	}
	return ""
}

// queuedBefore orders queued builds oldest first: by trigger time when
// both carry one, else creationTimestamp, ties broken on name.
func queuedBefore(a, b *kube.KusoBuild) bool {
	ta, errA := time.Parse(time.RFC3339Nano, a.Annotations[annTriggeredAt])
	tb, errB := time.Parse(time.RFC3339Nano, b.Annotations[annTriggeredAt])
	if errA == nil && errB == nil && !ta.Equal(tb) {
		return ta.Before(tb)
	}
	ca, cb := a.CreationTimestamp, b.CreationTimestamp
	if ca.Equal(&cb) {
		return a.Name < b.Name
	}
	return ca.Before(&cb)
}

// promotedAtIsNewer reports whether the env's recorded promoted-at (prev)
// is strictly newer than this build's trigger (bTrigger) — i.e. a younger
// build already won the promote race, so the current build must skip to
// avoid overwriting production with older code.
//
// It compares parsed time.Time values, NOT raw strings. The naive
// `prev > bTrigger` lexicographic compare is UNSOUND across the two
// timestamp formats we mix here: build triggers are stamped whole-second
// RFC3339 (buildTriggerTimestamp uses RFC3339Nano but CreationTimestamp
// has second granularity → no fractional part → "…:05Z"), while a user
// rollback stamps promoted-at with fractional RFC3339Nano ("…:05.123Z").
// Within the same second the byte after the seconds differs — '.' (0x2E)
// sorts BEFORE 'Z' (0x5A) — so the fractional rollback string compares as
// SMALLER than the whole-second build string. Lexicographically the guard
// then reads "prev(rollback) < bTrigger(build)" → does NOT skip → the
// in-flight auto-promote clobbers the user's rollback. Parsing to time.Time
// orders them correctly (rollback at .123 is genuinely after the second
// boundary, so it wins).
//
// RFC3339Nano parses both the fractional and whole-second forms, so one
// parser covers every stamp we write. Parse failure is treated
// conservatively as "not newer" (don't skip): that preserves the original
// intent — an unparseable/empty prev never blocks a promote — and matches
// the old code, which no-op'd the guard when prev was "".
func promotedAtIsNewer(prev, bTrigger string) bool {
	if prev == "" || bTrigger == "" {
		return false
	}
	pv, err := time.Parse(time.RFC3339Nano, prev)
	if err != nil {
		return false
	}
	bt, err := time.Parse(time.RFC3339Nano, bTrigger)
	if err != nil {
		return false
	}
	return pv.After(bt)
}

// promoteEnvImageCAS patches the build's image onto one env with real
// compare-and-set semantics on the promoted-at annotation. The naive
// "read from a List snapshot, then unconditionally MergePatch" pattern
// has a TOCTOU: two pollers (leader flip / brief double-leadership) or
// two builds finishing on back-to-back ticks both read the stale
// promoted-at, both pass the last-trigger-wins guard, then patch in
// arbitrary order — last writer by wall-clock wins, which can pin prod
// to the OLDER build's image. Here we re-Get the env, re-evaluate the
// guard against the FRESH annotation, and patch with a resourceVersion
// precondition so a concurrent write that moved promoted-at is rejected
// with 409; we retry and re-evaluate. Returns (patched, err): patched is
// false when the guard skipped the env (a newer trigger already won) or
// the env vanished.
func (p *Poller) promoteEnvImageCAS(ctx context.Context, ns, envName, bName, bTrigger string, img *kube.KusoImage) (bool, error) {
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		raw, err := p.Svc.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
			Get(ctx, envName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, fmt.Errorf("get env %s: %w", envName, err)
		}
		e, derr := kube.DecodeEnvironment(raw)
		if derr != nil {
			return false, fmt.Errorf("decode env %s: %w", envName, derr)
		}
		// Re-evaluate the last-trigger-wins guard against the fresh
		// annotation, not the stale List snapshot. Compare parsed times,
		// not raw strings — see promotedAtIsNewer for why the lexicographic
		// compare is unsound across the whole-second vs fractional stamps.
		if prev := kube.LastDeployAt(e); promotedAtIsNewer(prev, bTrigger) {
			p.logger().Info("build promote skipped (older trigger than current, CAS recheck)",
				"env", envName, "build", bName, "buildTrigger", bTrigger, "envPromotedAt", prev)
			return false, nil
		}
		// Mutate the freshly-read object in place and Update it. Update
		// carries the object's resourceVersion as an optimistic-concurrency
		// precondition: the apiserver returns 409 if the env changed since
		// our Get, which closes the TOCTOU the old unconditional MergePatch
		// had. On conflict we re-read and re-evaluate the guard.
		spec, _ := raw.Object["spec"].(map[string]any)
		if spec == nil {
			spec = map[string]any{}
			raw.Object["spec"] = spec
		}
		newImage := map[string]any{
			"repository": img.Repository,
			"tag":        img.Tag,
			"pullPolicy": "IfNotPresent",
		}
		if img.Digest != "" {
			newImage["digest"] = img.Digest
			newImage["digestRef"] = img.DigestRef
		}
		if archs := img.RunsOn(); len(archs) > 0 {
			newImage["archs"] = stringsToAny(archs)
			newImage["archRef"] = img.ArchRef
		}
		if was, _ := spec["image"].(map[string]any); was["tag"] != newImage["tag"] {
			spec["waitScript"] = int64(kube.CurrentWaitScript)
		}
		spec["image"] = newImage
		// A promotion still waiting for its release hook would land later
		// and take the env back to an older image.
		delete(spec, "pendingImage")
		// Release the pre-build holding state: a build-based env is created
		// with replicaCount=0 (see projects.AddService) so it doesn't
		// crash-loop a placeholder ":latest" pod before the first image
		// exists. The first promote is the moment a real image lands, so
		// bump replicas off 0 here. Restore to the autoscaling floor when an
		// HPA owns scaling, else to 1; a user who explicitly scaled to 0
		// later (sleep) isn't affected because that path edits the env after
		// it already has an image (rc stays whatever they set on subsequent
		// promotes — we only lift the initial hold, i.e. rc==0 with no prior
		// promoted-build annotation).
		if e.Spec.ReplicaCount != nil && *e.Spec.ReplicaCount == 0 && e.Annotations[annPromotedBuild] == "" {
			restore := int64(1)
			if e.Spec.Autoscaling != nil && e.Spec.Autoscaling.Enabled && e.Spec.Autoscaling.MinReplicas > 0 {
				restore = int64(e.Spec.Autoscaling.MinReplicas)
			}
			spec["replicaCount"] = restore
		}
		meta, _ := raw.Object["metadata"].(map[string]any)
		anns, _ := meta["annotations"].(map[string]any)
		if anns == nil {
			anns = map[string]any{}
			meta["annotations"] = anns
		}
		delete(anns, kube.AnnPendingBuild)
		delete(anns, kube.AnnPendingAt)
		anns[annPromotedBuild] = bName
		anns[annPromotedAt] = bTrigger
		if _, uerr := p.Svc.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
			Update(ctx, raw, metav1.UpdateOptions{}); uerr != nil {
			if apierrors.IsConflict(uerr) {
				// Someone moved the env under us — re-read and re-evaluate.
				continue
			}
			if apierrors.IsNotFound(uerr) {
				return false, nil
			}
			return false, fmt.Errorf("promote-update env %s: %w", envName, uerr)
		}
		return true, nil
	}
	return false, fmt.Errorf("promote env %s: exhausted CAS retries (persistent conflict)", envName)
}

// promoteImage patches the new image tag onto every KusoEnvironment
// whose branch matches the build's branch. That's:
//
//   - the production env when builds are triggered against the project
//     default branch (whether by a push webhook or a manual `build trigger`);
//   - the preview-pr-N env when builds are triggered against a PR head
//     ref (via the dispatcher's onPullRequest path);
//   - both envs when somebody manually triggers a build with the same
//     branch as the PR they're testing — that's a no-op for production
//     in practice because webhook flows separate the two.
//
// Matching is on spec.branch over the env list filtered to this build's
// service.
//
// previewPromotionAllowed keeps preview builds and persistent envs apart.
// Branch matching alone can't: a PR's head branch can be a branch a
// persistent env tracks (a staging -> main release PR, or head = main).
// A preview build promotes only into the env it was built for (direct) or,
// for a fromService worker, into that worker's preview for the same PR. A
// build with no preview marker never promotes into a preview env.
func previewPromotionAllowed(b *kube.KusoBuild, e *kube.KusoEnvironment, direct bool) bool {
	if !targetEnvAllows(b, e) {
		return false
	}
	target := b.Annotations[AnnPreviewEnv]
	if target == "" {
		return e.Spec.Kind != "preview"
	}
	if direct {
		return e.Name == target
	}
	pr := b.Annotations[AnnPreviewPR]
	return e.Spec.Kind == "preview" && e.Spec.PullRequest != nil && pr != "" &&
		strconv.Itoa(e.Spec.PullRequest.Number) == pr
}

// promotionBranchMatches decides whether a build on buildBranch may
// promote to an env whose spec.branch is envBranch, given the project's
// defaultBranch. Rules (MED-6):
//   - both set: exact match required.
//   - env branch unset: the env is treated as the DEFAULT-branch env, so
//     only a default-branch build (or a build with no branch) promotes to
//     it — NOT an arbitrary feature/staging branch. This closes the hole
//     where a branch-unset production env received images from every push.
//   - build branch unset (manual trigger with no branch): matches any env
//     (unchanged behaviour — a deliberate manual promote).
func promotionBranchMatches(buildBranch, envBranch, defaultBranch string) bool {
	if buildBranch == "" {
		return true
	}
	if envBranch == "" {
		return buildBranch == defaultBranch
	}
	return buildBranch == envBranch
}

// claimPromotion marks the build as being deployed, the point from which
// cancelBuild refuses. Both writes carry a resourceVersion precondition, so
// exactly one of a claim and a concurrent cancel wins. ok=false means the
// build was cancelled. A build whose CR is gone can't be cancelled either.
func (p *Poller) claimPromotion(ctx context.Context, ns, name string) (ok bool, err error) {
	for range 5 {
		cur, err := p.Svc.Kube.GetKusoBuild(ctx, ns, name)
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("re-read build before promote: %w", err)
		}
		if buildPhase(cur) == "cancelled" {
			return false, nil
		}
		if cur.Annotations[annPromoting] != "" {
			return true, nil
		}
		patch := fmt.Appendf(nil, `{"metadata":{"resourceVersion":%q,"annotations":{%q:%q}}}`,
			cur.ResourceVersion, annPromoting, time.Now().UTC().Format(time.RFC3339))
		_, err = p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
			Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
		if err == nil || apierrors.IsNotFound(err) {
			return true, nil
		}
		if !apierrors.IsConflict(err) {
			return false, fmt.Errorf("claim promotion: %w", err)
		}
	}
	return false, fmt.Errorf("claim promotion of %s: persistent conflict", name)
}

// releasePromotion makes the build cancellable again after a promotion
// that reached no env. Best-effort: the next attempt retries it.
func (p *Poller) releasePromotion(ctx context.Context, ns, name string) {
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:null}}}`, annPromoting)
	if _, err := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).
		Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil && !apierrors.IsNotFound(err) {
		p.logger().Warn("clear promotion claim", "build", name, "ns", ns, "err", err)
	}
}

// promoteImageCount promotes the build's image to its envs and reports
// how many of them took it (0 when a newer build already won every env,
// or no env tracks the build's branch).
func (p *Poller) promoteImageCount(ctx context.Context, ns string, b *kube.KusoBuild) (int, error) {
	if b.Spec.Image == nil {
		return 0, nil
	}
	if err := p.promotionImageMissing(ctx, b); err != nil {
		return 0, err
	}
	// List only envs that belong to this build's project + service.
	// Without the selector, every promotion walks every env in the
	// namespace — fine at 5 envs, painful at 50 (preview-env explosion
	// path).
	//
	// Env labels carry the SHORT service name (req.Name), but
	// b.Spec.Service is the FQN form "<project>-<service>". Strip the
	// project prefix so the selector matches the env's labels.
	// The in-memory `e.Spec.Service != b.Spec.Service` check below is
	// a belt-and-braces fallback for older envs missing the label.
	shortService := strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-")
	if shortService == "" {
		shortService = b.Spec.Service
	}
	selector := kube.LabelSelector(map[string]string{
		kube.LabelProject: b.Spec.Project,
		kube.LabelService: shortService,
	})
	raw, err := p.Svc.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
		List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return 0, fmt.Errorf("list envs for promotion: %w", err)
	}
	bTrigger := buildTriggerTimestamp(b)
	pinned := p.lazyPinnedImage(ctx, ns, b)
	// Resolve the project's default branch once (MED-6). An env with an
	// UNSTAMPED branch (spec.branch == "") used to match EVERY build, so a
	// push to `staging` could promote to a branch-unset production env. We
	// now treat an empty env branch as "the default branch" — it matches
	// only default-branch builds, not arbitrary feature/staging branches.
	defaultBranch := p.Svc.defaultBranchIn(ctx, ns, b.Spec.Project, b.Spec.Service)
	matched := 0
	// promoteErr records whether promoting to ANY matched env hit a
	// hard error (CAS exhausted, apiserver blip on the env Update). We
	// do NOT abort the loop on the first such error — abandoning the
	// remaining envs would leave e.g. production promoted but staging
	// stranded on the old image with no retry. Instead we log, keep
	// going, and surface a non-nil error at the end so markSucceeded
	// declines to mark the build terminal and the next poller tick
	// retries the whole promotion (promoteEnvImageCAS is idempotent —
	// already-promoted envs skip via the last-trigger-wins guard).
	var promoteErr error
	// releaseBlocked records whether a release hook (migration) failed or
	// errored for ANY of this build's source envs. When it did, the build's
	// image is unverified (migrations didn't apply), so we must NOT promote
	// it — neither to the source env (handled per-env via `continue` below)
	// NOR to fromService consumers (runtime=worker siblings). Without this
	// flag the second promote loop would push the un-migrated image to the
	// worker even though the api env correctly refused it.
	releaseBlocked := false
	claimed := false
	for i := range raw.Items {
		e, err := kube.DecodeEnvironment(&raw.Items[i])
		if err != nil {
			continue
		}
		if e.Spec.Service != b.Spec.Service {
			continue
		}
		if !previewPromotionAllowed(b, e, true) {
			continue
		}
		if !promotionBranchMatches(b.Spec.Branch, e.Spec.Branch, defaultBranch) {
			continue
		}
		// Last-trigger-wins guard against back-to-back finishes.
		// If a younger build already promoted, skip — this build
		// would otherwise overwrite production with older code. This is
		// an early-out on the stale List snapshot; the authoritative
		// re-check happens under CAS in promoteEnvImageCAS below.
		// Parsed-time compare (see promotedAtIsNewer) — a raw string
		// compare inverts ordering within a second and lets an auto-promote
		// clobber a user rollback.
		if prev := kube.LastDeployAt(e); promotedAtIsNewer(prev, bTrigger) {
			p.logger().Info("build promote skipped (older trigger than current)",
				"env", e.Name, "build", b.Name, "buildTrigger", bTrigger, "envPromotedAt", prev)
			continue
		}
		if addon := p.startingAddon(ctx, ns, e, time.Now()); addon != "" {
			p.noteWait(ctx, ns, b, annAddonWait, addon)
			return matched, fmt.Errorf("%w: %s waits for %s", errAddonStarting, e.Name, addon)
		}
		p.noteWait(ctx, ns, b, annAddonWait, "")
		// Release-hook gate: if the env carries a release command,
		// run it as a Job against the NEW image BEFORE patching the
		// env's image tag. On non-zero exit (or timeout) the build
		// is marked release-failed, no patch happens, existing pods
		// keep running on the previous image, and we emit a notify
		// event so the failure doesn't bury itself.
		//
		// Idempotency: the Job name is per-(env, repository:tag), so a
		// re-deploy of the same tag is a no-op (Job exists, already
		// succeeded). See releaserun.JobName.
		if shouldRunRelease(e) && p.ReleaseRunner != nil {
			// Pre-deploy snapshot: when the env opts in, snapshot its
			// subscribed postgres addon(s) BEFORE the migration runs so a
			// bad migration has a one-click restore. A snapshot infra
			// failure blocks the deploy — if we promised a safety net and
			// couldn't take it, don't proceed into the migration.
			if shouldSnapshot(e, p.Snapshotter) && !releaseWillSkip(ctx, p.ReleaseRunner, ns, e) {
				snapKeys, serr := p.snapshotBeforeRelease(ctx, ns, b, e)
				if errors.Is(serr, addonop.ErrBusy) {
					p.noteReleaseWait(ctx, ns, b, e.Name+": "+serr.Error())
					return matched, fmt.Errorf("%w: %s waits: %w", errReleaseStillRunning, e.Name, serr)
				}
				if serr != nil && ctx.Err() != nil {
					// Cut off while waiting; the hook hasn't started, and the
					// next leader takes it from here.
					return matched, fmt.Errorf("%w: snapshot for %s still running when the promote budget ended: %w", errReleaseStillRunning, e.Name, ctx.Err())
				}
				if serr != nil {
					releaseBlocked = true
					p.logger().Error("pre-deploy snapshot failed — blocking deploy",
						"env", e.Name, "build", b.Name, "err", serr)
					// Write the terminal phase. Without this the build falls
					// through to markSucceeded (whose guard only bails on an
					// already-terminal phase) and is stamped SUCCEEDED with
					// spec.done=true — which makes it invisible to
					// observeNamespace forever. The deploy never happened,
					// no retry is possible, and the UI shows a green build
					// while production runs the old image.
					p.markReleaseFailed(ctx, ns, b, e, releaserun.Result{
						Outcome: releaserun.OutcomeFailed,
						Message: "pre-deploy snapshot failed: " + serr.Error(),
					})
					continue
				}
				p.logger().Info("pre-deploy snapshot taken",
					"env", e.Name, "build", b.Name, "keys", snapKeys)
			}
			res, rerr := p.ReleaseRunner.Run(ctx, ns, e, b.Spec.Image)
			// The hook can run for minutes; a Cancel in that window
			// (which also deletes the release Job) must win over both
			// the CAS promote and a release-failed stamp.
			if cur, gerr := p.Svc.Kube.GetKusoBuild(ctx, ns, b.Name); gerr == nil && buildPhase(cur) == "cancelled" {
				p.logger().Info("build cancelled during release hook; not promoting",
					"env", e.Name, "build", b.Name)
				return matched, nil
			}
			if errors.Is(rerr, addonop.ErrBusy) {
				// Not started; the next tick tries again, with a snapshot of
				// what the database is by then.
				if err := p.forgetSnapshot(ctx, ns, b, e); err != nil {
					return matched, err
				}
				p.noteReleaseWait(ctx, ns, b, e.Name+": "+strings.TrimPrefix(rerr.Error(), "release hook: "))
				return matched, fmt.Errorf("%w: %s waits: %w", errReleaseStillRunning, e.Name, rerr)
			}
			p.noteReleaseWait(ctx, ns, b, "")
			if rerr != nil && ctx.Err() != nil {
				// Our own budget ran out (a hook longer than
				// promoteAsyncTimeout) or leadership moved: the Job is
				// still running, not broken. Leave the build
				// non-terminal; the next tick polls the same Job. Marking
				// it release-failed here paged a false "infra error".
				return matched, fmt.Errorf("%w: release hook for %s still running when the promote budget ended: %w", errReleaseStillRunning, e.Name, ctx.Err())
			}
			if rerr != nil {
				// Infra error talking to kube — do NOT promote: the image
				// is unverified, so block fromService propagation too.
				releaseBlocked = true
				p.logger().Error("release hook run failed (infra error)",
					"env", e.Name, "build", b.Name, "err", rerr)
				// Mark it terminal-failed rather than leaving it to fall
				// through to markSucceeded.
				//
				// The old comment here claimed "the next poller tick will
				// retry". That was never true: control reaches the
				// releaseBlocked branch below, returns nil, and
				// markSucceeded then stamps phase=succeeded +
				// spec.done=true — which observeNamespace skips forever.
				// A transient apiserver error therefore produced a GREEN
				// build with production still on the old image and no
				// retry path at all. Failing loudly is recoverable (the
				// release Job is keyed per env+tag, so a re-trigger is
				// idempotent); failing silently-green is not.
				p.markReleaseFailed(ctx, ns, b, e, releaserun.Result{
					Outcome: releaserun.OutcomeFailed,
					Message: "release hook could not be started (infra error): " + rerr.Error(),
				})
				continue
			}
			if res.Outcome != releaserun.OutcomeSucceeded {
				releaseBlocked = true
				p.logger().Warn("release hook failed — skipping image promote",
					"env", e.Name, "build", b.Name, "outcome", res.Outcome, "job", res.JobName, "msg", res.Message)
				p.markReleaseFailed(ctx, ns, b, e, res)
				continue
			}
			if res.Skipped {
				p.logger().Warn("release hook skipped: env reaches production data",
					"env", e.Name, "build", b.Name, "reason", res.Message)
			} else {
				p.logger().Info("release hook succeeded",
					"env", e.Name, "build", b.Name, "job", res.JobName)
			}
		}
		if !claimed {
			ok, cerr := p.claimPromotion(ctx, ns, b.Name)
			if cerr != nil {
				return matched, cerr
			}
			if !ok {
				p.logger().Info("build cancelled before promote; not promoting", "env", e.Name, "build", b.Name)
				return matched, nil
			}
			claimed = true
		}
		promoted, err := p.promoteEnvImageCAS(ctx, ns, e.Name, b.Name, bTrigger, pinned())
		if err != nil {
			// Don't abort — log and keep promoting the other envs so a
			// transient error on one doesn't strand the rest on the old
			// image. The end-of-func error keeps the build retriable.
			promoteErr = fmt.Errorf("env %s: %w", e.Name, err)
			p.logger().Error("promote env failed; continuing with remaining envs",
				"env", e.Name, "build", b.Name, "err", err)
			continue
		}
		if !promoted {
			continue
		}
		matched++
		p.logger().Info("build promoted", "env", e.Name, "ns", ns, "tag", b.Spec.Image.Tag, "build", b.Name)
	}
	if matched == 0 {
		p.logger().Warn("build succeeded but no env matched for promotion",
			"service", b.Spec.Service, "branch", b.Spec.Branch, "tag", b.Spec.Image.Tag)
	}

	// runtime=worker services use FromService to point at a sibling whose
	// image they reuse. When the sibling builds, those workers also need
	// the new tag — otherwise the worker env sits at the old image (or
	// the default empty image=":latest" InvalidImageName state on a
	// brand-new service). The first promotion loop above keyed by
	// e.Spec.Service so it can't reach the workers; this second loop
	// walks the same namespace and patches every env whose owning
	// service has FromService == shortService.
	//
	// BUT: only propagate when the source build's release hook(s) passed.
	// A release-failed build's image has un-applied migrations; pushing it
	// to a worker (which has no release hook of its own to gate on) would
	// run the worker against a schema the migration never created. The
	// worker stays on its previous image until a build's release succeeds.
	if releaseBlocked {
		p.logger().Warn("release hook blocked promotion — not propagating image to fromService consumers",
			"service", b.Spec.Service, "build", b.Name)
		if promoteErr != nil {
			// The build has ended, so nothing retries this env by itself.
			p.appendBuildMessage(ctx, ns, b.Name, fmt.Sprintf("Not deployed either: %s. `kuso build retry-release` tries both again.", promoteErr))
		}
		// A blocked release means the image is intentionally NOT promoted
		// yet; that's not a promotion failure to retry here (markReleaseFailed
		// already handled the source env). Report success so the build is
		// marked terminal — the release-failed annotation is the record.
		return matched, nil
	}
	// Repoint crons that inherit this service's image. Same rationale as
	// the fromService fan-out below: a consumer that carries a snapshot
	// of the image goes stale on every deploy and breaks outright once
	// registry GC reaps the pinned tag.
	// Only when this build actually reached an env: an older build that
	// finishes after a newer one has promoted matches nothing above (the
	// promoted-at guard skips it) and must not drag the crons back to
	// its image.
	if matched > 0 && b.Annotations[AnnPreviewEnv] == "" {
		if err := p.promoteToCrons(ctx, ns, b, shortService); err != nil {
			promoteErr = errors.Join(promoteErr, fmt.Errorf("crons: %w", err))
		}
	}
	if !claimed {
		// Its own envs took nothing (none deploys the branch, or a newer
		// build won), but a worker may.
		if ok, cerr := p.claimPromotion(ctx, ns, b.Name); cerr != nil || !ok {
			return matched, cerr
		}
	}
	// A worker left on the old image while the web runs the new (migrated)
	// one is retried like any env: the build stays unfinished until it took.
	if err := p.promoteToFromServiceConsumers(ctx, ns, b, shortService, bTrigger); err != nil {
		promoteErr = errors.Join(promoteErr, fmt.Errorf("fromService consumers: %w", err))
	}
	if promoteErr != nil {
		// At least one matched env failed to promote. Return an error so
		// markSucceeded does NOT stamp the build terminal — the next
		// poller tick re-enters checkBuild → markSucceeded → promoteImage
		// and retries the failed env(s). Idempotent for the ones that
		// already landed.
		if matched == 0 {
			p.releasePromotion(ctx, ns, b.Name)
		}
		return matched, fmt.Errorf("one or more envs failed to promote for build %s (last: %w)", b.Name, promoteErr)
	}
	return matched, nil
}

// promoteToFromServiceConsumers patches the image tag onto every env
// owned by a service whose Spec.FromService matches the just-built
// service. This is the runtime=worker / fromService pattern: the
// worker has no repo of its own and inherits the sibling's image.
//
// Walks the project's KusoServices first to find names with the
// matching FromService field, then walks envs filtered by that
// service. Branch and last-trigger guards mirror the main promote
// loop so a worker doesn't get pinned to an older tag.
func (p *Poller) promoteToFromServiceConsumers(ctx context.Context, ns string, b *kube.KusoBuild, sourceShortName, bTrigger string) error {
	if b.Spec.Image == nil {
		return nil
	}
	rawSvcs, err := p.Svc.Kube.LiveProjectCRs(ctx, kube.GVRServices, ns, b.Spec.Project)
	if err != nil {
		return fmt.Errorf("list services: %w", err)
	}
	// MED-6: same empty-env-branch = default-branch semantics as promoteImage.
	defaultBranch := p.Svc.defaultBranchIn(ctx, ns, b.Spec.Project, b.Spec.Service)
	pinned := p.lazyPinnedImage(ctx, ns, b)
	var errs []error
	for i := range rawSvcs {
		var s kube.KusoService
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(rawSvcs[i].Object, &s); err != nil {
			continue
		}
		// CR names are only prefix-unique: another project's worker CR can
		// share its name with one of this project's services.
		if s.Spec.Project != b.Spec.Project || s.Spec.FromService != sourceShortName {
			continue
		}
		// Find this service's envs and patch each.
		workerSelector := kube.LabelSelector(map[string]string{
			kube.LabelProject: b.Spec.Project,
			kube.LabelService: strings.TrimPrefix(s.Name, b.Spec.Project+"-"),
		})
		rawEnvs, err := p.Svc.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
			List(ctx, metav1.ListOptions{LabelSelector: workerSelector})
		if err != nil {
			errs = append(errs, fmt.Errorf("list envs of %s: %w", s.Name, err))
			continue
		}
		workerPromoted := 0
		for j := range rawEnvs.Items {
			e, err := kube.DecodeEnvironment(&rawEnvs.Items[j])
			if err != nil {
				continue
			}
			if !previewPromotionAllowed(b, e, false) {
				continue
			}
			if !promotionBranchMatches(b.Spec.Branch, e.Spec.Branch, defaultBranch) {
				continue
			}
			// Parsed-time compare (see promotedAtIsNewer) — raw string
			// compare is unsound across whole-second vs fractional stamps.
			if prev := kube.LastDeployAt(e); promotedAtIsNewer(prev, bTrigger) {
				continue
			}
			promoted, err := p.promoteEnvImageCAS(ctx, ns, e.Name, b.Name, bTrigger, pinned())
			if err != nil {
				errs = append(errs, fmt.Errorf("env %s: %w", e.Name, err))
				continue
			}
			if !promoted {
				continue
			}
			workerPromoted++
			p.logger().Info("worker env promoted via fromService",
				"env", e.Name, "fromService", sourceShortName, "tag", b.Spec.Image.Tag)
		}
		// Crons on the worker inherit the same image; without this they
		// stayed on their creation-time snapshot forever.
		if workerPromoted > 0 {
			workerShort := strings.TrimPrefix(s.Name, b.Spec.Project+"-")
			if err := p.promoteToCrons(ctx, ns, b, workerShort); err != nil {
				errs = append(errs, fmt.Errorf("crons of %s: %w", s.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// promoteToCrons repoints every KusoCron that inherits this service's
// image at the newly-built tag.
//
// A cron SNAPSHOTS the production env's image at creation time
// (crons.resolveFromProductionEnv) and, before this, only ever
// re-resolved when someone hit the "Sync image" button /
// `kuso cron sync`. So every deploy left the cron one build further
// behind, and the drift was invisible while the old tag still existed
// in the registry. Once the weekly registry GC reaped it, the CronJob
// started failing ImagePullBackOff on every fire — with the pod stuck
// retrying, that is a pod.crashed alert every ~25 minutes, forever.
//
// Observed on acornshop-internal-system-daily-sweeps: three nightly
// runs completed fine, then the run after GC failed permanently while
// the service itself was healthy on a newer tag.
//
// Errors are logged, never fatal: the env promotion already succeeded
// and users are serving traffic. A missed cron re-sync is fixed by the
// next build or an explicit sync.
func (p *Poller) promoteToCrons(ctx context.Context, ns string, b *kube.KusoBuild, sourceShortName string) error {
	if b.Spec.Image == nil {
		return nil
	}
	// Only a PRODUCTION-branch build may repoint crons.
	//
	// A cron has no branch dimension — it resolves its image from the
	// project's production env — so without this guard a staging or
	// feature-branch build repointed every production cron at its own
	// image. The next scheduled fire then ran production data through
	// unreviewed code. The sibling promoter
	// (promoteToFromServiceConsumers) has carried this guard since MED-6;
	// this one was written without it.
	if t := b.Annotations[AnnTargetEnv]; t != "" && t != "production" {
		return nil
	}
	defaultBranch := p.Svc.defaultBranchIn(ctx, ns, b.Spec.Project, b.Spec.Service)
	if !promotionBranchMatches(b.Spec.Branch, "", defaultBranch) {
		p.logger().Info("not repointing crons: build is not on the production branch",
			"build", b.Name, "branch", b.Spec.Branch, "defaultBranch", defaultBranch)
		return nil
	}
	return p.Svc.repointCrons(ctx, ns, b.Spec.Project, sourceShortName, *b.Spec.Image, p.logger())
}

var errEnvMovedOn = errors.New("production env runs another image")

// repointCrons moves every non-pinned KusoCron that inherits
// project/sourceShortName's image to img, refreshing the env it inherits
// from the production env. Shared by build promotion and rollback.
func (s *Service) repointCrons(ctx context.Context, ns, project, sourceShortName string, img kube.KusoImage, log *slog.Logger) error {
	// They follow what the production env runs already; whoever moved it was
	// judged there.
	ctx = kube.WithRecorded(kube.WithServerValues(ctx))
	crons, err := s.Kube.ListProjectCrons(ctx, ns, project)
	if err != nil {
		return fmt.Errorf("list crons: %w", err)
	}
	var errs []error
	for i := range crons {
		c := &crons[i]
		if c.Spec.Project != project {
			continue
		}
		// Project crons carry their OWN image and must not be
		// repointed — Service is unused there by contract. Only crons
		// that inherit the parent service's image are in scope.
		if !c.Spec.InheritsService() {
			continue
		}
		// Opt-out: a pinned cron runs a deliberately-chosen image and
		// only `kuso cron sync` moves it. Safe to pin because the
		// registry GC treats cron-referenced tags as in-use.
		if c.Spec.PinImage {
			continue
		}
		// Match on BOTH name shapes. crons.Add stores the
		// fully-qualified "<project>-<service>" in spec.service, but the
		// caller hands us the SHORT name (promoteImage derives
		// shortService by trimming the project prefix). Comparing only
		// against the short form silently matched nothing — the same
		// short-vs-FQN mismatch that defeated addons.Delete's exclude
		// key. Accept either so hand-written CRs using the short form
		// work too.
		if c.Spec.Service == "" {
			continue
		}
		cronShort := strings.TrimPrefix(c.Spec.Service, project+"-")
		if c.Spec.Service != sourceShortName && cronShort != sourceShortName {
			continue
		}
		name := c.Name
		if _, uerr := s.Kube.UpdateKusoCronWithRetry(ctx, ns, name, func(live *kube.KusoCron) error {
			if live.Spec.Image != nil && live.Spec.Image.Tag == img.Tag {
				return kube.ErrAbortRetry
			}
			// Refresh the env the cron inherits along with the image: vars
			// set since the cron was created otherwise never reach it.
			// The env the cron follows is the one labelled with its
			// envScope; a staging cron must not take production's mounts.
			prod, perr := s.Kube.CronSourceEnv(ctx, ns, project, live)
			// Read after the cron, so the last of a racing promote and
			// rollback to write it saw where the env ended up.
			if perr == nil && prod.Spec.Image != nil && prod.Spec.Image.Tag != "" && prod.Spec.Image.Tag != img.Tag {
				return errEnvMovedOn
			}
			pinned := img
			live.Spec.Image = &pinned
			if perr == nil {
				live.Annotations = kube.WithUnsetMounts(live.Annotations, prod)
				live.Spec.EnvFromSecrets = prod.Spec.EnvFromSecrets
				live.Spec.Env = cronspkg.EnvForCron(prod.Spec.EnvVars)
				live.Spec.SecurityContext = prod.Spec.SecurityContext
			}
			return nil
		}); errors.Is(uerr, kube.ErrAbortRetry) {
			continue
		} else if errors.Is(uerr, errEnvMovedOn) {
			log.Info("not repointing cron: production has moved to another image", "cron", name, "tag", img.Tag)
			continue
		} else if uerr != nil {
			errs = append(errs, fmt.Errorf("cron %s: %w", name, uerr))
			continue
		}
		log.Info("cron image promoted", "cron", name, "service", sourceShortName, "tag", img.Tag)
	}
	return errors.Join(errs...)
}

// ReleaseRunner is the interface the build poller calls into for the
// pre-deploy release Job. Defined locally so the builds package
// doesn't import releaserun directly — keeps the import graph one-
// way (main.go wires the concrete type in).
type ReleaseRunner interface {
	Run(ctx context.Context, ns string, env *kube.KusoEnvironment, image *kube.KusoImage) (releaserun.Result, error)
}

// Snapshotter takes a pre-deploy backup of an env's subscribed postgres
// addon(s). Returns the S3 keys of the snapshots taken. Defined locally
// so builds doesn't import the backup handler package directly (keeps the
// import graph one-way; main.go wires the concrete type in).
type Snapshotter interface {
	Snapshot(ctx context.Context, ns string, env *kube.KusoEnvironment) ([]string, error)
}

// shouldSnapshot reports whether a pre-deploy snapshot should run for this
// env: the opt-in flag is set, a snapshotter is wired, and a release hook
// exists (the risk surface). No hook = no migration = nothing to guard.
func shouldSnapshot(e *kube.KusoEnvironment, s Snapshotter) bool {
	return e.Spec.SnapshotBeforeDeploy && s != nil && shouldRunRelease(e)
}

// productionDataGuard is implemented by releaserun.Runner. Checked as an
// optional interface so test fakes of ReleaseRunner don't need it.
type productionDataGuard interface {
	ProductionDataGuard(ctx context.Context, ns string, env *kube.KusoEnvironment) (string, error)
}

// releaseWillSkip reports whether the release hook is going to be skipped
// because a non-production env reaches production's database. The
// pre-deploy snapshot would then dump production for a migration that
// never runs. A guard error returns false: Run hits the same error and
// fails the release, so the snapshot decision doesn't matter.
func releaseWillSkip(ctx context.Context, r ReleaseRunner, ns string, e *kube.KusoEnvironment) bool {
	g, ok := r.(productionDataGuard)
	if !ok {
		return false
	}
	reason, err := g.ProductionDataGuard(ctx, ns, e)
	return err == nil && reason != ""
}

// runPredeploySnapshot invokes the snapshotter and returns the keys taken.
// A non-nil error means the caller must NOT proceed into the migration.
func runPredeploySnapshot(ctx context.Context, ns string, e *kube.KusoEnvironment, s Snapshotter) ([]string, error) {
	return s.Snapshot(ctx, ns, e)
}

// shouldRunRelease reports whether the build poller should run the pre-deploy
// release Job for this env. It runs for any env carrying a release command —
// EXCEPT preview envs. Preview migrations are owned by the seed path
// (previewdb runs the migration AFTER the per-PR clone is (re)seeded, on every
// PR lifecycle event including close→reopen). If the poller also ran the
// release Job for previews it would race the seed (which `pg_dump --clean`s the
// DB after promote) and trip the per-(env,tag) idempotency on reopen, leaving
// the preview un-migrated. Production and other long-lived envs have no seed,
// so the poller stays their migration trigger.
func shouldRunRelease(e *kube.KusoEnvironment) bool {
	if e.Spec.Release == nil || len(e.Spec.Release.Command) == 0 {
		return false
	}
	if e.Spec.Kind == "preview" {
		return false
	}
	return true
}

func (p *Poller) appendBuildMessage(ctx context.Context, ns, name, line string) {
	cur, err := p.Svc.Kube.GetKusoBuild(ctx, ns, name)
	if err == nil {
		err = p.Svc.Kube.PatchCR(ctx, kube.GVRBuilds, ns, name, kube.CRPatch{Annotations: map[string]any{
			annMessage: strings.TrimSpace(cur.Annotations[annMessage] + "\n" + line)}})
	}
	if err != nil {
		p.logger().Warn("add to build message", "build", name, "err", err)
	}
}

// markReleaseFailed stamps the build CR with phase=release-failed and
// a human-readable message, and fires a notify event so the failure
// is surfaced through the bell + webhook channels instead of buried
// in the deployments tab. Best-effort: a kube write failure here only
// affects the surfacing, not the gate (the image tag is still NOT
// patched).
func (p *Poller) markReleaseFailed(ctx context.Context, ns string, b *kube.KusoBuild, e *kube.KusoEnvironment, res releaserun.Result) {
	now := time.Now().UTC().Format(time.RFC3339)
	// Migrations print connection strings and tokens on failure; scrub
	// before anything is stamped or sent to a channel.
	secretVals, known := p.Svc.secretValuesToStore(ctx, ns, b)
	if !known {
		res.LogTail, res.LogTailLong = "", ""
	}
	res.LogTail = redactSecrets(failures.StripEscapes(res.LogTail), secretVals)
	res.LogTailLong = redactSecrets(failures.StripEscapes(res.LogTailLong), secretVals)
	res.Message = redactSecrets(failures.StripEscapes(res.Message), secretVals)
	// The release pod's log tail says why the hook failed; the Job
	// condition message is k8s boilerplate ("backoff limit"), so it is
	// only the fallback.
	msg := res.LogTail
	if msg == "" {
		msg = res.Message
	}
	if msg == "" {
		msg = string(res.Outcome)
	}
	if res.ExitCode != 0 && msg != res.Message {
		msg = fmt.Sprintf("exit code %d: %s", res.ExitCode, msg)
	}
	annotations := map[string]any{
		annPhase:       "release-failed",
		annCompletedAt: now,
		annMessage:     msg,
		annReleaseJob:  res.JobName,
	}
	if res.LogTailLong != "" {
		annotations[annReleaseLogTail] = res.LogTailLong
	}
	if res.LogTail != "" {
		if cj, err := json.Marshal(failures.ClassifyRelease(strings.Split(res.LogTail, "\n"))); err == nil {
			annotations[annClassification] = string(cj)
		}
	}
	// Stamp the build with the failure so the UI's deployments tab can
	// render "Release failed" + a deep-link to the Job logs without
	// inferring it from the env CR.
	if perr := p.Svc.Kube.PatchCR(ctx, kube.GVRBuilds, ns, b.Name, kube.CRPatch{
		Annotations: annotations,
		Labels:      map[string]any{LabelBuildState: BuildStateDone},
		Spec:        map[string]any{"done": true},
	}); perr != nil {
		p.logger().Warn("mark release-failed: patch build", "err", perr, "build", b.Name)
	} else {
		p.deleteCloneTokenSecret(ns, b.Name)
	}
	if p.Notifier != nil {
		short := strings.TrimPrefix(b.Spec.Service, b.Spec.Project+"-")
		label := serviceDisplayLabel(ctx, p.Svc.Kube, ns, b.Spec.Service, short)
		env := e.Labels[kube.LabelEnv]
		if env == "" {
			env = strings.TrimPrefix(e.Name, b.Spec.Service+"-")
		}
		targets := []buildTarget{{Env: env}}
		_, _, fields := buildRichCard(b, label, "failed", "", nil)
		title := fmt.Sprintf("✗ Release failed · %s/%s → %s", b.Spec.Project, label, env)
		// The outcome first: the log tail can fill the whole card.
		desc := "The release hook failed"
		if res.Outcome == releaserun.OutcomeTimedOut {
			desc = "The release hook timed out"
		} else if res.ExitCode != 0 {
			desc = fmt.Sprintf("The release hook exited with code %d", res.ExitCode)
		}
		desc += ". The image was not promoted; existing pods keep running the previous version."
		if res.LogTail == "" && res.Message != "" {
			desc += "\n" + res.Message
		}
		if res.Outcome == releaserun.OutcomeTimedOut {
			fields = append(fields, EnvelopeField{Name: "Outcome", Value: "hook timed out", Inline: true})
		}
		// Reuse the eventBuildFailed channel so existing webhook
		// subscribers pick this up — release failures are a flavour
		// of build-failure as far as alert routing is concerned.
		p.Notifier.Emit(EventEnvelope{
			Type:        eventBuildFailed,
			Title:       title,
			Description: desc,
			Body:        msg,
			LogTail:     res.LogTail,
			Project:     b.Spec.Project,
			Service:     short,
			Env:         env,
			URL:         withEnvParam(buildEventURL(b.Spec.Project, short), targets),
			Severity:    buildSeverity(targets),
			DurationMs:  buildDurationMs(b),
			Fields:      fields,
			Links:       buildCardLinks(b.Spec.Project, short, "release-failed", targets, nil),
		})
		p.noteWaveMember(ctx, ns, b, waveMemberResult{Phase: "release-failed", Label: label, DurationMs: buildDurationMs(b)})
	}
}

// repoProviderOf / repoTokenSecretOf pull the provider + token-secret from
// a service's repo ref (empty when the service or repo is nil). Used to
// stamp them onto the KusoBuild CR so the clone container can auth GitLab.
func repoProviderOf(svc *kube.KusoService) string {
	if svc == nil || svc.Spec.Repo == nil {
		return ""
	}
	return svc.Spec.Repo.Provider
}

func repoTokenSecretOf(svc *kube.KusoService) string {
	if svc == nil || svc.Spec.Repo == nil {
		return ""
	}
	return svc.Spec.Repo.TokenSecret
}

// promoteAsyncTimeout bounds a detached markSucceeded. Sized above the
// longest release hook plus an hour for what runs around it (a rehearsal, a
// pre-deploy snapshot) — it's a backstop against a wedged goroutine, not the
// primary timeout.
const promoteAsyncTimeout = kube.MaxReleaseTimeoutSeconds*time.Second + time.Hour

// markSucceededAsync runs markSucceeded off the poller's tick goroutine.
//
// markSucceeded can block for many minutes when the env defines a
// release hook (Heroku-style migration): ReleaseRunner.Run polls the
// migration Job to completion. Running that inline stalled the whole
// poller — every namespace's build status, the queue dispatcher, and
// the retention sweeps — and, because the poller heartbeat is only
// stamped between ticks while readyz tolerates 30s of staleness, it
// also drained and recycled the leader pod mid-migration.
//
// Semantics are otherwise unchanged, which is what makes this safe:
//
//   - markSucceeded already only stamps the terminal markers AFTER a
//     successful promote (SEC-6). A failure leaves the build
//     non-terminal, so the next tick simply retries — exactly as
//     before, just without blocking the tick.
//   - The `promoting` set makes concurrent ticks idempotent: while a
//     promotion is in flight the build is skipped rather than started
//     twice. Combined with promoteEnvImageCAS's optimistic concurrency,
//     a duplicate promote couldn't corrupt state anyway; this just
//     avoids the wasted work and duplicate release Jobs.
//   - The detached context is derived from the poller's context, so
//     losing leadership still cancels in-flight promotions.
//
// Returns nil always: errors are logged on the worker, and retry is the
// next tick's job.
func (p *Poller) markSucceededAsync(ctx context.Context, ns string, b *kube.KusoBuild) error {
	return p.promoteDetached(ctx, ns, b, p.markSucceeded)
}

// promoteDetached runs a promotion step (markSucceeded, or retryRelease)
// on a detached goroutine, deduped per build via the promoting set.
func (p *Poller) promoteDetached(ctx context.Context, ns string, b *kube.KusoBuild, step func(context.Context, string, *kube.KusoBuild) error) error {
	key := ns + "/" + b.Name
	p.promotingMu.Lock()
	if p.promoting == nil {
		p.promoting = make(map[string]struct{})
	}
	if _, busy := p.promoting[key]; busy {
		p.promotingMu.Unlock()
		return nil // already promoting; next tick re-checks
	}
	p.promoting[key] = struct{}{}
	p.promotingMu.Unlock()

	// Copy the CR: the caller's `b` points into a slice element that the
	// next tick's List overwrites, and the tick keeps reading its maps
	// (CI gate) while markSucceeded writes annotations on this copy, so
	// the maps must be cloned, not shared.
	build := copyBuild(b)
	go func() {
		defer func() {
			p.promotingMu.Lock()
			delete(p.promoting, key)
			p.promotingMu.Unlock()
		}()
		// Detached from the tick, but still a child of the poller's
		// context so leadership loss unwinds it.
		wctx, cancel := context.WithTimeout(ctx, promoteAsyncTimeout)
		defer cancel()
		if err := step(wctx, ns, build); err != nil && !apierrors.IsNotFound(err) && !errors.Is(err, errAddonStarting) {
			// Non-terminal build + logged error: the next tick retries.
			p.logger().Warn("build promote (async) failed; will retry next tick",
				"build", build.Name, "ns", ns, "err", err)
		}
	}()
	return nil
}

// WaitForPromotions blocks until every in-flight async promotion has
// finished, or the context expires. Returns true when the set drained.
//
// Promotion runs off the tick goroutine (see markSucceededAsync), so a
// test that ticks and then asserts on the promoted state would otherwise
// race the worker, and a shutting-down server would cut a promotion off
// mid-way (the next leader's tick reconciles it, so that is a delay, not
// a loss). Shutdown should call it with a bounded ctx.
func (p *Poller) WaitForPromotions(ctx context.Context) bool {
	for {
		p.promotingMu.Lock()
		n := len(p.promoting)
		p.promotingMu.Unlock()
		if n == 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Millisecond):
		}
	}
}

// CreateForService starts the first build of a newly created service.
//
// Thin wrapper over Create so the projects HTTP handler can trigger a
// build without importing this package's request type (see
// handlers.FirstBuildTrigger). branch may be empty — Create resolves
// the service/project default in that case.
//
// TriggeredBy is "system": this build is a side effect of service
// creation, not a user pressing Deploy, and the distinction matters for
// the notification feed and the build cards.
//
// Errors are the caller's to swallow: the service HAS been created by
// the time this runs, so a failed first build must not turn a
// successful creation into an error response.
func (s *Service) CreateForService(ctx context.Context, project, service, branch string) error {
	_, err := s.Create(ctx, project, service, CreateBuildRequest{
		Branch:      branch,
		TriggeredBy: "system",
	})
	return err
}

// getJobCached reads a Job from the informer cache, falling back to a
// live Get on any cache miss. The fallback is load-bearing: callers
// distinguish NotFound (a real "the Job is gone") from a transient
// cache gap, and only the live API can tell them apart.
func (p *Poller) getJobCached(ctx context.Context, ns, name string) (*batchv1.Job, error) {
	if p.Svc != nil && p.Svc.Kube != nil && p.Svc.Kube.Cache != nil {
		if job, ok := p.Svc.Kube.Cache.GetJob(ns, name); ok {
			return job, nil
		}
	}
	return p.Svc.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
}

// doneBuildNeedsPoll reports whether a done build still has poller work:
// a requested release retry, or a GitHub commit status that may not be
// final yet. Mirrors syncCommitStatuses: an unposted build that finished
// before the backfill window is never posted, and a final status
// (success/failure/error) only changes in the window right after the
// build ends (release hook outcome), which the recency check covers.
func doneBuildNeedsPoll(u *unstructured.Unstructured, now time.Time) bool {
	a := u.GetAnnotations()
	// A pending deploy check stays in the poll set so its ready timeout
	// still fires after a poller outage longer than the backfill window.
	if a[annRetryRelease] != "" || a[annDeployCheckPending] == "posted" || a[AnnUnannounced] != "" {
		return true
	}
	finished := u.GetCreationTimestamp().Time
	if t, err := time.Parse(time.RFC3339, a[annCompletedAt]); err == nil {
		finished = t
	}
	if !finished.IsZero() && !finished.Before(now.Add(-commitStatusBackfillWindow)) {
		return true
	}
	switch posted := a[annCommitStatus]; posted {
	case "", "success", "failure", "error":
		return false
	default:
		return true
	}
}

// refMissingReason is the cancel reason of a build whose branch the clone
// didn't find: one never pushed reads the same as one deleted meanwhile,
// so name the branch rather than claim it was deleted.
func refMissingReason(branch string) string {
	if branch == "" {
		return "ref deleted (branch deleted or force-pushed while build was queued)"
	}
	return fmt.Sprintf("branch %q not found in the repository (never pushed, or deleted or force-pushed while the build was queued)", branch)
}
