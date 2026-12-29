package projects

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
	"kuso/server/internal/scaledown"
)

// driftGetDeployment reads a Deployment for the drift path, preferring the
// warm Deployment informer cache and falling back to a live Get on miss.
// GetDrift is polled ~10s per open service overlay; without the cache each
// poll did 3 live Deployment Gets + 2 live Pod Lists straight to the
// apiserver (the exact load the informer cache exists to kill — see cache.go).
func (s *Service) driftGetDeployment(ctx context.Context, ns, name string) (*appsv1.Deployment, error) {
	if dep, ok := s.Kube.Cache.GetDeployment(ns, name); ok {
		return dep, nil
	}
	if s.Kube.Cache.DeploymentsSynced() {
		return nil, apierrors.NewNotFound(appsv1.Resource("deployments"), name)
	}
	return s.Kube.Clientset.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
}

// driftListPods lists the env's pods by the chart's instance label,
// preferring the Pod informer cache (returns []*Pod) and falling back to a
// live List. Normalises both to []corev1.Pod so callers are source-agnostic.
func (s *Service) driftListPods(ctx context.Context, ns, instance string) ([]corev1.Pod, error) {
	if ptrs, ok := s.Kube.Cache.ListPodsByInstance(ns, instance); ok {
		out := make([]corev1.Pod, 0, len(ptrs))
		for _, p := range ptrs {
			if p != nil {
				out = append(out, *p)
			}
		}
		return out, nil
	}
	list, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{"app.kubernetes.io/instance": instance}),
	})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// DriftReport summarises whether a service's running production env
// is in sync with the saved spec. Three layers:
//
//  1. SpecPending — fields that differ between KusoService.spec and
//     the production KusoEnvironment.spec. The propagation pipeline
//     should keep these aligned; a non-empty list means an edit hit
//     the service CR but the env CR wasn't updated (a propagation
//     bug, or a stale operator that can't watch the env).
//
//  2. RolloutPending — env CR has mutated since helm-operator last
//     reconciled (metadata.generation > status.observedGeneration).
//
//  3. PodsStale — the env CR's spec is propagated, helm-operator has
//     observed the latest generation, BUT the running Deployment's
//     pod template still carries the old envVars / image / replicas.
//     This is the "I edited an env var, the spec aligned, but the
//     pod hasn't rolled" gap that the user actually feels — the
//     other two are operator-debug signals.
//
// Best-effort throughout. A freshly-created service or a pod-less
// env returns a clean report rather than a 500.
type DriftReport struct {
	// SpecPending lists short field names that differ between the
	// service spec and the env CR spec. Empty when in sync.
	SpecPending []string `json:"specPending"`
	// RolloutPending: helm-operator hasn't observed the latest env
	// CR generation yet. Brief window (seconds).
	RolloutPending bool `json:"rolloutPending"`
	// PodsStale lists env-CR fields that don't match the running
	// Deployment's pod template. Non-empty means the user's last
	// edit landed on the spec + the chart re-rendered, but kube
	// hasn't rolled the new ReplicaSet to all pods yet — OR a
	// rollout-blocking event (image-pull failure, OOMKilled crash
	// loop) is keeping the old pods alive. Empty when every pod
	// matches the latest spec.
	PodsStale []string `json:"podsStale"`
	// LastRolloutAt is when the newest non-terminating pod was
	// created (RFC3339, omitted when no pods exist). The UI uses this
	// to show a "Saved & rolled out N seconds ago" confirmation
	// banner that survives a page refresh — without server-side
	// state, a refresh wipes the post-save banner and the user
	// loses the visual confirmation that their edit took effect.
	LastRolloutAt string `json:"lastRolloutAt,omitempty"`
	// LastSpecMutation is when kuso-server last wrote to the env CR's
	// spec (RFC3339, sourced from managedFields[manager=kuso-server]).
	// The UI renders a single "Saved Ns ago — pod started Ms after
	// save" line from this + LastRolloutAt — replaces the previous
	// 3-state chip (rolling/stale/saved) which flickered ambiguously.
	// Always emitted when there's an env CR; empty only on freshly-
	// created envs the user hasn't edited yet.
	LastSpecMutation string `json:"lastSpecMutation,omitempty"`
	// EnvName is the production env CR name we compared against.
	EnvName string `json:"envName,omitempty"`

	// HelmError carries the helm-operator's last release error, if
	// any. Helm-operator writes its release-status conditions onto
	// the env CR's .status; we surface the failure reason verbatim
	// so the user sees "Failed to render template: …" or "image
	// pull error: …" in the UI instead of a silent
	// RolloutPending=true with no explanation. Empty when the last
	// reconcile succeeded.
	HelmError string `json:"helmError,omitempty"`
	// HelmReleasePhase is the helm-operator's view of the release
	// (Deployed, Failed, Pending, Uninstalling). Mostly informational;
	// the UI badges anything other than Deployed.
	HelmReleasePhase string `json:"helmReleasePhase,omitempty"`
}

