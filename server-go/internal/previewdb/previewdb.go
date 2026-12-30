// Package previewdb spins up a per-PR clone of the project's postgres
// addons and seeds them with a pg_dump from the source. Used by the
// github webhook flow: when a PR is opened, every preview env points
// at a fresh per-PR addon (instead of sharing production's), so
// reviewers can break the schema without breaking prod.
//
// Flow per addon:
//  1. Look up source addon's spec; copy size/version/database into a
//     new addon CR named "<source>-pr-<N>".
//  2. Wait for the new addon's helm release to land (StatefulSet
//     pods Ready + the "<name>-conn" Secret to exist).
//  3. Spawn a kube Job that runs `pg_dump <source-conn> | psql <clone-conn>`.
//  4. Returns the list of "<clone>-conn" Secret names so the env
//     creation flow can wire envFromSecrets to point at the clones.
//
// On PR close, DeletePRAddons removes every "<source>-pr-<N>" CR;
// the kusoaddon helm chart's uninstall finalizer cleans up the
// StatefulSet + PVCs.

package previewdb

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/addons"
	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
)

// previewCloneNameRE matches addon short names that follow the
// "<source>-pr-<N>" convention used by EnsurePRAddons. Matches both
// well-formed clones (gadgets-pg-pr-35) and the broken accumulated
// names from pre-v0.17.6 sync runs (gadgets-pg-pr-35-pr-35-pr-35).
var previewCloneNameRE = regexp.MustCompile(`-pr-\d+(?:-pr-\d+)*$`)

// isPreviewCloneName returns true when shortName ends in a
// "-pr-<N>" segment (possibly repeated). Used to skip addons that
// are themselves preview clones during sync.
func isPreviewCloneName(shortName string) bool {
	return previewCloneNameRE.MatchString(shortName)
}

type Cloner struct {
	Kube      *kube.Client
	Addons    *addons.Service
	Namespace string
	Logger    *slog.Logger
	// BaseCtx is the server's lifecycle context. Background seed
	// jobs derive from this (with a 30-min timeout) so a graceful
	// shutdown cancels in-flight pg_dump pipes instead of leaving
	// detached goroutines and zombie psql processes against a
	// half-torn-down kube client.
	BaseCtx context.Context

	// seedInFlight dedupes concurrent seed+migrate spawns per clone.
	// EnsurePRAddons runs once per service; several services sharing a
	// DB addon would otherwise each spawn a seed+migrate for the same
	// clone. Guarded by seedMu. See tryAcquireSeed/releaseSeed.
	seedMu       sync.Mutex
	seedInFlight map[string]bool

	// migrateWatch holds the cancel func of the running new-image migrate
	// watcher per clone FQN; a newer push replaces it. Guarded by seedMu.
	migrateWatch map[string]context.CancelFunc
	migrateEvery time.Duration // 0 = migrateWatchEvery; tests shrink it
}

