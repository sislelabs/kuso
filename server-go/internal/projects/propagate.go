// service → env propagation chokepoint.
//
// Why this file exists, separately from services_ops.go and
// projects_ops.go:
//
// The kusoenvironment helm chart reads only the env CR; the parent
// service CR is invisible to it. So every service-level edit
// (PatchService, SetEnv, AddDomain, …) has to mirror the changed
// fields onto every env CR or the change never reaches a running pod.
// That mirror logic is the single highest-leverage chokepoint in the
// codebase — a bug here silently breaks every save flow in the UI.
//
// Pulling it into its own file makes that chokepoint structurally
// visible: any change to service → env mirroring lives here, period.
// `propagateChangedToEnvs` is the single entrypoint for service-level
// field changes; `propagateBaseDomain` is the project-level analogue.
//
// The functions stay methods on *Service because they need its Kube
// client, home namespace, and the existing per-service mutex — the
// extraction is about file-level scoping, not changing the type
// hierarchy.

package projects

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/addons"
	"kuso/server/internal/builds"
	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/scaledown"
	"slices"
)

// changedFields names which fields on the parent KusoService have
// been edited in a single PatchService call. propagateChangedToEnvs
// dispatches on this so it only writes the env CRs once (instead of
// the previous O(fields × envs) updates), even when several fields
// flip together.
type changedFields struct {
	EnvVars bool
	// Image carries spec.image changes for runtime=image services, which
	// have no build pipeline to promote the tag for them. Without it a
	// redeploy was a silent no-op at the pod level.
	Image     bool
	Placement bool
	Volumes   bool
	Port      bool
	Scale     bool
	Domains   bool
	Internal  bool
	// Runtime carries spec.runtime changes (e.g. dockerfile→worker).
	// The chart renders ports + probes + Service + Ingress conditionally
	// on the env's runtime, so without this propagation a runtime flip
	// at the service level was silently dropped — the deployment kept
	// its old probe shape forever and crashlooped headless binaries.
	Runtime bool
	// PrivateEgress carries spec.privateEgress changes. The chart
	// stamps the public-egress pod label off the env CR's value, so a
	// service-level toggle that isn't propagated never reaches a pod.
	PrivateEgress bool
	// PlatformAPIEgress carries spec.platformApiEgress changes — same
	// chart-reads-env-only reasoning as PrivateEgress.
	PlatformAPIEgress bool
	// PublicEnv carries spec.publicEnv changes. There are TWO consumers
	// reading DIFFERENT CRs: builds.Create bakes the
	// __KUSO_RUNTIME_<KEY>__ sentinels from the SERVICE spec, while the
	// kusoenvironment chart substitutes them at pod start from the ENV
	// CR. A PatchService carrying only publicEnv used to set the service
	// field and stop — no changed-flag meant propagateChangedToEnvs
	// early-returned on !any(), so the unconditional env mirror below
	// never ran and the browser was served literal
	// __KUSO_RUNTIME_NEXT_PUBLIC_API_URL__ strings. `kuso apply` masked
	// it by co-setting other fields; the raw PATCH endpoint did not.
	PublicEnv bool
	// Release carries spec.release changes. The build poller reads
	// it off the env CR (which is already in its hot-path GET) when
	// deciding whether to run a release Job before promoting an image.
	Release bool
	// Snapshot carries spec.snapshotBeforeDeploy changes so the poller's
	// pre-deploy snapshot decision tracks the current service spec.
	Snapshot bool
	// Command carries spec.command changes. The chart's Deployment
	// template renders args off the env CR's command field; without
	// propagation a `kuso service set --command` change updates the
	// service spec but the running pod keeps the old argv (worker
	// services in particular fail to come up when this is missed).
	Command bool
	// Resources carries spec.resources (pod CPU/memory requests+limits)
	// changes. The env chart renders `toYaml .Values.resources`, so a
	// service-level resource change must reach the env CR to take effect.
	Resources bool
	// Stopped carries spec.stopped (hard-stop) changes. The chart pins
	// replicas:0 off the env CR's value and the activator reads it to
	// refuse waking, so a service-level toggle must reach the env CR.
	Stopped bool
	// Sleep carries spec.sleep (scale-to-zero) changes. The kusoenvironment
	// ingress template routes to the activator off the ENV CR's
	// sleep.enabled — so without propagation a sleep-enabled service's
	// ingress never points at the activator, and when it idles to 0
	// replicas the next request 503s instead of waking. Must reach the env.
	Sleep bool
	// SecurityContext carries spec.securityContext (opt-in caps +
	// allowPrivilegeEscalation) changes. The env chart renders the
	// container securityContext off the ENV CR, so a service-level
	// securityContext change must reach the env or the pod keeps the
	// hardened default (drop ALL) and never gets the requested caps.
	SecurityContext bool
	// RequestLimits covers a change on the service or on its project;
	// the env carries the two resolved into one block.
	RequestLimits bool
	// Files carries spec.files changes, and a change of a secret one is
	// mounted from: each env's copy names the Secret that holds the key.
	Files bool
	// Healthcheck carries spec.healthcheck changes. The mirror below is
	// unconditional, but a healthcheck-only PATCH still needs a flag or
	// propagateChangedToEnvs returns early and the probe never changes.
	Healthcheck bool
	// SecretsRev, when set, is stamped on every env in the same write.
	// Only a rollout batch sets it, so a batch's secret-value edits and
	// spec edits land as one env update (one rollout) instead of a
	// separate secretsRev patch. Not a bool, so any() ignores it.
	SecretsRev string
	// BranchFrom (space-separated) and BranchTo restamp the envs tracking
	// one of the old branches; envs on any other branch stay pinned.
	BranchFrom string
	BranchTo   string
}

func (c changedFields) none() bool {
	return !c.any() && c.SecretsRev == "" && c.BranchTo == ""
}

// union adds next's changes to c. Reflective for the same reason as any.
func (c changedFields) union(next changedFields) changedFields {
	dst, src := reflect.ValueOf(&c).Elem(), reflect.ValueOf(next)
	for i := 0; i < src.NumField(); i++ {
		if src.Field(i).Kind() == reflect.Bool && src.Field(i).Bool() {
			dst.Field(i).SetBool(true)
		}
	}
	if next.SecretsRev != "" {
		c.SecretsRev = next.SecretsRev
	}
	if next.BranchTo != "" {
		from := append(strings.Fields(c.BranchFrom+" "+c.BranchTo), strings.Fields(next.BranchFrom)...)
		slices.Sort(from)
		from = slices.DeleteFunc(slices.Compact(from), func(b string) bool { return b == next.BranchTo })
		c.BranchFrom, c.BranchTo = strings.Join(from, " "), next.BranchTo
	}
	return c
}

// any reports whether any field changed.
//
// Reflective rather than a hand-written boolean chain: the chain silently
// omitted each newly-added field, and a field missing from it makes
// propagateChangedToEnvs return early — so the propagation that the new
// field exists to perform never runs, with no error anywhere. That is how
// the runtime=image redeploy no-op survived. Every field of changedFields
// is a bool, so reflection over the struct cannot fall behind it.
func (c changedFields) any() bool {
	v := reflect.ValueOf(c)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).Kind() == reflect.Bool && v.Field(i).Bool() {
			return true
		}
	}
	return false
}