// extractHelmStatus walks the operator-sdk helm-operator status
// shape and pulls out (phase, lastError). The shape is:
//
//	status:
//	  conditions:
//	    - type: Initialized | Deployed | ReleaseFailed | Irreconcilable
//	      status: "True" | "False"
//	      reason: ...
//	      message: ...
//	  deployedRelease: { name, manifest }
//
// We pick the most-recent Failed/Irreconcilable condition's message
// for HelmError; phase derives from whichever Deployed/ReleaseFailed
// is True.
//
// Defensive throughout — operator versions and chart shapes vary,
// and a missing key just means "no data" rather than an error.
func extractHelmStatus(status map[string]any) (phase, lastError string) {
	if status == nil {
		return "", ""
	}
	var deployed, failed, initialized bool
	condsRaw, _ := status["conditions"].([]any)
	for _, c := range condsRaw {
		cm, _ := c.(map[string]any)
		if cm == nil {
			continue
		}
		ctype, _ := cm["type"].(string)
		cstatus, _ := cm["status"].(string)
		msg, _ := cm["message"].(string)
		if cstatus != "True" {
			continue
		}
		switch ctype {
		case "Deployed":
			deployed = true
		case "ReleaseFailed", "Irreconcilable":
			failed = true
			if msg != "" {
				lastError = msg
			}
		case "Initialized":
			initialized = true
		}
	}
	// Precedence is fixed rather than condition order: helm-operator lists
	// Initialized before Deployed, so a first-match read reported every
	// healthy release as Pending.
	switch {
	case failed:
		return "Failed", lastError
	case deployed:
		return "Deployed", ""
	case initialized:
		return "Pending", ""
	}
	return "", ""
}

// cachedOwnedService is GetService from the informer; a cold cache or a
// miss (a service created this moment) reads live.
func (s *Service) cachedOwnedService(ctx context.Context, ns, project, service string) (*kube.KusoService, error) {
	if u, found, ok := s.Kube.Cache.GetCR(kube.GVRServices, ns, serviceCRName(project, service)); ok && found {
		var svc kube.KusoService
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &svc); err == nil && serviceOwnedByProject(&svc, project) {
			return &svc, nil
		}
	}
	return s.getOwnedService(ctx, ns, project, service)
}