func New(ctx context.Context, k *kube.Client, addonSvc *addons.Service, namespace string, logger *slog.Logger) *Cloner {
	if namespace == "" {
		namespace = "kuso"
	}
	if logger == nil {
		logger = slog.Default()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &Cloner{Kube: k, Addons: addonSvc, Namespace: namespace, Logger: logger, BaseCtx: ctx}
}

// EnsurePRAddons creates per-PR clones for every addon of a
// addons.PreviewCloneKinds kind in the project + kicks off seed Jobs for the
// postgres ones. Returns the list of clone connection-secret names, which
// callers swap into envFromSecrets.
//
// A postgres clone is seeded from seedFrom's clone of the same source (the
// preview's staging env). Production is never a seed source (ISO-4): with
// seedFrom empty or "production", or when seedFrom has no clone of the
// source, the clone starts empty and only gets its migrations.
//
// The other kinds start empty; MySQL and MongoDB get the release hook's
// migrations. Sharing production redis let PR code read and write production
// sessions, caches and queues.
//
// Idempotent: re-running for the same PR (every push) reuses the existing
// clones without re-seeding them; the new image's release hook is run
// against the clone once it is promoted (migrateOnNewImage).
func (c *Cloner) EnsurePRAddons(ctx context.Context, project string, prNumber int, seedFrom string) ([]string, map[string]string, error) {
	return c.EnsureEnvAddonsMapped(ctx, project, fmt.Sprintf("preview-pr-%d", prNumber), EnvAddonOpts{
		Kinds:         addons.PreviewCloneKinds,
		SeedAll:       true,
		SeedFromScope: seedFrom,
		// Keep the historical clone name "<base>-pr-N" (DeletePRAddons + the
		// canvas's -pr-N regex depend on it), even though the env-label scope
		// is "preview-pr-N".
		NameSuffix: fmt.Sprintf("-pr-%d", prNumber),
		PreviewPR:  fmt.Sprintf("%d", prNumber),
	})
}

// EnsureBranchAddons is EnsurePRAddons for a branch env: same kinds, same
// seed rules (staging, never production), clones named "<base>-br-<slug>"
// in scope preview-br-<slug>.
func (c *Cloner) EnsureBranchAddons(ctx context.Context, project, slug, seedFrom string) ([]string, map[string]string, error) {
	return c.EnsureEnvAddonsMapped(ctx, project, kube.BranchEnvScopePrefix+slug, EnvAddonOpts{
		Kinds:         addons.PreviewCloneKinds,
		SeedAll:       true,
		SeedFromScope: seedFrom,
		NameSuffix:    "-br-" + slug,
		PreviewBranch: slug,
	})
}

// EnvAddonOpts controls how EnsureEnvAddons provisions a named env's addons.
type EnvAddonOpts struct {
	// Kinds limits which addon kinds get a per-env instance. Empty = postgres
	// only (the historical preview default). Values: "postgres", "redis", "s3".
	Kinds []string
	// SeedAll, when true, seeds every postgres clone from its SOURCE addon via
	// pg_dump|psql (the preview behavior). When false, postgres clones start
	// EMPTY unless explicitly seeded by a caller-set source — named staging/qa
	// envs default to empty. redis/s3 instances are never seeded.
	SeedAll bool
	// PreviewPR, when non-empty, stamps the preview-specific source-tracking
	// labels (kuso.sislelabs.com/preview-pr + preview-source) so the existing
	// preview-delete sweep keeps working. Empty for named envs.
	PreviewPR string
	// PreviewBranch is PreviewPR for a branch env: its slug, stamped as
	// kuso.sislelabs.com/preview-branch. Same preview behaviour.
	PreviewBranch string
	// SeedFromScope names the env whose postgres clone seeds this env's new
	// clone ("" / "production" = the project's source addon). Only consulted
	// when SeedAll is set.
	SeedFromScope string
	// Resync re-seeds clones that already exist. Without it an existing clone
	// is never re-seeded: re-dumping on every PR push wiped reviewers' data
	// and put a full-database read on production per push.
	Resync bool
	// NameSuffix overrides the clone NAME suffix ("<base><NameSuffix>"). It
	// decouples the clone name from the env-label scope: PR previews keep their
	// historical "<base>-pr-N" name while being labeled env=preview-pr-N (the
	// -pr-N suffix is a contract for DeletePRAddons + the canvas regex). Empty
	// = use "-<envScope>" (named envs: "<base>-staging").
	NameSuffix string
}

func (o EnvAddonOpts) preview() bool { return o.PreviewPR != "" || o.PreviewBranch != "" }

// EnsureEnvAddons creates per-env instances of the project's stateful addons,
// scoped by the kuso.sislelabs.com/env label = envScope, and returns the clones'
// conn-secret names (callers swap these into the env's EnvFromSecrets). Idempotent:
// an existing clone is reused (re-seeded only when SeedAll is set). Postgres clones
// seed from their source when SeedAll is set; redis/s3 instances are always fresh.
func (c *Cloner) EnsureEnvAddons(ctx context.Context, project, envScope string, opts EnvAddonOpts) ([]string, error) {
	conns, _, err := c.EnsureEnvAddonsMapped(ctx, project, envScope, opts)
	return conns, err
}

// EnsureEnvAddonsMapped is EnsureEnvAddons plus the authoritative
// source-conn -> clone-conn mapping.
//
// Callers MUST use this map rather than re-deriving the source name by
// stripping the clone's name suffix. The suffix is not invertible: a
// clone named "<project>-db-pr-52" says its source was short name "db",
// but nothing guarantees an addon by that name still exists — the source
// can be renamed, deleted, or replaced (gadgets swapped its native "db"
// for an external "psdb" while PR 52 was open, 2026-09-03). A stale
// name-derived map silently MISSES, and a missed swap leaves the preview
// pointing at the PRODUCTION database. Only this function, which holds
// the source addon in hand while creating the clone, knows the true pair.
func (c *Cloner) EnsureEnvAddonsMapped(ctx context.Context, project, envScope string, opts EnvAddonOpts) ([]string, map[string]string, error) {
	if c == nil || c.Addons == nil {
		return nil, nil, nil
	}
	wantKind := func(k string) bool {
		if len(opts.Kinds) == 0 {
			return k == "postgres"
		}
		for _, x := range opts.Kinds {
			if x == k {
				return true
			}
		}
		return false
	}
	ns := c.namespaceFor(ctx, project)
	sources, err := c.Kube.ListKusoAddonsLive(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, nil, fmt.Errorf("list addons: %w", err)
	}
	var connSecrets []string
	cloneByOrigin := map[string]string{}
	for i := range sources {
		s := &sources[i]
		if !wantKind(s.Spec.Kind) {
			continue
		}
		// Skip env-scoped addons (a clone) — never clone a clone. The
		// kuso.sislelabs.com/env label marks an addon as belonging to one
		// specific env; the name-suffix fallback catches pre-label clones.
		if s.Labels[kube.LabelEnv] != "" {
			continue
		}
		// Never clone an external addon. There is no StatefulSet to copy and
		// kuso can't create a database on a managed provider, so the "clone"
		// would just be a second pointer at the SAME production database —
		// a PR env writing to live data. Previews use a kuso-managed addon
		// instead; a project that wants preview databases keeps a native
		// postgres addon alongside its external one.
		if s.Spec.External != nil && s.Spec.External.SecretName != "" {
			continue
		}
		shortSrc := addons.ShortName(project, s.Name)
		if isPreviewCloneName(shortSrc) {
			continue
		}
		// A copy of another addon is cloned only once a service asked for
		// it: a mount-all env would otherwise pick its clone up.
		if !s.AutoMounts() {
			wanted, err := c.explicitlySubscribed(ctx, ns, project, shortSrc)
			if err != nil {
				return nil, nil, err
			}
			if !wanted {
				continue
			}
		}
		// Instance-pg addons clone differently (a per-env database on the
		// shared server, not a StatefulSet); addons.Add handles that when
		// UseInstanceAddon is carried through.
		instancePG := s.Spec.UseInstanceAddon != ""
		suffix := opts.NameSuffix
		if suffix == "" {
			suffix = "-" + envScope
		}
		cloneShort := shortSrc + suffix
		cloneFQN := addons.CRName(project, cloneShort)

		extraLabels := map[string]string{kube.LabelEnv: envScope}
		var extraAnnotations map[string]string
		if opts.preview() {
			if opts.PreviewPR != "" {
				extraLabels["kuso.sislelabs.com/preview-pr"] = opts.PreviewPR
			} else {
				extraLabels[kube.LabelPreviewBranch] = opts.PreviewBranch
			}
			extraLabels["kuso.sislelabs.com/preview-source"] = shortSrc
		} else {
			// Named envs record the source the same way env-group clones
			// do, so propagation pairs clone→source from the CR instead
			// of the clone's name (which a renamed source defeats).
			extraAnnotations = map[string]string{envGroupSourceAddonAnnotation: s.Name}
		}

		// Create the clone if it doesn't exist. An existing clone is reused
		// as-is and only re-seeded on an explicit Resync.
		created := false
		existing, _ := c.Kube.GetKusoAddon(ctx, ns, cloneFQN)
		if existing != nil && existing.DeletionTimestamp != nil {
			// A person is waiting for a named env; a PR's preview has time.
			wait := cloneTeardownWait
			if !opts.preview() {
				wait = namedCloneTeardownWait
			}
			if existing = c.awaitCloneDeleted(ctx, ns, cloneFQN, wait); existing != nil && existing.DeletionTimestamp != nil {
				return nil, nil, fmt.Errorf("%w: the environment's previous copy of %s (%s) is still being deleted; try again in a minute",
					addons.ErrConflict, shortSrc, cloneFQN)
			}
		}
		// Only adopt a CR that was minted as THIS env's clone. A project
		// addon that merely sits at the clone's name (db-staging,
		// events-pr-2) would otherwise be mounted as the env's database and
		// have the PR's migrations run against it. Refusing keeps the
		// dispatcher's fail-closed path.
		if existing != nil && (existing.Labels[kube.LabelEnv] != envScope ||
			(opts.PreviewPR != "" && existing.Labels["kuso.sislelabs.com/preview-pr"] != opts.PreviewPR) ||
			(opts.PreviewBranch != "" && existing.Labels[kube.LabelPreviewBranch] != opts.PreviewBranch)) {
			return nil, nil, fmt.Errorf("%w: addon %s exists but is not the %s clone of %s; rename it to let the env get its own copy",
				addons.ErrConflict, cloneFQN, envScope, shortSrc)
		}
		if existing == nil {
			created = true
			cloneTLS := s.Spec.TLS
			if s.Spec.UseInstanceAddon != "" {
				// Inert on an instance tenant, and Add now refuses it there;
				// a source that predates that check must still clone.
				cloneTLS = ""
			}
			if err := c.addClone(ctx, project, opts.preview(), addons.CreateAddonRequest{
				Name:    cloneShort,
				Kind:    s.Spec.Kind,
				Version: s.Spec.Version,
				Size:    s.Spec.Size,
				// Don't carry HA — per-env clones stay single-replica
				// regardless of the source's HA setting.
				HA:               false,
				StorageSize:      s.Spec.StorageSize,
				Database:         s.Spec.Database,
				Variant:          s.Spec.Variant,
				UseInstanceAddon: s.Spec.UseInstanceAddon,
				// Carry TLS: a tls=require source must clone into a
				// tls=require preview DB, or the clone's conn secret
				// regresses to sslmode=disable and apps that mandate
				// encrypted DB connections in production crashloop in
				// previews (previews inherit ENVIRONMENT via shared
				// secrets).
				TLS: cloneTLS,
				// The source's role decides what its dump needs to replay: a
				// legacy source whose conn user is a superuser clones as one.
				CloneAppRole: s.Spec.AppRole || s.Spec.HA,
				// The native chart always emits POOLER_URL (empty when off),
				// and the clone's conn replaces the source's, so a dropped
				// pooler hands the app POOLER_URL="".
				Pooler:           addons.CopyPooler(s.Spec, cloneTLS, clonePooler(s.Spec.Pooler)),
				Placement:        clonePlacement(s.Spec.Placement),
				ExtraLabels:      extraLabels,
				ExtraAnnotations: extraAnnotations,
			}); err != nil {
				c.Logger.Warn("env addon clone create", "addon", cloneShort, "scope", envScope, "err", err)
				return nil, nil, fmt.Errorf("provision %s for env %s: %w", cloneShort, envScope, err)
			}
			c.Logger.Info("env addon provisioned", "source", shortSrc, "clone", cloneShort, "scope", envScope)
		}
		connSecrets = append(connSecrets, addons.ConnSecretName(cloneFQN))
		// Record the true pair while we still hold the source addon.
		cloneByOrigin[addons.ConnSecretName(addons.CRName(project, s.Name))] = addons.ConnSecretName(cloneFQN)

		if opts.preview() && (s.Spec.Kind == "mysql" || s.Spec.Kind == "mongodb") {
			// Never seeded, so migrations are all that fills it.
			c.startMigrateOnNewImage(ns, project, envScope, cloneFQN)
		}
		// Seed only postgres clones, and only when SeedAll is set (preview).
		// Named envs default to an empty DB.
		if s.Spec.Kind != "postgres" || !opts.SeedAll {
			continue
		}
		if !created && !opts.Resync {
			// Previews: the poller skips release Jobs for preview envs (the
			// seed path owns them), so with no re-seed the push's new image
			// still needs its migration run against the kept clone.
			if opts.preview() {
				c.startMigrateOnNewImage(ns, project, envScope, cloneFQN)
			}
			continue
		}
		seedSrcFQN := addons.CRName(project, s.Name)
		if opts.SeedFromScope != "" && opts.SeedFromScope != "production" {
			src := seedSourceForScope(sources, project, s, opts.SeedFromScope)
			if src == "" {
				c.Logger.Warn("env addon seed: no clone of source in seed-from env; leaving clone empty",
					"source", shortSrc, "seedFrom", opts.SeedFromScope, "clone", cloneShort)
				c.markSeedFailed(ctx, ns, cloneFQN, fmt.Sprintf("%s has no copy of %s to seed from, so %s starts empty", opts.SeedFromScope, shortSrc, cloneShort))
				if opts.preview() {
					c.startMigrateOnNewImage(ns, project, envScope, cloneFQN)
				}
				continue
			}
			seedSrcFQN = src
		} else if opts.preview() {
			// A preview never gets a dump of production (ISO-4); without a
			// seed-from env it starts empty and only runs its migrations.
			c.startMigrateOnNewImage(ns, project, envScope, cloneFQN)
			continue
		}
		// Dedupe: EnsureEnvAddons runs once per service, so several services
		// sharing this DB addon would each spawn a seed+migrate for the same
		// clone. Only the first in-flight spawn proceeds; the conn secret is
		// still returned above, so the env mounts the clone regardless.
		seedCtx, cancel := context.WithTimeout(c.BaseCtx, seedBudget)
		seedCtx, release, ok := c.holdClone(seedCtx, ns, cloneFQN)
		if !ok {
			cancel()
			continue
		}
		// Durable in-flight marker, stamped BEFORE the async work starts.
		// The seed runs in a plain goroutine; if the server restarts
		// between here and seed completion, this annotation is the only
		// evidence a seed is still owed. ResumePendingSeeds sweeps for it
		// on leader acquisition and re-kicks the seed; seedAsync clears it
		// once the seed lands.
		c.markSeedPending(ctx, ns, cloneFQN, seedSrcFQN)
		go func(src, clone string, isInstancePG bool) {
			defer cancel()
			defer release()
			c.seedAsync(seedCtx, ns, project, src, clone, isInstancePG, envScope)
		}(seedSrcFQN, cloneFQN, instancePG)
	}
	return connSecrets, cloneByOrigin, nil
}

// cloneTeardownWait bounds how long a reopened PR waits for the work on its
// previous clone of the same name to end.
const cloneTeardownWait = 90 * time.Second

// namedCloneTeardownWait is cloneTeardownWait for a recreated named env.
const namedCloneTeardownWait = 20 * time.Second

// awaitCloneDeleted returns nil once the old env's clone is gone, else what
// is still there.
func (c *Cloner) awaitCloneDeleted(ctx context.Context, ns, cloneFQN string, wait time.Duration) *kube.KusoAddon {
	deadline := time.Now().Add(wait)
	for {
		a, err := c.Kube.GetKusoAddon(ctx, ns, cloneFQN)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if (err == nil && a.DeletionTimestamp == nil) || time.Now().After(deadline) || ctx.Err() != nil {
			return a
		}
		select {
		case <-ctx.Done():
		case <-time.After(cloneGonePoll):
		}
	}
}

func (c *Cloner) addClone(ctx context.Context, project string, wait bool, req addons.CreateAddonRequest) error {
	deadline := time.Now().Add(cloneTeardownWait)
	for {
		_, err := c.Addons.Add(ctx, project, req)
		if !wait || !errors.Is(err, addonop.ErrBusy) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(cloneGonePoll):
		}
	}
}