// sleepTuningOnly reports whether a propagation touches nothing the
// env chart renders: only sleep changed and sleep.enabled (the one sleep
// field the ingress reads) stays put.
func sleepTuningOnly(changed changedFields, envSleep *kube.KusoEnvSleep, svcSleep *kube.KusoServiceSleep) bool {
	if changed != (changedFields{Sleep: true}) {
		return false
	}
	return (envSleep != nil && envSleep.Enabled) == (svcSleep != nil && svcSleep.Enabled)
}

// followServiceImage moves the env's crons and fromService workers onto img
// once the env runs it. An env still holding img behind its release hook is
// left to the imagerelease watcher, one with another image alone.
func (s *Service) followServiceImage(ctx context.Context, ns, envName string, img *kube.KusoImage) error {
	env, err := s.Kube.GetKusoEnvironment(ctx, ns, envName)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("re-read env %s: %w", envName, err)
	}
	if img == nil || env.Spec.PendingImage != nil || !sameImage(env.Spec.Image, img) {
		return nil
	}
	return s.Promotions.FollowImage(ctx, env, *img, "")
}

// propagateChangedToEnvs is the single chokepoint that mirrors a
// post-PATCH KusoService onto every owned KusoEnvironment. Replaces
// six per-field propagators that each issued their own LIST + N
// UPDATEs; this version lists envs once and applies every changed
// field in one Update per env.
//
// Long-term fix is to teach the chart to merge both CRs; until then
// this is the single place to keep correct.
func (s *Service) propagateChangedToEnvs(ctx context.Context, ns, project, service string, svc *kube.KusoService, changed changedFields) error {
	if changed.none() {
		return nil
	}
	if b := rolloutBatchFrom(ctx); b != nil {
		b.record(changed)
		return nil
	}
	return s.propagate(ctx, ns, project, service, svc, changed, readPropagation(svc))
}

// propagate writes explicit plus whatever owed still holds, then clears the
// owed marker, or leaves one naming the envs that failed.
func (s *Service) propagate(ctx context.Context, ns, project, service string, svc *kube.KusoService, explicit changedFields, owed *pendingPropagation) error {
	changed := owed.changed().union(explicit)
	failed, err := s.writeEnvs(ctx, ns, project, service, svc, changed, explicit, owed)
	if err != nil {
		s.owePropagation(ctx, ns, svc.Name, changed, owed, failed)
		return fmt.Errorf("%w: %w", ErrPropagationPending, err)
	}
	s.clearPropagation(ctx, ns, svc.Name, owed)
	return nil
}

// writeEnvs mirrors changed onto the service's envs, or onto only. On error it returns the
// envs that still need the write, nil meaning all of them.
func (s *Service) writeEnvs(ctx context.Context, ns, project, service string, svc *kube.KusoService, changed, explicit changedFields, owed *pendingPropagation, only ...string) ([]string, error) {
	for range 5 {
		used, failed, err := s.writeEnvsPass(ctx, ns, project, service, svc, changed, explicit, owed, only)
		if err != nil || len(used) == 0 {
			return failed, err
		}
		// Another replica's save that took this one back found the envs as it
		// wanted them and wrote none, so nothing made these writes fail.
		now, err := s.liveService(ctx, ns, svc)
		if err != nil {
			return nil, err
		}
		only = nil
		for env, spec := range used {
			if !reflect.DeepEqual(spec, now.Spec) {
				only = append(only, env)
			}
		}
		if len(only) == 0 {
			return nil, nil
		}
		// The image was asked for once; a deploy to one env may be newer.
		explicit.Image = false
	}
	return nil, fmt.Errorf("%w: the service keeps changing", ErrConflict)
}