// GetDrift returns the drift summary for one of a service's environments
// ("" = production). Always returns a populated report — empty SpecPending
// + false RolloutPending means everything is in sync.
func (s *Service) GetDrift(ctx context.Context, project, service, envName string) (*DriftReport, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	svc, err := s.cachedOwnedService(ctx, ns, project, service)
	if err != nil {
		return nil, err
	}
	out := &DriftReport{SpecPending: []string{}, PodsStale: []string{}}
	// Cached list: drift is polled every 10s per open service page.
	e, err := s.Kube.ResolveServiceEnv(ctx, ns, project, service, envName)
	if errors.Is(err, kube.ErrEnvNotFound) {
		// No env yet: the create flow will land the env CR shortly.
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolve env for drift: %w", err)
	}
	env := *e
	if e.Spec.Service != kube.ServiceFQN(project, service) {
		if svc, err = s.cachedOwnedService(ctx, ns, project, shortServiceName(project, e.Spec.Service)); err != nil {
			return nil, err
		}
	}
	out.EnvName = env.Name

	// Compare propagated fields. The list mirrors what
	// propagateChangedToEnvs (the unified chokepoint) actually
	// keeps in sync — drift on a non-propagated field would be
	// expected (e.g. svc.Spec.Repo doesn't get stamped on the env).
	//
	// envVars: env.Spec.EnvVars is a SUPERSET of svc.Spec.EnvVars
	// (it has subscribed shared-secret keys + per-env overrides).
	// Drift exists when an svc envVar isn't reflected on the env
	// (server hasn't propagated yet) OR sharedEnvKeys aren't mirrored.
	// Plain DeepEqual would flag every env as drifting permanently.
	envByName := map[string]kube.KusoEnvVar{}
	for _, e := range env.Spec.EnvVars {
		envByName[e.Name] = e
	}
	envVarsDrifting := false
	for _, sv := range svc.Spec.EnvVars {
		ev, ok := envByName[sv.Name]
		if !ok {
			envVarsDrifting = true
			break
		}
		// Per-env overrides are allowed to differ in value; we only
		// flag drift when the env entry is *missing*, not when it has
		// been intentionally overridden. A user-visible "pending"
		// here would only confuse: the override is the desired state.
		_ = ev
	}
	// Mirror check for sharedEnvKeys: env.Spec.SharedEnvKeys should
	// match svc.Spec.SharedEnvKeys. Different list = propagation
	// pending.
	if !envVarsDrifting && !reflect.DeepEqual(svc.Spec.SharedEnvKeys, env.Spec.SharedEnvKeys) {
		envVarsDrifting = true
	}
	if envVarsDrifting {
		out.SpecPending = append(out.SpecPending, "envVars")
	}
	// NOTE: we intentionally do NOT compare svc.Spec.Domains against
	// env.Spec.AdditionalHosts. Custom domains went per-env (see
	// propagateChangedToEnvs / the Domains branch): the env CR's
	// AdditionalHosts is the source of truth and the service-level
	// spec.domains is now only a create-time SEED template, never
	// propagated after AddEnvironment. Comparing them flagged a
	// permanent "pending changes" on any service whose env host
	// diverged from the seed (e.g. apex on the env, www on the
	// service) — drift that can NEVER reconcile because nothing
	// propagates it. To edit hosts, go through the env-scoped
	// Networking PATCH, which updates AdditionalHosts directly.
	if svc.Spec.Internal != env.Spec.Internal {
		out.SpecPending = append(out.SpecPending, "internal")
	}
	// A service saved without a port (workers) gets the chart default on
	// its env, so compare against that or the gap reads as permanent drift.
	wantPort := int(svc.Spec.Port)
	if wantPort == 0 {
		wantPort = defaultServicePort
	}
	if wantPort != int(env.Spec.Port) {
		out.SpecPending = append(out.SpecPending, "port")
	}
	// The remaining fields are the rest of what propagateChangedToEnvs
	// mirrors service→env. Comparing only envVars/internal/port left the
	// other ~9 propagated fields invisible in drift — a propagation miss
	// on scale/resources/sleep/… never surfaced. Each comparison below
	// mirrors exactly what the propagate loop writes onto the env CR, so
	// a fully-propagated env reports clean and a stale one shows the
	// specific field. Domains stays intentionally excluded (per-env,
	// see the note above).
	if svc.Spec.Runtime != env.Spec.Runtime {
		out.SpecPending = append(out.SpecPending, "runtime")
	}
	if svc.Spec.PrivateEgress != env.Spec.PrivateEgress {
		out.SpecPending = append(out.SpecPending, "privateEgress")
	}
	if svc.Spec.PlatformAPIEgress != env.Spec.PlatformAPIEgress {
		out.SpecPending = append(out.SpecPending, "platformApiEgress")
	}
	if svc.Spec.Stopped != env.Spec.Stopped && env.Annotations[kube.AnnVolumeHold] == "" {
		out.SpecPending = append(out.SpecPending, "stopped")
	}
	if !reflect.DeepEqual(svc.Spec.Command, env.Spec.Command) {
		out.SpecPending = append(out.SpecPending, "command")
	}
	if !reflect.DeepEqual(kube.VolumesForEnv(svc.Spec.Volumes, kube.IsProductionEnv(&env)), env.Spec.Volumes) {
		out.SpecPending = append(out.SpecPending, "volumes")
	}
	if len(svc.Spec.Files)+len(env.Spec.Files) > 0 {
		if files, ferr := s.envFiles(ctx, ns, project, service, svc.Spec.Files, &env); ferr == nil && !slices.Equal(files, env.Spec.Files) {
			out.SpecPending = append(out.SpecPending, "files")
		}
	}
	if !reflect.DeepEqual(svc.Spec.Resources, env.Spec.Resources) {
		out.SpecPending = append(out.SpecPending, "resources")
	}
	if !reflect.DeepEqual(svc.Spec.Release, env.Spec.Release) {
		out.SpecPending = append(out.SpecPending, "release")
	}
	if !reflect.DeepEqual(svc.Spec.SecurityContext, env.Spec.SecurityContext) {
		out.SpecPending = append(out.SpecPending, "securityContext")
	}
	// Sleep: env carries the reduced KusoEnvSleep (envSleepFrom collapses
	// the service's sleep spec to {Enabled}). Compare against that same
	// projection so an enabled/disabled mismatch shows without flagging
	// the (deliberately dropped) schedule/wakeOn detail.
	if !reflect.DeepEqual(envSleepFrom(svc.Spec.Sleep), env.Spec.Sleep) {
		out.SpecPending = append(out.SpecPending, "sleep")
	}
	// Scale: the env CR carries the DERIVED replicaCount + autoscaling
	// block (not the raw KusoScaleSpec), and preview envs are pinned to
	// 1 replica with no HPA. Drift only inspects the production env, so
	// the effective-min + autoscaling projection is the right comparison.
	if env.Spec.Kind != "preview" {
		if envRestingReplicas(env) != effectiveScaleMin(svc) ||
			!reflect.DeepEqual(env.Spec.Autoscaling, autoscalingFromScale(svc.Spec.Scale)) {
			out.SpecPending = append(out.SpecPending, "scale")
		}
	}
	// Placement: the env carries the RESOLVED placement (project default
	// merged with the service override). Resolve the same way the
	// propagate loop does so a project-default placement doesn't read as
	// drift. Best-effort: a project-fetch error skips the check rather
	// than emitting a false positive.
	if proj, perr := s.Kube.GetKusoProject(ctx, s.Namespace, project); perr == nil {
		if !reflect.DeepEqual(ResolvePlacement(proj.Spec.Placement, svc.Spec.Placement), env.Spec.Placement) {
			out.SpecPending = append(out.SpecPending, "placement")
		}
	}

	// Named and preview envs keep some of these fields for themselves, so a
	// difference there isn't pending; only the marker below counts. The
	// service's home env (production, or a legacy group copy's only env)
	// follows it except for the field groups it overrides.
	if !kube.IsProductionEnv(&env) && !kube.IsLegacyCopyEnv(&env) {
		out.SpecPending = []string{}
	}
	out.SpecPending = slices.DeleteFunc(out.SpecPending, func(f string) bool {
		return env.Spec.Overrides.HasField(driftFieldGroup(f))
	})

	// A value change to an existing variable is invisible to the compares
	// above, so ask the marker too. Not while a save is still propagating.
	if p := readPropagation(svc); p.covers(env.Name) && time.Since(p.At) > 5*time.Second {
		for _, f := range pendingFieldNames(p) {
			if !slices.ContainsFunc(out.SpecPending, func(have string) bool { return strings.EqualFold(have, f) }) {
				out.SpecPending = append(out.SpecPending, f)
			}
		}
	}

	// helm-operator quirk: it writes status.conditions[type=Deployed]
	// and status.deployedRelease but NEVER status.observedGeneration.
	// We used to count `obs < generation` as RolloutPending; that was
	// permanently true for any env that had ever been edited, so the
	// "rolling out…" chip stuck forever even after the new pod was
	// healthy. We now derive RolloutPending from the same signal the
	// user feels: pod template diff. PodsStale already covers it.
	//
	// Deployment compare. The env CR's spec.envVars + image are the
	// source of truth; check the live Deployment's pod template
	// against them. Mismatch means "spec landed, kube hasn't
	// rolled" — exactly the signal the user reaches for after a
	// quick env-var edit.
	out.PodsStale = compareDeploymentToEnv(ctx, s, ns, env)
	// Only surface LastRolloutAt when there was an actual recent edit
	// AND the newest pod was born after that edit. Without the
	// "recent edit" gate the field always carried the youngest pod's
	// creation time and the UI banner showed up on every refresh of
	// a service whose pod happened to be young — even when the user
	// hadn't saved anything. With both gates we only emit the
	// timestamp when there's a causal link between a save and a
	// rolled-out pod within the last 5 minutes.
	lastEdit := lastSpecMutation(env)
	if !lastEdit.IsZero() {
		out.LastSpecMutation = lastEdit.UTC().Format(time.RFC3339)
	}
	if !lastEdit.IsZero() && time.Since(lastEdit) < 5*time.Minute {
		if t := newestPodCreatedAt(ctx, s, ns, env.Name); !t.IsZero() && !t.Before(lastEdit) {
			out.LastRolloutAt = t.UTC().Format(time.RFC3339)
		}
	}
	// RolloutPending now means "Deployment exists but hasn't rolled
	// out the latest pod template yet". A non-empty PodsStale list
	// covers the spec→running gap; we surface RolloutPending=true
	// only while the Deployment's status reports unavailable replicas
	// for the current generation, so the chip clears the moment kube
	// finishes the rollout.
	out.RolloutPending = deploymentRolling(ctx, s, ns, env)
	// Surface helm-operator failures from the env CR's status. Pre-
	// v0.9.38 a helm release stuck in pending-upgrade or a chart
	// render error left the env CR with RolloutPending=true and no
	// other signal — users had to `kubectl logs -n kuso-operator …`
	// to find out why their service won't update. Now the failure
	// reason rides back on the same drift response the UI already
	// polls.
	out.HelmReleasePhase, out.HelmError = extractHelmStatus(env.Status)
	return out, nil
}