// seedSourceForScope returns the FQN of the env-scoped clone of source that
// belongs to env scope, or "" when that env has no clone of it. Pairing is by
// the clone's recorded source (annotation for named envs, preview-source label
// for previews), with the deterministic clone name as a legacy fallback.
func seedSourceForScope(all []kube.KusoAddon, project string, source *kube.KusoAddon, scope string) string {
	shortSrc := addons.ShortName(project, source.Name)
	byName := addons.CRName(project, shortSrc+"-"+scope)
	fallback := ""
	for i := range all {
		a := &all[i]
		if a.Labels[kube.LabelEnv] != scope || a.Spec.Kind != source.Spec.Kind {
			continue
		}
		if a.Annotations[envGroupSourceAddonAnnotation] == source.Name ||
			a.Labels["kuso.sislelabs.com/preview-source"] == shortSrc {
			return a.Name
		}
		if a.Name == byName {
			fallback = a.Name
		}
	}
	return fallback
}

// envGroupSourceAddonAnnotation records a named-env clone's source addon
// (FQN). Shared with env-group clones; read by projects.envCloneConnByOrigin
// and addons.cloneSourceConnFor.
const envGroupSourceAddonAnnotation = "kuso.sislelabs.com/env-group-source-addon"

// previewPRLabel is the ownership label EnsureEnvAddons stamps on a
// per-PR postgres clone (value = the PR number). It's the authoritative
// signal that an addon is a preview clone for a given PR — the name
// suffix alone is NOT, because a real project addon can legitimately be
// named "events-pr-2".
const previewPRLabel = "kuso.sislelabs.com/preview-pr"