// writeEnvsPass is one pass of writeEnvs; used is the service spec each env
// was written from.
func (s *Service) writeEnvsPass(ctx context.Context, ns, project, service string, svc *kube.KusoService, changed, explicit changedFields, owed *pendingPropagation, only []string) (used map[string]kube.KusoServiceSpec, _ []string, _ error) {
	used = map[string]kube.KusoServiceSpec{}
	if changed.EnvVars && svc.Spec.SharedEnvKeys == nil {
		seeded, err := s.seedSharedEnvKeys(ctx, ns, project, svc)
		if err != nil {
			return nil, nil, fmt.Errorf("seed sharedEnvKeys: %w", err)
		}
		svc = seeded
	}
	// Live: an env created a moment ago isn't in the informer yet, and
	// nothing would bring the change to it later.
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{
		labelProject: project,
		labelService: service,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list envs for propagation: %w", err)
	}
	if explicit.none() && owed != nil {
		envs = slices.DeleteFunc(slices.Clone(envs), func(e kube.KusoEnvironment) bool { return !owed.covers(e.Name) })
	}
	if len(only) > 0 {
		envs = slices.DeleteFunc(slices.Clone(envs), func(e kube.KusoEnvironment) bool { return !slices.Contains(only, e.Name) })
	}
	// Debug: surface the count + names so we can tell from the logs
	// whether propagation actually walked both envs of a service.
	{
		names := make([]string, 0, len(envs))
		for i := range envs {
			names = append(names, envs[i].Name)
		}
		slog.InfoContext(ctx, "propagate: envs matched",
			"project", project, "service", service,
			"count", len(envs), "envs", names,
			"changed_envvars", changed.EnvVars)
	}
	// The project is read once, before the loop: calling GetKusoProject
	// per env produces N+1 apiserver GETs. Best-effort for placement: a
	// fetch error falls back to copying the raw service placement.
	// A worker's envs are born hostless; leaving worker needs the default
	// host back or the env gets no Ingress.
	var baseDomain string
	if changed.Runtime && svc.Spec.Runtime != "worker" {
		proj, perr := s.Kube.GetKusoProject(ctx, s.Namespace, project)
		if perr != nil {
			// The instance's default domain would be saved as the host.
			return nil, nil, fmt.Errorf("resolve default host: get project: %w", perr)
		}
		baseDomain = proj.Spec.BaseDomain
	}
	var projectRequestLimits *kube.KusoRequestLimits
	if changed.RequestLimits {
		proj, perr := s.Kube.GetKusoProject(ctx, s.Namespace, project)
		if perr != nil {
			// Without the project's block the env would be stamped with the
			// service's alone, silently dropping the project default.
			return nil, nil, fmt.Errorf("resolve request limits: get project: %w", perr)
		}
		projectRequestLimits = proj.Spec.RequestLimits
	}
	var placementProject *kube.KusoProject
	if changed.Placement {
		var perr error
		if placementProject, perr = s.Kube.GetKusoProject(ctx, s.Namespace, project); perr != nil {
			return nil, nil, fmt.Errorf("resolve placement: get project: %w", perr)
		}
	}
	// Collect per-env failures instead of returning on the first one.
	// A single bad env (e.g. one stuck mid-reconcile) must not block the
	// remaining envs from being updated — otherwise envs after the failed
	// one stay stale until the next save happens to walk past them.
	// Every env is attempted every pass; the aggregated error is returned
	// so PatchService can log the specific envs loudly. Returning an error
	// (rather than nil) keeps the "retry on next save" contract honest:
	// the caller can see propagation was incomplete even though the
	// service spec itself saved.
	var propagateErrs []error
	failed := []string{}
	for i := range envs {
		envName := envs[i].Name
		// RMW with retry-on-409: re-fetch the env CR, apply the
		// propagation, write. Without this the helm-operator's
		// status patches (which fire every reconcile while the env
		// is rolling) race our update — the apiserver returns 409,
		// the legacy update() path bumps RV on our STALE snapshot
		// and resends, overwriting any spec field the operator
		// touched. F-03 fixed the same class for KusoService writes;
		// the propagation loop is the last surface in this package
		// that needs RMW.
		update := s.Kube.UpdateKusoEnvironmentWithRetry
		tuningOnly := sleepTuningOnly(changed, envs[i].Spec.Sleep, svc.Spec.Sleep)
		if tuningOnly {
			update = s.Kube.UpdateKusoEnvironmentBookkeeping
		}
		// Set by claimFirstHosts below, for this env only.
		var checkedHosts map[string]bool
		mutate := func(env *kube.KusoEnvironment) error {
			// Read the service after the env: the env write fails if another
			// replica wrote the env since, so the last writer is always one
			// that saw the newest spec. Propagating the caller's snapshot
			// let an older save land over a newer one.
			svc, err := s.liveService(ctx, ns, svc)
			if err != nil {
				return err
			}
			used[env.Name] = svc.Spec
			if changed.BranchTo != "" && slices.Contains(strings.Fields(changed.BranchFrom), env.Spec.Branch) {
				env.Spec.Branch = changed.BranchTo
			}
			// publicEnv is a build-time concern (sentinel names to
			// substitute at pod start); mirror it onto the env CR on every
			// propagation pass — cheap, idempotent, and decoupled from the
			// changed-flags that gate the env-var merge below.
			env.Spec.PublicEnv = svc.Spec.PublicEnv
			if changed.SecretsRev != "" {
				env.Spec.SecretsRev = changed.SecretsRev
			}
			// The plain service-derived field groups, minus the ones this env
			// overrides. Healthcheck and securityContext mirror on every
			// pass so a probe or caps edit always reaches the chart.
			in := envSpecInputs{Changed: changed, PlacementProject: placementProject, ProjectRequestLimits: projectRequestLimits}
			if changed.Scale {
				in.SpreadPolicy = s.resolveSpreadPolicy(ctx)
			}
			env.Spec = computeEnvSpec(svc, env, in)
			if changed.Scale && envAsleep(env) && env.Spec.Kind != "preview" && !env.Spec.Overrides.HasField(OverrideScale) {
				env.Annotations[scaledown.PreSleepReplicasAnnotation] = strconv.Itoa(wakeReplicas(svc, envRestingReplicas(*env)))
			}
			if !tuningOnly {
				env.Spec.ServiceConfig = kube.ServiceConfigHash(svc.Spec)
			}
			if changed.EnvVars {
				// Per-key shared-secret subscription: when the parent
				// service has spec.sharedEnvKeys set (non-nil), expand
				// each key into a valueFrom.secretKeyRef and merge with
				// the service's explicit envVars. nil sharedEnvKeys =
				// legacy chart-blanket-mount path; we pass through
				// untouched. The env CR also mirrors the subscription
				// list so the dashboard's per-env view can read it
				// without re-resolving the service spec.
				sharedEnvKeys, subscribedAddons := envSubscriptions(svc, env)
				env.Spec.SharedEnvKeys = sharedEnvKeys
				env.Spec.SubscribedAddons = subscribedAddons
				// Rewrite service-ref literals to the env-scoped form.
				// svc.Spec.EnvVars carries production-scoped literals
				// (set by buildServiceResolver at SetEnv time); per-
				// env propagation re-targets them so a staging-scoped
				// envVar lands at <fqn>-staging.<ns>.svc.cluster.local,
				// not the production sibling (B4.1/B4.2 from v0.17.0
				// audit).
				envScope := env.Labels[labelEnv]
				if envScope == "" {
					envScope = "production"
				}
				// An env-group clone's literals already name its group's
				// siblings (buildServiceResolver), so only a non-clone
				// service's named envs need rescoping.
				svcRefScope := envScope
				if serviceGroup(svc) != "production" {
					svcRefScope = "production"
				}
				siblings, err := s.scopeSiblingEnvs(ctx, ns, project, svcRefScope)
				if err != nil {
					return err
				}
				rescopedSvcEnvVars := rescopeServiceRefLiterals(svc.Spec.EnvVars, ns, svcRefScope, siblings)
				if svcRefScope != "production" && !addons.IsPreviewEnv(env) {
					hosts, err := s.namedEnvPublicHosts(ctx, ns, project, envScope, "", "")
					if err != nil {
						return err
					}
					rescopedSvcEnvVars = rescopePublicHosts(rescopedSvcEnvVars, hosts)
				}
				merged, prunedFrom, err := s.resolveSharedEnvKeysForEnv(
					ctx, ns, project,
					sharedEnvKeys,
					rescopedSvcEnvVars,
					env.Spec.EnvVars, // preserve per-env overrides (R-bug)
					env.Spec.EnvFromSecrets,
					// Only the names the user explicitly pinned on this
					// env survive as overrides. Drifted inherited seeds
					// (not in this set) drop and re-stamp from the service
					// — the fix for the issue-board shadowing bug.
					env.Spec.EnvOverrides,
				)
				if err != nil {
					return fmt.Errorf("resolve sharedEnvKeys for env %s: %w", envName, err)
				}
				// Re-scope explicit addon secretKeyRef env-vars (e.g.
				// DATABASE_URL -> <project>-db-conn) onto THIS env's clone
				// conns. svc.Spec.EnvVars carries the PRODUCTION-scoped
				// secretKeyRef; without this, propagating any env-var change
				// rewrites a staging env's DATABASE_URL back to the production
				// conn (an explicit env entry wins over envFromSecrets on key
				// collision), silently re-pointing staging at the production
				// database. The source→clone map comes from the clone CRs'
				// recorded provenance, not their names.
				if envScope != "production" {
					clones, err := s.envCloneConnByOrigin(ctx, ns, project, envScope)
					if err != nil {
						return err
					}
					merged = rescopeAddonConnRefsByOrigin(merged, clones)
				}
				if addons.IsPreviewEnv(env) {
					merged = addons.DropPreviewSharedRefs(merged, project)
				}
				prevEnvVars := env.Spec.EnvVars
				env.Spec.EnvVars = dropUnsetVars(merged, env)
				// Filter the propagated envFromSecrets by the addon
				// subscription. nil SubscribedAddons = legacy auto-
				// mount-all (no change); non-nil = only addons in the
				// list keep their conn-secret mount.
				// Re-assert the env's OWN clones from the addon list rather than
				// trusting prunedFrom. It started from the env's current list, so
				// this path could preserve a clone but never restore one; preview
				// envs lost theirs on every propagation after the parent addon
				// changed, and mounted the production source instead.
				prunedFrom = s.ensureEnvClones(ctx, ns, project, envScope, prunedFrom, subscribedAddons, addons.IsPreviewEnv(env))
				if subscribedAddons != nil {
					projectAddons, err := s.listProjectAddonConnSecrets(ctx, project)
					if err != nil {
						return err
					}
					prunedFrom = filterEnvFromForSubscription(prunedFrom, subscribedAddons, projectAddons, project)
				}
				prunedFrom = addons.DropExcludedAddonConns(prunedFrom, env.Annotations)
				// A preview, or a named env with its own clones, must not pick
				// up a production conn it has no clone of (DATA-03/04).
				if preview := addons.IsPreviewEnv(env); preview || envScope != "production" {
					all, lerr := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
					if lerr != nil {
						return fmt.Errorf("list addons for env %s: %w", envName, lerr)
					}
					var withheld []string
					prunedFrom, withheld = addons.WithholdProductionConns(prunedFrom, env.Spec.EnvFromSecrets, all, envScope, preview, addons.OwnsAddons(env.Annotations))
					if len(withheld) > 0 {
						slog.WarnContext(ctx, "propagate: production addon conns withheld from an isolated env (no clone for it)",
							"project", project, "env", envName, "withheld", withheld)
					}
					var withheldVars []string
					env.Spec.EnvVars, withheldVars = addons.WithholdProductionConnRefs(env.Spec.EnvVars, prevEnvVars, env.Spec.EnvFromSecrets, all, envScope, preview, addons.OwnsAddons(env.Annotations))
					if len(withheldVars) > 0 {
						slog.WarnContext(ctx, "propagate: env vars referencing production addon conns withheld from an isolated env (no clone for it)",
							"project", project, "env", envName, "withheld", withheldVars)
					}
					if preview {
						prunedFrom = addons.ScrubPreviewSharedMounts(prunedFrom, project)
					} else if addons.SharedS3ReadOnly(env.Annotations) {
						swaps := addons.ReadOnlyS3Swaps(all)
						prunedFrom = addons.SwapToReadOnlyS3(prunedFrom, swaps, addons.SubscriptionAllows(subscribedAddons, project))
						env.Spec.EnvVars = rescopeAddonConnRefsByOrigin(env.Spec.EnvVars, swaps)
					}
				}
				// Env-scoped clones last — the env's own database must win the
				// last-source-wins race against a project-level addon of the same
				// kind. See kube.CloneConnsLast.
				env.Spec.EnvFromSecrets = kube.CloneConnsLast(kube.PreserveEnvFromOrder(env.Spec.EnvFromSecrets, prunedFrom), envScope, kube.ServiceSecretName(project, service))
			}
			if (changed.Files || changed.SecretsRev != "") && !env.Spec.Overrides.HasField(OverrideFiles) {
				files, err := s.envFiles(ctx, ns, project, service, svc.Spec.Files, env)
				if err != nil {
					return err
				}
				env.Spec.Files = files
			}
			// Image, for runtime=image services only. These skip the build
			// pipeline entirely (builds.Create refuses them and points the
			// user at PatchService), so without this propagation a
			// redeploy wrote the new tag to the SERVICE spec and never
			// reached any env — the pods kept running the old image and
			// the drift detector, which doesn't compare image either,
			// reported everything in sync forever.
			//
			// Mirrors the release-hook split AddService/AddEnvironment
			// already apply: when a release hook must run first, the image
			// is withheld behind pendingImage so an un-migrated image
			// never serves. The imagerelease watcher runs the hook and
			// promotes pendingImage→image.
			if changed.Image && svc.Spec.RegistryImage() && env.Annotations[kube.AnnOwnImage] == "" &&
				(explicit.Image || !imageArrived(env, svc.Spec.Image) && !kube.DeployedSince(env, owed.savedAt())) {
				hook := svc.Spec.Release
				if env.Spec.Overrides.HasField(OverrideRelease) {
					hook = env.Spec.Release
				}
				if svc.Spec.Image != nil && hook != nil && len(hook.Command) > 0 {
					kube.SetPendingImage(env, svc.Spec.Image, "", time.Now())
					// Setting the image again is how a user retries a
					// release the watcher gave up on; drop its give-up
					// marker or the same tag is skipped forever.
					delete(env.Annotations, imagerelease.AnnFailedImage)
					delete(env.Annotations, imagerelease.AnnFailedAttempts)
					delete(env.Annotations, imagerelease.AnnFailedAt)
				} else {
					if svc.Spec.Image != nil && !reflect.DeepEqual(env.Spec.Image, svc.Spec.Image) {
						kube.StampPromotedAt(env, time.Now())
						env.Spec.WaitScript = kube.CurrentWaitScript
					}
					env.Spec.Image = svc.Spec.Image
					kube.ClearPendingImage(env)
				}
			}
			if changed.Domains {
				// Custom domains are now per-env (env.Spec.AdditionalHosts).
				// Stop overwriting them from the service-level template;
				// otherwise a Networking save on production silently
				// clobbers staging's custom domains (or worse, makes
				// staging start serving gadgets.example → Ingress conflict
				// with production).
				//
				// The chart still reads env.Spec.AdditionalHosts as the
				// source of truth. To edit per-env hosts, go through
				// the env-scoped PATCH endpoint (or the dashboard's
				// Networking section, which is bound to the env CR
				// post-v0.16.19). The service-level spec.domains field
				// is now only used as a seed template at AddEnvironment
				// time.
				_ = svc
			}
			if changed.Runtime {
				env.Spec.Runtime = svc.Spec.Runtime
				if !svc.Spec.RegistryImage() {
					delete(env.Annotations, kube.AnnOwnImage)
				}
				if svc.Spec.Runtime != "worker" && env.Spec.Host == "" {
					if host := webHostForEnv(env, project, service, baseDomain); host != "" {
						production := env.Labels[labelEnv] == "" || env.Labels[labelEnv] == "production"
						// Only what claimFirstHosts checked is handed out.
						if !checkedHosts[strings.ToLower(host)] || production && slices.ContainsFunc(svc.Spec.Domains, func(d kube.KusoDomain) bool {
							return !checkedHosts[strings.ToLower(strings.TrimSpace(d.Host))]
						}) {
							return errHostsMoved
						}
						env.Spec.Host = host
						// Only the production env carries the service's custom
						// domains; custom envs and env-group clones never do.
						if production {
							env.Spec.AdditionalHosts = domainHosts(svc.Spec.Domains)
							env.Spec.WildcardDomains = wildcardDomainsOf(svc.Spec.Domains)
							env.Spec.DomainRoutes = domainRoutesOf(svc.Spec.Domains)
						}
						env.Spec.TLSHosts = computeTLSHosts(host, env.Spec.AdditionalHosts)
					}
				}
			}
			return nil
		}
		// The write runs in the host lock's context, which ends if the lock
		// is lost.
		envCtx, unlockHosts := ctx, func() {}
		var err error
		if changed.Runtime {
			// The live service, as mutate reads it: its runtime and domains
			// decide the hosts.
			var live *kube.KusoService
			if live, err = s.liveService(ctx, ns, svc); err == nil && live.Spec.Runtime != "worker" {
				if svc.Spec.Runtime == "worker" {
					err = errHostsMoved // baseDomain wasn't read for a worker
				} else {
					envCtx, checkedHosts, unlockHosts, err = s.claimFirstHosts(ctx, ns, project, service, live, &envs[i], baseDomain)
				}
			}
		}
		if err == nil {
			err = updateConflictTolerant(envCtx, func() error { _, err := update(envCtx, ns, envName, mutate); return err })
			unlockHosts()
		}
		if apierrors.IsNotFound(err) {
			continue // deleted since the list
		}
		if err != nil {
			slog.WarnContext(ctx, "propagate: update env failed",
				"env", envName, "err", err)
			// The repair loop would write it for nobody.
			if !errors.Is(err, kube.ErrWriteRefused) {
				failed = append(failed, envName)
			}
			propagateErrs = append(propagateErrs, fmt.Errorf("update env %s: %w", envName, err))
			continue
		}
		slog.InfoContext(ctx, "propagate: env updated", "env", envName)
		if changed.Image && svc.Spec.RegistryImage() && s.Promotions != nil {
			if err := s.followServiceImage(ctx, ns, envName, svc.Spec.Image); err != nil {
				failed = append(failed, envName)
				propagateErrs = append(propagateErrs, fmt.Errorf("%w: %w", builds.ErrFollowersBehind, err))
			}
		}
	}
	if len(propagateErrs) > 0 {
		propagateErrs = []error{fmt.Errorf("propagate to %d/%d env(s) failed: %w",
			len(failed), len(envs), errors.Join(propagateErrs...))}
	}
	if changed.EnvVars {
		if err := s.refreshServiceCrons(ctx, ns, project, service); err != nil {
			propagateErrs = append(propagateErrs, fmt.Errorf("refresh service crons: %w", err))
		}
	}
	if changed.PrivateEgress || changed.PlatformAPIEgress {
		if err := s.propagateEgressToCrons(ctx, ns, project, svc); err != nil {
			propagateErrs = append(propagateErrs, fmt.Errorf("propagate egress to crons: %w", err))
		}
	}
	if len(propagateErrs) > 0 {
		return nil, failed, errors.Join(propagateErrs...)
	}
	return used, nil, nil
}