// compareDeploymentToEnv returns a list of field names that differ
// between the env CR's spec and the actual running pods. Empty slice
// when in sync — i.e. every Running pod's container[0] env + image
// matches the env CR.
//
// We compare against pods, NOT the Deployment's pod template, because
// the template is updated synchronously when helm-operator reconciles
// (within seconds), but the running pod doesn't carry the new value
// until kube finishes a rolling update. The user's mental model is
// "I edited the var, is the running app seeing it yet?" — that's a
// per-pod question. Comparing against the template flagged drift only
// during the brief reconcile window and missed the entire pod-roll
// window, which is when the chip is supposed to say "out of date —
// restart needed".
func compareDeploymentToEnv(ctx context.Context, s *Service, ns string, env kube.KusoEnvironment) []string {
	out := []string{}
	if s.Kube == nil || s.Kube.Clientset == nil {
		return out
	}
	// Live pods first. If at least one Running pod's env doesn't match
	// spec we surface drift; transient mismatch during a roll is
	// exactly what the badge is for. Missing pods (helm-operator
	// hasn't rendered yet) → don't flag drift, RolloutPending covers
	// that.
	podItems, err := s.driftListPods(ctx, ns, env.Name)
	if err != nil || len(podItems) == 0 {
		// Fall through to deployment-template compare so a freshly
		// rendered env without pods yet doesn't false-negative. (Same
		// semantics as before.)
		return compareDeploymentTemplateToEnv(ctx, s, ns, env)
	}
	specEnv := map[string]string{}
	for _, e := range env.Spec.EnvVars {
		if e.ValueFrom != nil {
			specEnv[e.Name] = "<from>"
		} else {
			specEnv[e.Name] = e.Value
		}
	}
	envMismatch := false
	imageMismatch := false
	wantImage := ""
	if env.Spec.Image != nil && env.Spec.Image.Repository != "" && env.Spec.Image.Tag != "" {
		wantImage = env.Spec.Image.Ref()
	}
	// We compare pod contents (env map + image) against the spec —
	// no timestamp gate. The previous "pod older than lastSpecEdit
	// → stale" rule false-positive'd: every successful build's
	// image-promote write bumped lastSpecEdit, and any unrelated
	// later spec edit would flag a brand-new running pod as stale
	// even though kube hadn't decided to roll. Net effect was a
	// sticky "pending restart" badge after a clean redeploy.
	for i := range podItems {
		p := &podItems[i]
		// Skip pods that are terminating — they're the OLD generation
		// being killed, including them would make drift flap during
		// rollouts. Phase==Running + DeletionTimestamp==nil = current.
		// Finished pods too: an old ReplicaSet's pod whose app exited 0 on
		// SIGTERM lingers as Succeeded with the previous image, and read
		// as "image drift → Restart to apply" after every rollback.
		if p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if len(p.Spec.Containers) == 0 {
			continue
		}
		// We used to flag any pod older than lastSpecMutation as stale
		// regardless of its actual contents. That made sense for the
		// "user renamed VAR twice and it now matches" edge case, but
		// it false-positives badly:
		//   1. The build poller patches env.spec.image on every
		//      successful build → bumps lastSpecMutation → the
		//      brand-new pod's creationTimestamp can lag the patch
		//      by a few hundred ms in the wrong direction (clock
		//      skew / observed-vs-applied).
		//   2. Any subsequent unrelated spec write (env var edit
		//      AFTER a build) bumps lastSpecMutation past the
		//      currently-running pod's creation time even though
		//      kube hasn't decided to roll yet.
		// Both produced a sticky "pending restart" chip on a service
		// the user just successfully restarted.
		// The contents compare below is the authoritative signal —
		// if envMap matches and image matches, the pod IS serving
		// the latest spec, regardless of when it was born.
		c := p.Spec.Containers[0]
		podEnv := map[string]string{}
		for _, e := range c.Env {
			if chartSetEnv(e.Name) {
				continue
			}
			if e.ValueFrom != nil {
				podEnv[e.Name] = "<from>"
			} else {
				podEnv[e.Name] = e.Value
			}
		}
		if !reflect.DeepEqual(podEnv, specEnv) {
			envMismatch = true
		}
		if wantImage != "" && c.Image != wantImage {
			imageMismatch = true
		}
	}
	if envMismatch {
		out = append(out, "envVars")
	}
	if imageMismatch {
		out = append(out, "image")
	}
	// replicaCount drift comes off the Deployment, not pods (HPA can
	// scale outside spec; we already exempt that case).
	dep, derr := s.driftGetDeployment(ctx, ns, env.Name)
	if derr == nil && env.Spec.ReplicaCount != nil && dep.Spec.Replicas != nil &&
		int32(env.Spec.ReplicaCountValue()) != *dep.Spec.Replicas {
		// Don't report replica drift when the HPA owns scaling — it moves
		// replicas outside spec by design. HPA ownership is signalled by the
		// env's derived Autoscaling block (nil = static replicas). The old
		// check read `autoscaling.alpha.kubernetes.io/conditions` off the
		// Deployment, but that annotation only ever lands on the HPA object,
		// so it was always "" and this exemption never fired.
		if env.Spec.Autoscaling == nil {
			out = append(out, "replicas")
		}
	}
	return out
}