// seedPendingAnnotation is the durable "a seed is owed" marker on a clone
// addon CR. Value = the SOURCE addon's FQN (the one input to seedAsync
// that can't be re-derived from the clone CR itself; project/env-scope/
// instance-pg all can). Stamped by EnsureEnvAddons BEFORE the async seed
// goroutine starts, cleared by seedAsync after the seed lands. A server
// restart mid-seed leaves it behind, and ResumePendingSeeds re-kicks any
// clone still carrying it.
const seedPendingAnnotation = kube.AnnSeedPending

// seededAtAnnotation records (RFC3339) that the owed seed's Job completed.
// The resume sweep reads it instead of the seed Job, which is TTL-reaped
// an hour after it finishes: once the Job was gone, a restart re-seeded
// with `pg_dump --clean` and wiped whatever reviewers had done in the
// preview DB. Cleared by markSeedPending when a new seed is owed.
const seededAtAnnotation = kube.AnnSeededAt

// Seed timing. A seed's wall time scales with the source DB, and a fresh
// clone can wait minutes on PVC provisioning or an image pull, so the old
// 5-minute waits abandoned real seeds (preview booted empty or unmigrated).
const (
	seedBudget        = 2 * time.Hour    // whole seed+migrate goroutine
	cloneReadyBudget  = 30 * time.Minute // clone StatefulSet + conn Secret
	seedJobWaitBudget = 90 * time.Minute // pg_dump | psql Job
)

// markSeedPending stamps the durable in-flight seed marker. Best-effort:
// a failed stamp only costs the restart-resume guarantee for this one
// seed attempt, so it must not block the seed itself.
func (c *Cloner) markSeedPending(ctx context.Context, ns, cloneFQN, sourceFQN string) {
	if _, err := c.Kube.UpdateKusoAddonWithRetry(ctx, ns, cloneFQN, func(a *kube.KusoAddon) error {
		if a.Annotations == nil {
			a.Annotations = map[string]string{}
		}
		a.Annotations[seedPendingAnnotation] = sourceFQN
		delete(a.Annotations, seededAtAnnotation)
		delete(a.Annotations, kube.AnnSeedFailed)
		return nil
	}); err != nil {
		c.Logger.Warn("seed-pending mark failed; a restart during this seed will not auto-resume",
			"clone", cloneFQN, "ns", ns, "err", err)
	}
}

// clearSeedPending removes the marker once a seed has completed. NotFound
// is fine — the clone may have been torn down (PR closed) mid-seed.
func (c *Cloner) clearSeedPending(ctx context.Context, ns, cloneFQN string) {
	if _, err := c.Kube.UpdateKusoAddonWithRetry(ctx, ns, cloneFQN, func(a *kube.KusoAddon) error {
		delete(a.Annotations, seedPendingAnnotation)
		return nil
	}); err != nil && !apierrors.IsNotFound(err) {
		c.Logger.Warn("seed-pending clear failed; boot resume will re-check this clone",
			"clone", cloneFQN, "ns", ns, "err", err)
	}
}

// markSeeded stamps seededAtAnnotation. Best-effort: without it a restart
// falls back to the seed Job's status, as before.
func (c *Cloner) markSeeded(ctx context.Context, ns, cloneFQN string) {
	if _, err := c.Kube.UpdateKusoAddonWithRetry(ctx, ns, cloneFQN, func(a *kube.KusoAddon) error {
		if a.Annotations == nil {
			a.Annotations = map[string]string{}
		}
		a.Annotations[seededAtAnnotation] = time.Now().UTC().Format(time.RFC3339)
		delete(a.Annotations, kube.AnnSeedFailed)
		return nil
	}); err != nil && !apierrors.IsNotFound(err) {
		c.Logger.Warn("seeded-at mark failed", "clone", cloneFQN, "ns", ns, "err", err)
	}
}

// markSeedFailed records why the seed failed, for `kuso environment get`
// and needs. A seed cut short by the server shutting down is no failure:
// the resume sweep takes it up.
func (c *Cloner) markSeedFailed(ctx context.Context, ns, cloneFQN, reason string) {
	if ctx.Err() != nil {
		return
	}
	if len(reason) > 300 {
		reason = reason[:300]
	}
	if _, err := c.Kube.UpdateKusoAddonWithRetry(ctx, ns, cloneFQN, func(a *kube.KusoAddon) error {
		if a.Annotations == nil {
			a.Annotations = map[string]string{}
		}
		a.Annotations[kube.AnnSeedFailed] = reason
		return nil
	}); err != nil && !apierrors.IsNotFound(err) {
		c.Logger.Warn("seed-failed mark failed", "clone", cloneFQN, "ns", ns, "err", err)
	}
}

// ResumePendingSeeds is the boot-time (leader-acquisition-time) resume
// sweep for interrupted clone seeds. seedAsync runs in a plain goroutine
// with in-memory state only; if the server restarts between clone-addon
// creation and seed completion, the half-seeded clone used to stay empty
// until the next PR resync event. This sweep discovers every clone still
// carrying the seed-pending annotation and re-kicks seedAsync for it.
//
// Idempotent: a clone whose latest seed Job already succeeded (crash
// landed between Job completion and marker clear) is NOT re-seeded —
// re-running pg_dump --clean would wipe post-seed release-hook
// migrations — its stale marker is just cleared. Returns the clone FQNs
// whose seeds were re-kicked (used by tests; callers may ignore it).
func (c *Cloner) ResumePendingSeeds(ctx context.Context) []string {
	return c.resumeSeeds(ctx, func(*kube.KusoAddon) bool { return true })
}

// RunSeedResume is ResumePendingSeeds, then a watch for seeds whose server
// died or shut down without this one changing hands: seeds run on whichever
// replica took the request. One that failed is not retried here. Leader only.
func (c *Cloner) RunSeedResume(ctx context.Context) {
	c.ResumePendingSeeds(ctx)
	t := time.NewTicker(seedResumeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.resumeAbandonedSeeds(ctx)
		}
	}
}