// liveService re-reads svc from the apiserver. A service deleted meanwhile
// keeps the caller's copy; its envs are on their way out too.
func (s *Service) liveService(ctx context.Context, ns string, svc *kube.KusoService) (*kube.KusoService, error) {
	live, err := s.Kube.GetKusoService(ctx, ns, svc.Name)
	if apierrors.IsNotFound(err) {
		return svc, nil
	}
	if err != nil {
		return nil, err
	}
	if live.Spec.SharedEnvKeys == nil {
		live.Spec.SharedEnvKeys = svc.Spec.SharedEnvKeys
	}
	return live, nil
}

// updateConflictTolerant gives an env write a second and third round of
// conflict retries: one round spans about 300ms, less than the operator's
// status patches take while it rolls a release.
func updateConflictTolerant(ctx context.Context, update func() error) error {
	err := update()
	for i := 0; i < 2 && apierrors.IsConflict(err); i++ {
		select {
		case <-ctx.Done():
			return err
		case <-time.After(400 * time.Millisecond):
		}
		err = update()
	}
	return err
}

// imageArrived reports whether env already runs img or has it queued behind
// its release hook; writing it again would re-run the hook.
func imageArrived(env *kube.KusoEnvironment, img *kube.KusoImage) bool {
	return reflect.DeepEqual(env.Spec.Image, img) || reflect.DeepEqual(env.Spec.PendingImage, img)
}