// chartSetEnv is a variable the kusoenvironment chart adds on its own.
func chartSetEnv(name string) bool {
	return name == "PORT" || name == "HOSTNAME" || name == "KUSO_PUBLIC_ENV"
}

// compareDeploymentTemplateToEnv is the no-pods fallback for
// compareDeploymentToEnv. Same checks against the Deployment's pod
// template — used only when no pods exist yet.
func compareDeploymentTemplateToEnv(ctx context.Context, s *Service, ns string, env kube.KusoEnvironment) []string {
	out := []string{}
	dep, err := s.driftGetDeployment(ctx, ns, env.Name)
	if err != nil {
		return out
	}
	depEnv := map[string]string{}
	for _, c := range dep.Spec.Template.Spec.Containers {
		for _, e := range c.Env {
			if chartSetEnv(e.Name) {
				continue
			}
			if e.ValueFrom != nil {
				depEnv[e.Name] = "<from>"
			} else {
				depEnv[e.Name] = e.Value
			}
		}
		break
	}
	specEnv := map[string]string{}
	for _, e := range env.Spec.EnvVars {
		if e.ValueFrom != nil {
			specEnv[e.Name] = "<from>"
		} else {
			specEnv[e.Name] = e.Value
		}
	}
	if !reflect.DeepEqual(depEnv, specEnv) {
		out = append(out, "envVars")
	}
	if env.Spec.Image != nil && env.Spec.Image.Repository != "" && env.Spec.Image.Tag != "" {
		want := env.Spec.Image.Ref()
		if len(dep.Spec.Template.Spec.Containers) > 0 && dep.Spec.Template.Spec.Containers[0].Image != want {
			out = append(out, "image")
		}
	}
	if env.Spec.ReplicaCount != nil && dep.Spec.Replicas != nil &&
		int32(env.Spec.ReplicaCountValue()) != *dep.Spec.Replicas {
		// HPA-owned scaling is exempt (see the sibling site above); the env's
		// derived Autoscaling block is the correct signal, not the never-set
		// Deployment annotation the old check read.
		if env.Spec.Autoscaling == nil {
			out = append(out, "replicas")
		}
	}
	return out
}