const seedResumeEvery = time.Minute

func (c *Cloner) resumeAbandonedSeeds(ctx context.Context) []string {
	if c == nil || c.Kube == nil || c.Kube.Clientset == nil {
		return nil
	}
	return c.resumeSeeds(ctx, func(a *kube.KusoAddon) bool {
		abandoned, err := addonop.For(c.Kube).Abandoned(ctx, a.Namespace, a.Name, addonop.Restore)
		if err != nil {
			c.Logger.Warn("seed resume", "clone", a.Name, "err", err)
		}
		return abandoned
	})
}

func (c *Cloner) resumeSeeds(ctx context.Context, due func(*kube.KusoAddon) bool) []string {
	if c == nil || c.Kube == nil || c.Kube.Dynamic == nil || c.Addons == nil {
		return nil
	}
	// Cluster-wide list: clones live in each project's namespace
	// (KusoProject.spec.namespace), not only the home namespace. Routed
	// through the cached typed-list helper — the addon informer is
	// cluster-wide (the shared factory watches all namespaces), so a
	// warm cache serves this from memory instead of a cluster-wide
	// apiserver LIST on every leader acquisition.
	addons, err := c.Kube.ListKusoAddons(ctx, metav1.NamespaceAll)
	if err != nil {
		c.Logger.Warn("seed resume: list addons", "err", err)
		return nil
	}
	var resumed []string
	for i := range addons {
		a := addons[i]
		sourceFQN := a.Annotations[seedPendingAnnotation]
		if sourceFQN == "" || a.DeletionTimestamp != nil || !due(&a) {
			continue
		}
		ns := a.Namespace
		project := a.Labels[kube.LabelProject]
		envScope := a.Labels[kube.LabelEnv]
		if project == "" || envScope == "" {
			c.Logger.Warn("seed resume: pending clone missing project/env label; skipping",
				"clone", a.Name, "ns", ns)
			continue
		}
		cloneFQN := a.Name
		// Completion check: the seed landed (recorded on the clone, or its
		// Job is still around and succeeded), but the post-seed migration
		// may not have run — the marker is cleared only after it. Run the
		// migration, never the seed: re-seeding would wipe the preview DB.
		if a.Annotations[seededAtAnnotation] != "" || c.latestSeedJobSucceeded(ctx, ns, project, cloneFQN) {
			if a.Annotations[seededAtAnnotation] == "" {
				c.markSeeded(ctx, ns, cloneFQN)
			}
			migCtx, cancel := context.WithTimeout(c.BaseCtx, seedBudget)
			migCtx, release, ok := c.holdClone(migCtx, ns, cloneFQN)
			if !ok {
				cancel()
				continue
			}
			go func(ns, project, clone, scope string) {
				defer cancel()
				defer release()
				c.migrateAfterSeed(migCtx, ns, project, scope, clone, time.Now().Unix())
				if migCtx.Err() == nil {
					c.clearSeedPending(migCtx, ns, clone)
				}
			}(ns, project, cloneFQN, envScope)
			c.Logger.Info("seed resume: seed already completed; running the post-seed migration", "clone", cloneFQN)
			continue
		}
		seedCtx, cancel := context.WithTimeout(c.BaseCtx, seedBudget)
		seedCtx, release, ok := c.holdClone(seedCtx, ns, cloneFQN)
		if !ok {
			cancel()
			continue
		}
		instancePG := a.Spec.UseInstanceAddon != ""
		go func(ns, project, src, clone, scope string, ipg bool) {
			defer cancel()
			defer release()
			c.seedAsync(seedCtx, ns, project, src, clone, ipg, scope)
		}(ns, project, sourceFQN, cloneFQN, envScope, instancePG)
		resumed = append(resumed, cloneFQN)
		c.Logger.Info("seed resume: re-kicked interrupted clone seed",
			"clone", cloneFQN, "source", sourceFQN, "scope", envScope)
	}
	return resumed
}

// latestSeedJobSucceeded reports whether the most recent preview-seed Job
// for this clone finished successfully. False on any doubt (no typed
// client, list error, no Jobs, latest not succeeded) — the caller then
// re-seeds, which is the safe default for an incomplete clone.
func (c *Cloner) latestSeedJobSucceeded(ctx context.Context, ns, project, cloneFQN string) bool {
	if c.Kube.Clientset == nil {
		return false
	}
	jobs, err := c.Kube.Clientset.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("kuso.sislelabs.com/role=preview-seed,kuso.sislelabs.com/clone-addon=%s", addons.ShortName(project, cloneFQN)),
	})
	if err != nil || len(jobs.Items) == 0 {
		return false
	}
	latest := jobs.Items[0]
	for i := range jobs.Items {
		if jobs.Items[i].CreationTimestamp.After(latest.CreationTimestamp.Time) {
			latest = jobs.Items[i]
		}
	}
	return latest.Status.Succeeded > 0
}

// isPRClone reports whether addon a is a preview clone belonging to the
// PR identified by prLabel (the decimal PR number) / suffix ("-pr-<N>").
//
// Label-first: an addon carrying preview-pr=<N> is unambiguously this
// PR's clone. The name-suffix path is a legacy fallback for clones minted
// before the preview-pr label existed — but it's gated on the addon ALSO
// carrying the generic env label (kuso.sislelabs.com/env), so a real
// project addon that merely happens to be named "<x>-pr-<N>" (and has no
// preview/env labels at all) is never swept.
func isPRClone(a *kube.KusoAddon, prLabel, suffix string) bool {
	if a.Labels[previewPRLabel] == prLabel {
		return true
	}
	// Legacy fallback: pre-label clones. Require the generic env label so
	// we don't delete a non-preview addon that shares the -pr-N name shape.
	if a.Labels[kube.LabelEnv] != "" && strings.HasSuffix(a.Name, suffix) {
		return true
	}
	return false
}