// propagateBaseDomain rewrites the Host on every owned env that still
// holds the OLD default-shape host (i.e. the auto-generated domain we
// stamped at create time). Hosts that don't match the old pattern were
// customised by the user and are left alone — overwriting them would
// silently destroy the operator's custom DNS work.
//
// AdditionalHosts (manually-added domains in the Networking tab) are
// untouched. Only the primary Host moves.
func (s *Service) propagateBaseDomain(ctx context.Context, project, oldBase, newBase string) error {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		kube.LabelProject: project,
	})
	if err != nil {
		return fmt.Errorf("list envs: %w", err)
	}
	var errs []error
	for i := range envs {
		env := &envs[i]
		// The generators take the SHORT service name, but
		// env.Spec.Service is the FQN "<project>-<short>". Strip the
		// prefix, or `expected` never matches and every env reads as
		// user-customised.
		short := shortServiceName(project, env.Spec.Service)
		// webHostForEnv covers production, custom-env and env-group
		// clone shapes. Previews return "": the PR dispatcher rewrites
		// their host on the next sync.
		expected := webHostForEnv(env, project, short, oldBase)
		if expected == "" || env.Spec.Host != expected {
			// User-customised host — leave it.
			continue
		}
		newHost := webHostForEnv(env, project, short, newBase)
		if newHost == env.Spec.Host {
			continue
		}
		if err := s.moveHost(ctx, ns, project, env, newHost); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) moveHost(ctx context.Context, ns, project string, env *kube.KusoEnvironment, newHost string) error {
	ctx, unlock, err := s.lockHosts(ctx, ns, env.Name, newHost)
	if err != nil {
		return fmt.Errorf("env %s keeps %s: %w", env.Name, env.Spec.Host, err)
	}
	defer unlock()
	if err := s.checkHostsFree(ctx, project, env.Name, newHost); err != nil {
		return fmt.Errorf("env %s keeps %s: %w", env.Name, env.Spec.Host, err)
	}
	// RMW retry so a status-patch race doesn't lose the new
	// host while the helm-operator status-patches in parallel.
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, env.Name, func(live *kube.KusoEnvironment) error {
		live.Spec.Host = newHost
		live.Spec.TLSHosts = computeTLSHosts(live.Spec.Host, live.Spec.AdditionalHosts)
		return nil
	}); err != nil {
		return fmt.Errorf("update env %s: %w", env.Name, err)
	}
	return nil
}