// deploymentRolling reports whether kube is mid-rollout for the env's
// Deployment. True only while .status.observedGeneration lags
// .metadata.generation OR there are unavailable / unupdated replicas
// against the current generation. False on missing Deployment
// (operator may not have rendered yet — that's surfaced elsewhere).
//
// Why this and not helm-operator's status.observedGeneration: the
// helm-operator never sets observedGeneration on the CR itself, so
// the previous check stuck "rolling out…" on permanently for any
// edited env. The Deployment IS standard kube and DOES carry
// observedGeneration, so we get an authoritative rollout signal
// straight from the source.
func deploymentRolling(ctx context.Context, s *Service, ns string, env kube.KusoEnvironment) bool {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return false
	}
	// helm-operator-reconcile-pending check: if kuso-server wrote to
	// the env CR more recently than helm-operator's last managed
	// fields entry, the chart hasn't re-rendered yet and the
	// Deployment still has the old pod template. The rollout will
	// happen as soon as helm-operator catches up (within 1-3s in
	// steady state) — until then, surface RolloutPending so the UI
	// shows "rolling out…" rather than the scary "restart needed"
	// chip. Without this gate the moment between save and
	// reconcile-fire produced a fake "stale && !rolling" window.
	if reconcilePending(env, time.Now()) {
		return true
	}
	dep, err := s.driftGetDeployment(ctx, ns, env.Name)
	if err != nil {
		return false
	}
	if dep.Status.ObservedGeneration < dep.Generation {
		return true
	}
	// UpdatedReplicas == replicas means the new ReplicaSet is fully
	// rolled out. Anything less = old pods still around.
	want := int32(1)
	if dep.Spec.Replicas != nil {
		want = *dep.Spec.Replicas
	}
	if dep.Status.UpdatedReplicas < want {
		return true
	}
	if dep.Status.AvailableReplicas < want {
		return true
	}
	return false
}