// DeletePRAddons removes the addon clones this project minted for PR
// <N>. Selection is by the kuso.sislelabs.com/preview-pr ownership label
// (with a legacy name-suffix fallback gated on the env label) — NEVER by
// the name suffix alone, or a real addon named e.g. "events-pr-2" would
// be dropped when PR #2 closes. Helm-operator's uninstall finalizer drops
// the StatefulSet + PVCs.
//
// closed is asked before each clone: one delete can take seconds, and a PR
// reopened meanwhile has adopted the clones that are left.
func (c *Cloner) DeletePRAddons(ctx context.Context, project string, prNumber int, closed func(context.Context) bool) error {
	if c == nil || c.Addons == nil {
		return nil
	}
	suffix := fmt.Sprintf("-pr-%d", prNumber)
	prLabel := fmt.Sprintf("%d", prNumber)
	all, err := c.Addons.List(ctx, project)
	if err != nil {
		return fmt.Errorf("list addons: %w", err)
	}
	var firstErr error
	for i := range all {
		a := &all[i]
		short := addons.ShortName(project, a.Name)
		if !isPRClone(a, prLabel, suffix) {
			continue
		}
		if closed != nil && !closed(ctx) {
			c.Logger.Info("PR reopened during its teardown: remaining clones kept", "project", project, "pr", prNumber, "addon", short)
			return firstErr
		}
		cloneFQN := a.Name
		if err := c.Addons.Delete(ctx, project, short); err != nil {
			c.Logger.Warn("preview db clone delete", "addon", short, "err", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		// Reclaim the clone's StatefulSet VCT PVC. helm uninstall does NOT
		// delete it (VCT PVCs are never helm-owned, and carry
		// resource-policy=keep semantics), so without this every closed PR
		// leaks its clone volume — and because clone names are
		// deterministic (<base>-pr-N), the NEXT PR #N in the same repo
		// mounts the previous PR's database. The VCT PVC is named
		// data-<cloneFQN>-<ordinal>; a single-pod clone has ordinal 0, but
		// list-and-match the prefix to be robust. (HIGH-6a)
		c.reclaimClonePVCs(ctx, project, cloneFQN)
		c.Logger.Info("preview db clone deleted", "addon", short)
	}
	return firstErr
}

// reclaimClonePVCs force-deletes the StatefulSet VCT PVCs for a deleted
// preview clone. Best-effort: a still-mounted PVC gets a deletionTimestamp
// and GCs once the StatefulSet is gone.
func (c *Cloner) reclaimClonePVCs(ctx context.Context, project, cloneFQN string) {
	if c.Kube == nil || c.Kube.Clientset == nil {
		return
	}
	ns := c.namespaceFor(ctx, project)
	prefix := "data-" + cloneFQN + "-"
	pvcs, err := c.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		c.Logger.Warn("preview clone pvc reclaim: list", "clone", cloneFQN, "err", err)
		return
	}
	for i := range pvcs.Items {
		name := pvcs.Items[i].Name
		// Exact VCT match: "data-<cloneFQN>-<ordinal>". Guard against a
		// prefix collision with a longer clone name by requiring the tail
		// after the prefix to be all digits.
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if ord := name[len(prefix):]; ord == "" || strings.ContainsFunc(ord, func(r rune) bool { return r < '0' || r > '9' }) {
			continue
		}
		if derr := c.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Delete(ctx, name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
			c.Logger.Warn("preview clone pvc reclaim: delete", "pvc", name, "err", derr)
		}
	}
}

// seedAsync waits for the clone's StatefulSet to be ready, then
// spawns a Job that pg_dumps from the source into the clone. Best-
// effort: failures are logged; the preview env still boots, just
// with an empty DB.
func (c *Cloner) seedAsync(ctx context.Context, ns, project, sourceFQN, cloneFQN string, instancePG bool, envScope string) {
	deadline := time.Now().Add(cloneReadyBudget)
	for time.Now().Before(deadline) {
		if c.cloneReady(ctx, ns, cloneFQN, instancePG) {
			break
		}
		// Honor cancellation (graceful shutdown / 30-min seedCtx timeout)
		// instead of blocking a bare 5s Sleep past a cancelled ctx.
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
	if !c.cloneReady(ctx, ns, cloneFQN, instancePG) {
		c.Logger.Warn("preview db clone never reached ready", "clone", cloneFQN)
		c.markSeedFailed(ctx, ns, cloneFQN, "the database copy never started within "+cloneReadyBudget.String())
		return
	}
	// Instance-pg clones provision their DB + role synchronously in
	// addons.Add (against the shared server's admin DSN), so the conn
	// secret's password is already correct — there's no StatefulSet pod
	// with a local trust socket to RepairPassword against. Skip the
	// repair step (which targets native-addon pods) for them.
	if instancePG {
		if err := c.seedAndMigrate(ctx, ns, project, sourceFQN, cloneFQN, envScope); err != nil {
			c.Logger.Warn("preview db seed job (instance-pg)", "clone", cloneFQN, "err", err)
			c.markSeedFailed(ctx, ns, cloneFQN, err.Error())
			return
		}
		c.clearSeedPending(ctx, ns, cloneFQN)
		c.Logger.Info("preview db clone seeded (instance-pg)", "clone", cloneFQN)
		return
	}
	// Align the clone role's password to its conn secret before seeding.
	// The kusoaddon chart can leave the conn-secret POSTGRES_PASSWORD out
	// of sync with the password the role actually has (the same drift
	// `kuso project addon repair-password` recovers from) — the clone is
	// especially exposed because it's created + reconciled in rapid
	// succession by this background goroutine. On drift, the seed Job's
	// destination psql SASL-fails AND every preview pod that reads the
	// conn secret can't reach its DB ("password authentication failed for
	// user kuso"). RepairPassword runs ALTER USER over the local trust
	// socket; idempotent when already aligned. Non-fatal — if no drift
	// occurred the seed + pods work regardless.
	cloneShort := addons.ShortName(project, cloneFQN)
	if err := c.Addons.RepairPassword(ctx, project, cloneShort); err != nil {
		c.Logger.Warn("preview db clone repair-password", "clone", cloneFQN, "err", err)
	}
	if err := c.seedAndMigrate(ctx, ns, project, sourceFQN, cloneFQN, envScope); err != nil {
		c.Logger.Warn("preview db seed job", "clone", cloneFQN, "err", err)
		c.markSeedFailed(ctx, ns, cloneFQN, err.Error())
		return
	}
	c.clearSeedPending(ctx, ns, cloneFQN)
	c.Logger.Info("preview db clone seeded", "clone", cloneFQN)
}

func (c *Cloner) cloneReady(ctx context.Context, ns, cloneFQN string, instancePG bool) bool {
	return CloneReady(ctx, c.Kube, ns, cloneFQN, instancePG)
}

// CloneReady reports whether a postgres clone can be seeded: its conn
// Secret exists and, unless it lives on the shared instance server, its
// StatefulSet has a ready pod.
func CloneReady(ctx context.Context, k *kube.Client, ns, cloneFQN string, instancePG bool) bool {
	// The conn-secret "<release>-conn" must exist either way — that's
	// what the seed Job + preview pods read.
	connName := addons.ConnSecretName(cloneFQN)
	if _, err := k.Clientset.CoreV1().Secrets(ns).Get(ctx, connName, metav1.GetOptions{}); err != nil {
		return false
	}
	// Instance-pg clones have NO StatefulSet — the DB lives on the
	// shared server, provisioned synchronously by addons.Add. The conn
	// secret existing is sufficient readiness.
	if instancePG {
		return true
	}
	// Native clones: the kusoaddon chart names the StatefulSet
	// "<release>"; wait for a ready replica before pg_dump | psql.
	ss, err := k.Clientset.AppsV1().StatefulSets(ns).Get(ctx, cloneFQN, metav1.GetOptions{})
	if err != nil {
		return false
	}
	return ss.Status.ReadyReplicas >= 1
}

// runSeedJob creates the seed Job and returns its name + the per-run nonce
// (the same nonce keys the post-seed migrate Job, so a re-seed → re-migrate).
// jobName is "" when the create was a no-op dedupe (Job already in flight).
// A seed Job a previous process left running is adopted: a second
// `pg_dump --clean | psql` into the same database breaks both.
func (c *Cloner) runSeedJob(ctx context.Context, ns, project, sourceFQN, cloneFQN string) (jobName string, nonce int64, err error) {
	// Own the Job by the clone addon CR so kube-GC cascades the delete
	// when DeletePRAddons drops the clone on PR-close (mirrors how
	// addons.Add owns each addon by its KusoProject). Best-effort: if the
	// clone CR lookup fails we still create the Job (the TTL inside
	// buildSeedJob is the fallback reaper), we just lose the cascade.
	var ownerUID types.UID
	if clone, err := c.Kube.GetKusoAddon(ctx, ns, cloneFQN); err == nil && clone != nil {
		ownerUID = clone.UID
	}

	nonce = time.Now().Unix()
	running, err := c.runningJobName(ctx, ns, map[string]string{
		"kuso.sislelabs.com/role":        "preview-seed",
		"kuso.sislelabs.com/clone-addon": addons.ShortName(project, cloneFQN),
	})
	if err != nil {
		return "", nonce, err
	}
	if running != "" {
		c.Logger.Info("preview db seed already running; waiting for it", "clone", cloneFQN, "job", running)
		return running, nonce, nil
	}
	job := buildSeedJob(ns, project, sourceFQN, cloneFQN, ownerUID, nonce)
	if _, err := c.Kube.Clientset.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return "", nonce, nil // re-running for the same PR; previous Job
			// either succeeded or is still in flight.
		}
		return "", nonce, fmt.Errorf("create seed job: %w", err)
	}
	return job.Name, nonce, nil
}