// propagateDefaultBranch restamps env.Spec.Branch on every owned env
// that was tracking the OLD project default branch. Without this, a
// project-level default-branch change updates the project CR but every
// existing env keeps the old branch — and because build promotion
// filters on env.Spec.Branch == build.Spec.Branch, builds from the new
// branch succeed and then silently never promote (env stuck on the old
// image / 0 replicas, no error anywhere). The most expensive way to
// discover this is in production; see the 2026-07 willow incident.
//
// Guards, mirroring propagateBaseDomain's "only move what looks
// auto-set" contract:
//   - envs whose branch differs from the old default are left alone
//     (preview envs track PR branches; custom env-groups pin their own)
//   - envs of services with an explicit spec.repo.defaultBranch are
//     left alone — the user pinned those by name, and the service-level
//     patch path (PatchService) owns them.
func (s *Service) propagateDefaultBranch(ctx context.Context, project, oldBranch, newBranch string) error {
	if oldBranch == "" || newBranch == "" || oldBranch == newBranch {
		return nil
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	pinned, err := s.branchPinnedServices(ctx, ns, project)
	if err != nil {
		return err
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		kube.LabelProject: project,
	})
	if err != nil {
		return fmt.Errorf("list envs: %w", err)
	}
	var errs []error
	for i := range envs {
		env := &envs[i]
		if env.Spec.Branch != oldBranch || pinned[env.Spec.Service] {
			continue
		}
		if _, uerr := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, env.Name, func(live *kube.KusoEnvironment) error {
			live.Spec.Branch = newBranch
			return nil
		}); uerr != nil {
			s.owePropagation(ctx, ns, env.Spec.Service, changedFields{BranchFrom: oldBranch, BranchTo: newBranch}, nil, []string{env.Name})
			errs = append(errs, fmt.Errorf("update env %s: %w", env.Name, uerr))
			continue
		}
		slog.InfoContext(ctx, "propagate: env branch restamped",
			"env", env.Name, "from", oldBranch, "to", newBranch)
	}
	return errors.Join(errs...)
}

// branchPinnedServices is the set of service CR names with their own branch
// override: a project default change leaves their envs alone.
func (s *Service) branchPinnedServices(ctx context.Context, ns, project string) (map[string]bool, error) {
	svcs, err := s.Kube.ListProjectServices(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list services pinned to a branch: %w", err)
	}
	pinned := map[string]bool{}
	for i := range svcs {
		if svcs[i].Spec.Repo != nil && svcs[i].Spec.Repo.DefaultBranch != "" {
			pinned[svcs[i].Name] = true
		}
	}
	return pinned, nil
}

// namedEnvPublicHosts is the public-host counterpart of
// rescopeServiceRefLiterals (ISO-4): it maps every production service's
// public hosts (custom domains, production env host) to
// the host of that service's envScope env, so a ${{ svc.PUBLIC_URL }}
// resolved against production points a named env at its own siblings.
// selfFQN/selfHost add the caller's env when it doesn't exist yet
// (AddEnvironment). Services with no envScope env keep production's host.
func (s *Service) namedEnvPublicHosts(ctx context.Context, ns, project, envScope, selfFQN, selfHost string) (map[string]string, error) {
	services, err := s.listServicesForProject(ctx, project)
	if err != nil {
		return nil, fmt.Errorf("resolve %s's public hosts: list services: %w", envScope, err)
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("resolve %s's public hosts: list envs: %w", envScope, err)
	}
	type svcScope struct{ svc, scope string }
	host := map[svcScope]string{}
	for i := range envs {
		host[svcScope{envs[i].Spec.Service, envs[i].Labels[labelEnv]}] = envs[i].Spec.Host
	}
	if selfFQN != "" && selfHost != "" {
		host[svcScope{selfFQN, envScope}] = selfHost
	}
	out := map[string]string{}
	for i := range services {
		svc := &services[i]
		to := strings.ToLower(host[svcScope{svc.Name, envScope}])
		if serviceGroup(svc) != "production" || to == "" {
			continue
		}
		for _, d := range svc.Spec.Domains {
			h := strings.ToLower(d.Host)
			// A host split by path belongs to the service at its root.
			if _, taken := out[h]; h != "" && (d.Path == "" || !taken) {
				out[h] = to
			}
		}
		if h := host[svcScope{svc.Name, "production"}]; h != "" {
			out[strings.ToLower(h)] = to
		}
	}
	return out, nil
}

// rescopePublicHosts rewrites the hosts in literal values through hosts.
func rescopePublicHosts(in []kube.KusoEnvVar, hosts map[string]string) []kube.KusoEnvVar {
	if len(hosts) == 0 {
		return in
	}
	out := make([]kube.KusoEnvVar, len(in))
	for i, e := range in {
		if e.ValueFrom == nil {
			e.Value, _ = rewriteProdHosts(e.Value, hosts)
		}
		out[i] = e
	}
	return out
}

// rescopeServiceRefLiterals walks every envVar value looking for the
// in-cluster DNS form "<fqn>-production.<ns>.svc.cluster.local" and points
// it at the sibling's env in envScope: siblings maps a production env CR
// name to the env CR (= Service) name of the same service labelled
// envScope, from scopeSiblingEnvs. A sibling with no such env yet gets
// "<fqn>-<scope>", the name the env it is waiting for will have.
// Production envs (envScope=="production") pass through unchanged.
//
// The production-scoped literal stored on svc.Spec.EnvVars follows a
// deterministic shape (set by ExpandServiceKey), so a targeted rewrite is
// safe and cheap in the propagation hot loop.
func rescopeServiceRefLiterals(in []kube.KusoEnvVar, ns, envScope string, siblings map[string]string) []kube.KusoEnvVar {
	if envScope == "" || envScope == "production" || len(in) == 0 {
		return in
	}
	suffix := "." + ns + ".svc.cluster.local"
	prodSeg := "-production" + suffix
	re := regexp.MustCompile(`[a-z0-9][a-z0-9-]*` + regexp.QuoteMeta(prodSeg))
	out := make([]kube.KusoEnvVar, len(in))
	for i, e := range in {
		if e.Value == "" || e.ValueFrom != nil || !strings.Contains(e.Value, prodSeg) {
			out[i] = e
			continue
		}
		copy := e
		copy.Value = re.ReplaceAllStringFunc(e.Value, func(m string) string {
			fqn := strings.TrimSuffix(m, prodSeg)
			if name, ok := siblings[fqn+"-production"]; ok {
				return name + suffix
			}
			return fqn + "-" + envScope + suffix
		})
		out[i] = copy
	}
	return out
}

// scopeSiblingEnvs maps "<fqn>-production" to the name of the env CR of
// service fqn labelled scope, for every service of project that has one.
// The env label is the identity: a migrated staging env keeps the name
// "<p>-api-staging-production", which no name rewrite can produce.
func (s *Service) scopeSiblingEnvs(ctx context.Context, ns, project, scope string) (map[string]string, error) {
	// Previews keep the historical "<fqn>-<scope>" rewrite for now.
	if scope == "" || scope == "production" || strings.HasPrefix(scope, "preview-pr-") {
		return nil, nil
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project, labelEnv: scope})
	if err != nil {
		return nil, fmt.Errorf("resolve %s's services: list envs: %w", scope, err)
	}
	out := make(map[string]string, len(envs))
	for i := range envs {
		e := &envs[i]
		if e.Spec.Service == "" || !kube.EnvOwnedBy(e, project, "") || e.DeletionTimestamp != nil {
			continue
		}
		out[e.Spec.Service+"-production"] = e.Name
	}
	return out, nil
}