// reconcileGrace bounds how long a kuso-server edit with no later
// helm-operator write counts as "reconcile pending". helm-operator only
// writes the env CR when the release changes, so an edit that renders
// identical manifests (e.g. sleep settings, which never reach the pod
// template) leaves no trace; without a bound such an edit pinned
// rolloutPending=true forever.
const reconcileGrace = 2 * time.Minute

// reconcilePending reports whether kuso-server wrote the env CR after
// helm-operator last touched it, recently enough that the operator may
// still be about to re-render the chart.
func reconcilePending(env kube.KusoEnvironment, now time.Time) bool {
	lastEdit := lastSpecMutation(env)
	if lastEdit.IsZero() || !lastEdit.After(lastHelmOperatorMutation(env)) {
		return false
	}
	return now.Sub(lastEdit) < reconcileGrace
}

// lastHelmOperatorMutation returns when helm-operator last wrote to
// the env CR (any field — spec via reconcile, status via observation).
// Used by deploymentRolling to detect "kuso-server wrote since last
// reconcile" so we can flag rolloutPending during the 1-3s helm-op
// reconcile lag.
func lastHelmOperatorMutation(env kube.KusoEnvironment) time.Time {
	var latest time.Time
	for _, mf := range env.ManagedFields {
		if mf.Manager != "helm-operator" {
			continue
		}
		if mf.Time != nil && mf.Time.Time.After(latest) {
			latest = mf.Time.Time
		}
	}
	return latest
}