// seedAndMigrate runs the seed Job, waits for it to complete, then runs the
// post-seed migration against the clone for every preview env that uses it.
// The migrate is strictly ordered after the seed by construction — this is the
// fix for the close→reopen bug where a re-seed dropped a migration that a
// build-promote-time release had applied earlier. prNumber drives the env
// lookup; project/clone identify the DB.
func (c *Cloner) seedAndMigrate(ctx context.Context, ns, project, sourceFQN, cloneFQN string, envScope string) error {
	jobName, nonce, err := c.runSeedJob(ctx, ns, project, sourceFQN, cloneFQN)
	if err != nil {
		return err
	}
	// Wait for the seed to actually finish before migrating — the seed's
	// `pg_dump --clean` drops+recreates tables, so a migration that ran
	// before/during the seed would be wiped. When jobName is "" the create
	// deduped (a seed for this PR is already in flight); wait on the latest
	// seed Job for this clone instead.
	waitName := jobName
	if waitName == "" {
		waitName = c.latestSeedJobName(ctx, ns, project, cloneFQN)
	}
	if waitName != "" {
		if werr := c.waitForJobComplete(ctx, ns, waitName, seedJobWaitBudget); werr != nil {
			// Surface the failure (skipping the migrate) so seedAsync does
			// NOT clear the seed-pending marker — the boot-time resume sweep
			// then re-checks this clone instead of treating it as seeded.
			return fmt.Errorf("seed job %s did not complete (migrate skipped): %w", waitName, werr)
		}
		c.markSeeded(ctx, ns, cloneFQN)
	}
	c.migrateAfterSeed(ctx, ns, project, envScope, cloneFQN, nonce)
	return nil
}

// latestSeedJobName returns the most-recently-created preview-seed Job name for
// this clone, or "" if none. Used when runSeedJob deduped against an in-flight
// seed and we still need something to wait on.
func (c *Cloner) latestSeedJobName(ctx context.Context, ns, project, cloneFQN string) string {
	jobs, err := c.Kube.Clientset.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("kuso.sislelabs.com/role=preview-seed,kuso.sislelabs.com/clone-addon=%s", addons.ShortName(project, cloneFQN)),
	})
	if err != nil || len(jobs.Items) == 0 {
		return ""
	}
	latest := jobs.Items[0]
	for i := range jobs.Items {
		if jobs.Items[i].CreationTimestamp.After(latest.CreationTimestamp.Time) {
			latest = jobs.Items[i]
		}
	}
	return latest.Name
}

// seedScript runs in the seed Job. See buildSeedJob for its env.
var seedScript = `
# pipefail: without it the pipeline below takes psql's status, so a dump
# cut off mid-stream left a partially seeded clone marked as seeded.
set -eo pipefail
` + backup.PGCopyShell + `PGPASSWORD="${SRC_PASSWORD}" "${PG_DUMP}" --no-owner --no-acl --clean --if-exists \
  -h "${SRC_HOST}" -U "${SRC_USER}" "${SRC_DB}" \
  | strip_exts \
  | PGPASSWORD="${DST_PASSWORD}" "${PSQL}" -v ON_ERROR_STOP=1 \
  -h "${DST_HOST}" -U "${DST_USER}" "${DST_DB}"
echo "==> done"
`

// SeedJob is buildSeedJob for other packages: the Job that copies the
// source postgres addon's data into clone (both CR names).
func SeedJob(ns, project, sourceFQN, cloneFQN string, ownerUID types.UID, nonce int64) *batchv1.Job {
	return buildSeedJob(ns, project, sourceFQN, cloneFQN, ownerUID, nonce)
}