// warnMissingServiceRefTargets logs every rescoped in-cluster service URL
// whose target Service doesn't exist yet. The rescope is deliberate (a
// staging env must not call the production sibling, and the usual flow
// adds the sibling's env next), but until then those calls fail with
// NXDOMAIN while the env's own pods look healthy.
func (s *Service) warnMissingServiceRefTargets(ctx context.Context, ns, project, self string, vars []kube.KusoEnvVar) {
	suffix := "." + ns + ".svc.cluster.local"
	var targets []string
	for _, e := range vars {
		if e.ValueFrom != nil {
			continue
		}
		for _, m := range serviceRefHostRE.FindAllStringSubmatch(e.Value, -1) {
			if strings.HasSuffix(m[0], suffix) && m[1] != self && !slices.Contains(targets, m[1]) {
				targets = append(targets, m[1])
			}
		}
	}
	if len(targets) == 0 {
		return
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return
	}
	var missing []string
	for _, t := range targets {
		if !slices.ContainsFunc(envs, func(e kube.KusoEnvironment) bool { return e.Name == t }) {
			missing = append(missing, t)
		}
	}
	if len(missing) > 0 {
		slog.WarnContext(ctx, "new env references sibling services with no env in its scope yet; calls to them fail until those envs exist",
			"project", project, "env", self, "missing", missing)
	}
}

var serviceRefHostRE = regexp.MustCompile(`([a-z0-9][a-z0-9-]*)\.[a-z0-9-]+\.svc\.cluster\.local`)

// ensureEnvClones re-asserts the env's own addon clones on its envFrom list,
// mirroring addons.refreshEnvSecrets so the two writers agree (D1/ISO-6).
// Clones are the addon CRs labelled env=envScope, paired with their source
// by the provenance recorded on the CR, never by name. With a subscription
// (non-nil subs) a clone is added only when its source is subscribed; a
// clone with no recorded source is never added, only kept if already
// mounted. The clone replaces its source.
//
// An unsubscribed clone a named env already mounts is kept and logged, not
// removed: a running staging app may read its DATABASE_URL from it, and an
// unrelated save must not crash it. The user subscribes or detaches it
// explicitly. Previews (strict) drop it; their next sync rebuilds them from
// staging anyway. No-op for production and on a list error.
func (s *Service) ensureEnvClones(ctx context.Context, ns, project, envScope string, list, subs []string, preview bool) []string {
	if envScope == "" || envScope == "production" {
		return list
	}
	clones, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project, labelEnv: envScope})
	if err != nil {
		slog.WarnContext(ctx, "propagate: list env addon clones", "project", project, "env", envScope, "err", err)
		return list
	}
	slices.SortFunc(clones, func(a, b kube.KusoAddon) int { return strings.Compare(a.Name, b.Name) })
	allow := subscribedConnSet(subs, project)
	var restored map[string]bool
	if subs == nil {
		if restored, err = s.restoredConns(ctx, ns, project); err != nil {
			slog.WarnContext(ctx, "propagate: list addons", "project", project, "env", envScope, "err", err)
			return list
		}
	}
	out := slices.Clone(list)
	for i := range clones {
		conn := clones[i].Name + "-conn"
		src := recordedCloneSource(&clones[i], project)
		mounted := slices.Contains(out, conn)
		if src == "" {
			if subs == nil && !mounted {
				out = append(out, conn)
			}
			continue
		}
		if subs != nil && !allow[src] {
			switch {
			case preview:
				out = slices.DeleteFunc(out, func(n string) bool { return n == conn })
			case mounted:
				slog.WarnContext(ctx, "propagate: env mounts an addon clone whose source it does not subscribe to; kept, subscribe or detach it explicitly",
					"project", project, "env", envScope, "clone", conn, "source", src)
			}
			continue
		}
		if !mounted {
			if restored[src] {
				continue // mount-all never picks up an addon mounted on request
			}
			out = append(out, conn)
		}
		out = slices.DeleteFunc(out, func(n string) bool { return n == src })
	}
	return out
}

// restoredConns names the conn secrets of the project's addons no service
// gets unasked.
func (s *Service) restoredConns(ctx context.Context, ns, project string) (map[string]bool, error) {
	list, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for i := range list {
		if !list[i].AutoMounts() {
			out[list[i].Name+"-conn"] = true
		}
	}
	return out, nil
}

// recordedCloneSource is the project-level conn a clone addon was minted
// from, read from its preview-source label or env-group-source-addon
// annotation; "" when neither was recorded.
func recordedCloneSource(a *kube.KusoAddon, project string) string {
	if short := a.Labels["kuso.sislelabs.com/preview-source"]; short != "" {
		if !strings.HasPrefix(short, project+"-") {
			short = project + "-" + short
		}
		return short + "-conn"
	}
	if fqn := a.Annotations["kuso.sislelabs.com/env-group-source-addon"]; fqn != "" {
		return fqn + "-conn"
	}
	return ""
}

// cloneSourceConnName returns the project-level conn a clone shadows, for
// both clone name shapes ("-<scope>-conn" and preview "-pr-N-conn").
func cloneSourceConnName(cloneConn, envScope string) string {
	base := strings.TrimSuffix(cloneConn, "-conn")
	for _, suffix := range []string{"-" + envScope, "-" + strings.TrimPrefix(envScope, "preview-")} {
		if suffix == "-" {
			continue
		}
		if b := strings.TrimSuffix(base, suffix); b != base {
			return b + "-conn"
		}
	}
	return ""
}

// envCloneConnByOrigin maps each project addon conn to the conn of its clone
// for envScope, using the source each clone CR recorded when it was minted
// (preview-source label, env-group-source-addon annotation). Only a clone
// with neither falls back to deriving its source from its name.
func (s *Service) envCloneConnByOrigin(ctx context.Context, ns, project, envScope string) (map[string]string, error) {
	if envScope == "" || envScope == "production" {
		return nil, nil
	}
	list, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project, labelEnv: envScope})
	if err != nil {
		return nil, fmt.Errorf("list %s's addon copies: %w", envScope, err)
	}
	out := make(map[string]string, len(list))
	for i := range list {
		a := &list[i]
		cloneConn := a.Name + "-conn"
		src := recordedCloneSource(a, project)
		if src == "" {
			src = cloneSourceConnName(cloneConn, envScope)
		}
		if src != "" && src != cloneConn {
			out[src] = cloneConn
		}
	}
	return out, nil
}