// lastSpecMutation returns when kuso-server last wrote to the env CR's
// spec, sourced from metadata.managedFields. Falls back to
// metadata.creationTimestamp when no kuso-server entry exists (fresh
// CR before any edit). Used to detect pods that were born before the
// latest spec edit and are therefore stale by definition — even if
// their env-var contents happen to match the current spec (e.g. the
// user renamed a var twice and the second rename matches the first).
//
// We filter on manager == "kuso-server" so helm-operator's status
// updates don't bump the timestamp; only OUR edits to spec count.
// External `kubectl edit` won't show drift either, which matches user
// intent — they didn't save in the UI, they shouldn't see a UI badge.
func lastSpecMutation(env kube.KusoEnvironment) time.Time {
	var latest time.Time
	for _, mf := range env.ManagedFields {
		if mf.Manager != "kuso-server" {
			continue
		}
		if mf.Time != nil && mf.Time.Time.After(latest) {
			latest = mf.Time.Time
		}
	}
	if latest.IsZero() {
		latest = env.CreationTimestamp.Time
	}
	return latest
}

// newestPodCreatedAt returns the creationTimestamp of the youngest
// non-terminating pod in the env. Used to populate
// DriftReport.LastRolloutAt so the UI can show a confirmation banner
// for the first ~60s after a new pod started — that's the window
// where a user who just hit Save and refreshed the page would
// otherwise lose all visual feedback.
//
// Returns zero time when the env has no pods yet.
func newestPodCreatedAt(ctx context.Context, s *Service, ns, envName string) time.Time {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return time.Time{}
	}
	podItems, err := s.driftListPods(ctx, ns, envName)
	if err != nil {
		return time.Time{}
	}
	var newest time.Time
	for i := range podItems {
		p := &podItems[i]
		if p.DeletionTimestamp != nil {
			continue
		}
		if p.CreationTimestamp.Time.After(newest) {
			newest = p.CreationTimestamp.Time
		}
	}
	return newest
}

// envAsleep: scaledown put the env to sleep and nothing woke it yet.
func envAsleep(env *kube.KusoEnvironment) bool {
	return env.Spec.ReplicaCount != nil && *env.Spec.ReplicaCount == 0 && env.Annotations[scaledown.PreSleepReplicasAnnotation] != ""
}

// wakeReplicas is what an env that slept at prior replicas wakes with under
// svc's current scale.
func wakeReplicas(svc *kube.KusoService, prior int) int {
	floor := effectiveScaleMin(svc)
	if a := autoscalingFromScale(svc.Spec.Scale); a != nil {
		return max(floor, min(prior, a.MaxReplicas))
	}
	return floor
}

// envRestingReplicas is the replica count an env holds when it isn't
// asleep. Sleep zeroes replicaCount and stashes the prior count on the
// CR; comparing that 0 against the service's scale flagged every slept
// service as "Pending changes" until it woke.
func envRestingReplicas(env kube.KusoEnvironment) int {
	n := env.Spec.ReplicaCountValue()
	if n != 0 {
		return n
	}
	if prior, err := strconv.Atoi(env.Annotations[scaledown.PreSleepReplicasAnnotation]); err == nil && prior > 0 {
		return prior
	}
	return n
}