// buildSeedJob renders the pg_dump|psql seed Job that clones a source
// postgres addon into a per-PR clone. Pure (no I/O) so the env-var
// sourcing, owner cascade, and TTL stay unit-testable — these are
// exactly the fields that broke (the "-postgresql" host suffix +
// hardcoded "kuso" DB caused every seed to fail DNS resolution, and a
// missing owner/TTL orphaned 27 Failed Jobs). ownerUID empty → no
// owner ref (cascade lost, TTL still reaps). nowUnix makes the Job
// name deterministic in tests.
func buildSeedJob(ns, project, sourceFQN, cloneFQN string, ownerUID types.UID, nowUnix int64) *batchv1.Job {
	jobName := uniqueJobName(fmt.Sprintf("%s-seed-from-%s", cloneFQN, addons.ShortName(project, sourceFQN)), nowUnix)
	one := int32(1)
	// A couple of retries: the script now waits (pg_isready) for both
	// DBs before dumping, so it shouldn't fail transiently — but if it
	// somehow does, retry rather than leaving an empty preview DB on a
	// one-off blip. The TTL below still reaps the Job either way.
	backoff := int32(2)
	// TTL-reap the Job (and its pod) 1h after it finishes — success or
	// failure. Without this a Failed seed Job sits forever; we saw 27
	// orphaned Failed Jobs accumulate across a PR's resyncs because
	// nothing GC'd them. The ownerReference below cascades the delete on
	// PR-close; this TTL handles the stale-resync case while the PR is
	// still open.
	ttl := int32(3600)
	// A pod stuck pending would otherwise be adopted by every later seed
	// attempt; nobody waits longer than this anyway.
	deadline := int64(seedJobWaitBudget / time.Second)

	var owners []metav1.OwnerReference
	if ownerUID != "" {
		// BlockOwnerDeletion / Controller=false for the same reasons as
		// addons.Add: don't deadlock the clone addon's helm-uninstall
		// finalizer behind Job GC, and let helm-operator stay the
		// reconcile controller.
		blockFalse := false
		controllerFalse := false
		owners = append(owners, metav1.OwnerReference{
			APIVersion:         "application.kuso.sislelabs.com/v1alpha1",
			Kind:               "KusoAddon",
			Name:               cloneFQN,
			UID:                ownerUID,
			BlockOwnerDeletion: &blockFalse,
			Controller:         &controllerFalse,
		})
	}

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:            jobName,
			Namespace:       ns,
			OwnerReferences: owners,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by":    "kuso-server",
				"kuso.sislelabs.com/role":         "preview-seed",
				"kuso.sislelabs.com/project":      project,
				"kuso.sislelabs.com/source-addon": addons.ShortName(project, sourceFQN),
				"kuso.sislelabs.com/clone-addon":  addons.ShortName(project, cloneFQN),
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			Completions:             &one,
			Parallelism:             &one,
			TTLSecondsAfterFinished: &ttl,
			ActiveDeadlineSeconds:   &deadline,
			Template: corev1.PodTemplateSpec{
				// The project netpols select pods by the project label;
				// without it the seed pod can't reach either Postgres.
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"kuso.sislelabs.com/role":    "preview-seed",
						"kuso.sislelabs.com/project": project,
					},
				},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptrBool(false),
					EnableServiceLinks:           ptrBool(false),
					SecurityContext: &corev1.PodSecurityContext{
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:            "seed",
						Image:           backup.Image(),
						ImagePullPolicy: backup.ImagePullPolicy(backup.Image()),
						Command:         []string{"sh", "-c"},
						// pg_dump from the source piped through psql
						// into the clone. --no-owner avoids role
						// mismatches; --clean ensures we don't error
						// on existing schemas in case the clone
						// helm-template happened to seed default
						// tables.
						Args: []string{seedScript},
						// Source HOST/USER/DB from each addon's -conn Secret
						// rather than constructing them. The Service name is
						// just the addon CR name (HA writes "<name>-rw" into
						// POSTGRES_HOST), and the DB name falls back to the
						// project name — NOT a literal "kuso". The old
						// "<name>-postgresql" host + hardcoded "kuso" DB was
						// the same bug the backup CronJob already fixed (see
						// kusoaddon/templates/backup-cronjob.yaml v0.7.x note):
						// every seed Job failed with "could not translate host
						// name ... Name does not resolve".
						Env: []corev1.EnvVar{
							envFromSecret("SRC_HOST", addons.ConnSecretName(sourceFQN), "POSTGRES_HOST"),
							envFromSecretOptional("SRC_PORT", addons.ConnSecretName(sourceFQN), "POSTGRES_PORT"),
							envFromSecret("SRC_USER", addons.ConnSecretName(sourceFQN), "POSTGRES_USER"),
							envFromSecret("SRC_DB", addons.ConnSecretName(sourceFQN), "POSTGRES_DB"),
							envFromSecret("SRC_PASSWORD", addons.ConnSecretName(sourceFQN), "POSTGRES_PASSWORD"),
							envFromSecret("DST_HOST", addons.ConnSecretName(cloneFQN), "POSTGRES_HOST"),
							envFromSecretOptional("DST_PORT", addons.ConnSecretName(cloneFQN), "POSTGRES_PORT"),
							envFromSecret("DST_USER", addons.ConnSecretName(cloneFQN), "POSTGRES_USER"),
							envFromSecret("DST_DB", addons.ConnSecretName(cloneFQN), "POSTGRES_DB"),
							envFromSecret("DST_PASSWORD", addons.ConnSecretName(cloneFQN), "POSTGRES_PASSWORD"),
							// Only appRole addons have the admin Secret.
							envFromSecretOptional("SRC_ADMIN_USER", sourceFQN+"-admin", "ADMIN_USER"),
							envFromSecretOptional("SRC_ADMIN_PASSWORD", sourceFQN+"-admin", "ADMIN_PASSWORD"),
							envFromSecretOptional("DST_ADMIN_USER", cloneFQN+"-admin", "ADMIN_USER"),
							envFromSecretOptional("DST_ADMIN_PASSWORD", cloneFQN+"-admin", "ADMIN_PASSWORD"),
						},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: ptrBool(false),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
}

func (c *Cloner) namespaceFor(ctx context.Context, project string) string {
	if c.Addons != nil && c.Addons.NSResolver != nil {
		return c.Addons.NSResolver.NamespaceFor(ctx, project)
	}
	return c.Namespace
}

// envFromSecret builds a secretKeyRef-shaped EnvVar.
func envFromSecret(name, secretName, key string) corev1.EnvVar {
	return corev1.EnvVar{
		Name: name,
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
				Key:                  key,
			},
		},
	}
}

// envFromSecretOptional is envFromSecret with Optional=true — a missing
// key leaves the env var unset (the script supplies a default) instead
// of wedging the pod in CreateContainerConfigError. Used for POSTGRES_
// PORT, which not every addon's conn secret carries.
func envFromSecretOptional(name, secretName, key string) corev1.EnvVar {
	opt := true
	e := envFromSecret(name, secretName, key)
	e.ValueFrom.SecretKeyRef.Optional = &opt
	return e
}

// clonePooler copies a source's pooler for its in-cluster clone. The clone
// is never the instance pooler nor an external backend.
func clonePooler(p *kube.KusoAddonPooler) *kube.KusoAddonPooler {
	if p == nil {
		return nil
	}
	out := *p
	out.InstancePooler = false
	out.ExternalBackend = false
	out.Host, out.Port = "", 0
	return &out
}

// explicitlySubscribed reports whether a service lists the addon in its
// subscribedAddons.
func (c *Cloner) explicitlySubscribed(ctx context.Context, ns, project, short string) (bool, error) {
	svcs, err := c.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return false, fmt.Errorf("list services: %w", err)
	}
	for i := range svcs {
		for _, sub := range svcs[i].Spec.SubscribedAddons {
			if addons.ShortName(project, sub) == short {
				return true, nil
			}
		}
	}
	return false, nil
}

func clonePlacement(p *kube.KusoPlacement) *kube.KusoPlacement {
	if p == nil {
		return nil
	}
	return &kube.KusoPlacement{Labels: maps.Clone(p.Labels), Nodes: slices.Clone(p.Nodes)}
}