// checkGroupAddonRefs refuses explicit secretKeyRefs (conns) to a production
// addon an isolated env group has no copy of. Propagation only re-scopes refs
// to addons the group cloned, so any other ref would read production data from
// an env that otherwise uses its own. It refuses what
// addons.WithholdProductionConns would drop from a mount: groups with no
// clones that don't own their addons share production by design, and a conn
// the env already mounts was shared on purpose at creation.
func (s *Service) checkGroupAddonRefs(ctx context.Context, ns, project, group string, owns bool, mounted, conns []string) error {
	if group == "" || group == "production" || len(conns) == 0 {
		return nil
	}
	all, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return fmt.Errorf("list addons: %w", err)
	}
	isolated := owns
	prodByConn := make(map[string]*kube.KusoAddon, len(all))
	for i := range all {
		if env := all[i].Labels[labelEnv]; env != "" {
			isolated = isolated || env == group
			continue
		}
		prodByConn[all[i].Name+"-conn"] = &all[i]
	}
	if !isolated {
		return nil
	}
	cloned, err := s.envCloneConnByOrigin(ctx, ns, project, group)
	if err != nil {
		return err
	}
	for _, conn := range conns {
		a, ok := prodByConn[conn]
		if !ok || cloned[conn] != "" || slices.Contains(mounted, conn) || !addons.WithheldFromNamedEnv(a, owns) {
			continue
		}
		return fmt.Errorf("%w: addon %s is not provisioned for env group %s (it uses its own addons); %s would read production's %s",
			ErrConflict, strings.TrimPrefix(a.Name, project+"-"), group, group, strings.TrimPrefix(a.Name, project+"-"))
	}
	return nil
}

// copyForOwnEnvs gives the service's envs that have addons of their own a
// copy of newly subscribed ones.
func (s *Service) copyForOwnEnvs(ctx context.Context, ns, project, service string, added []string) error {
	if s.EnvAddons == nil || len(added) == 0 {
		return nil
	}
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		labelProject: project, labelService: shortServiceName(project, service)})
	if err != nil {
		return fmt.Errorf("list envs: %w", err)
	}
	for i := range envs {
		e := &envs[i]
		if !addons.OwnsAddons(e.Annotations) || addons.IsPreviewEnv(e) || isProductionEnv(e) {
			continue
		}
		var kinds []string
		for _, name := range added {
			cr := addons.CRName(project, name)
			a, err := s.Kube.GetKusoAddon(ctx, ns, cr)
			if err != nil || !slices.Contains(addons.EnvCloneKinds, a.Spec.Kind) || slices.Contains(addons.ExcludedAddonConns(e.Annotations), cr+"-conn") {
				continue
			}
			kinds = append(kinds, a.Spec.Kind)
		}
		if len(kinds) == 0 {
			continue
		}
		if _, _, err := s.EnvAddons(ctx, project, e.Labels[labelEnv], kinds, false); err != nil {
			return fmt.Errorf("give environment %s its own copy: %w", e.Labels[labelEnv], err)
		}
	}
	return nil
}

// orderLikeProduction sorts a new env's envFrom list the way production's is,
// a clone standing where its source does: which of two addons with the same
// variables wins must not differ between the two.
// prod is nil when there is no production to go by.
func orderLikeProduction(prod *kube.KusoEnvironment, list []string, cloneByOrigin map[string]string) []string {
	if prod == nil {
		return list
	}
	order := make([]string, 0, 2*len(prod.Spec.EnvFromSecrets))
	for _, n := range prod.Spec.EnvFromSecrets {
		order = append(order, n)
		if c := cloneByOrigin[n]; c != "" {
			order = append(order, c)
		}
	}
	return kube.PreserveEnvFromOrder(order, list)
}

// propagateEgressToCrons mirrors the service's privateEgress /
// platformApiEgress onto every KusoCron that belongs to it. The kusocron
// chart stamps the NetworkPolicy egress pod labels off the cron CR, so a
// service-level toggle that stops at the envs leaves its crons on the old
// egress. Project-scoped crons (kind=http/command, no service) are left
// alone: they have no service to follow.
func (s *Service) propagateEgressToCrons(ctx context.Context, ns, project string, svc *kube.KusoService) error {
	crons, err := s.Kube.ListProjectCrons(ctx, ns, project)
	if err != nil {
		return fmt.Errorf("list crons for egress propagation: %w", err)
	}
	short := strings.TrimPrefix(svc.Name, project+"-")
	var errs []error
	for i := range crons {
		c := &crons[i]
		if c.Spec.Project != project || (c.Spec.Kind != "" && c.Spec.Kind != "service") {
			continue
		}
		if c.Spec.Service != svc.Name && c.Spec.Service != short {
			continue
		}
		if c.Spec.PrivateEgress == svc.Spec.PrivateEgress && c.Spec.PlatformAPIEgress == svc.Spec.PlatformAPIEgress {
			continue
		}
		if _, uerr := s.Kube.UpdateKusoCronWithRetry(ctx, ns, c.Name, func(live *kube.KusoCron) error {
			svc, err := s.liveService(ctx, ns, svc)
			if err != nil {
				return err
			}
			live.Spec.PrivateEgress = svc.Spec.PrivateEgress
			live.Spec.PlatformAPIEgress = svc.Spec.PlatformAPIEgress
			return nil
		}); uerr != nil {
			errs = append(errs, fmt.Errorf("update cron %s: %w", c.Name, uerr))
		}
	}
	return errors.Join(errs...)
}

// HealCronEgress is the boot-time sweep for crons created before the cron
// CR carried egress fields. Those read as privateEgress=false, which the
// kusocron chart renders as public egress — so a private service's crons
// would gain internet access on upgrade until restamped. Idempotent;
// failures are logged and don't block boot.
func (s *Service) HealCronEgress(ctx context.Context, logger *slog.Logger) {
	projects, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		if logger != nil {
			logger.Warn("cron egress heal: list projects failed", "err", err)
		}
		return
	}
	for i := range projects {
		project := projects[i].Name
		ns, nerr := s.namespaceFor(ctx, project)
		if nerr != nil {
			if logger != nil {
				logger.Warn("cron egress heal: resolve namespace failed", "project", project, "err", nerr)
			}
			continue
		}
		services, serr := s.ListServices(ctx, project)
		if serr != nil {
			if logger != nil {
				logger.Warn("cron egress heal: list services failed", "project", project, "err", serr)
			}
			continue
		}
		for j := range services {
			if perr := s.propagateEgressToCrons(ctx, ns, project, &services[j]); perr != nil && logger != nil {
				logger.Warn("cron egress heal: restamp failed", "project", project, "service", services[j].Name, "err", perr)
			}
		}
	}
}

// propagateProjectRequestLimits restamps the resolved requestLimits on
// every env of every service in the project after the project default
// changed.
func (s *Service) propagateProjectRequestLimits(ctx context.Context, project string) error {
	return s.propagateProjectDefault(ctx, project, changedFields{RequestLimits: true})
}

func (s *Service) propagateProjectPlacement(ctx context.Context, project string) error {
	return s.propagateProjectDefault(ctx, project, changedFields{Placement: true})
}

func (s *Service) propagateProjectDefault(ctx context.Context, project string, changed changedFields) error {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	svcs, err := s.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return fmt.Errorf("list services: %w", err)
	}
	var errs []error
	for i := range svcs {
		short := svcs[i].Labels[labelService]
		if short == "" {
			continue
		}
		if err := s.propagateChangedToEnvs(ctx, ns, project, short, &svcs[i], changed); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
