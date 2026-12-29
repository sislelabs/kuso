package projects

// Unified per-environment service-state rollup.
//
// "Build succeeded, pod crashlooping" used to have no single answer:
// internal/status covers versions + instance health, builds/latest is
// build-only, and env.status.phase is a coarse deployment view — users
// had to correlate deployments against pods themselves. This file
// derives ONE state per environment from data the describe path
// already holds, so `kuso status`, the dashboard cards, and the
// service overlay can all answer "is my app up?" in one place.
//
// Wire contract (ADDITIVE — never rename/remove existing fields):
//
//	env.status.state       one of the state* constants below
//	env.status.stateDetail short human reason for the state
//
// The fields flow through everything that serializes environments from
// listEnvsForProjectWithServices: GET /api/projects/{p} (describe),
// GET /api/projects/summary (reuses Describe), and GET
// /api/projects/{p}/envs.
//
// No-N+1 discipline: every input is either already computed by
// populateLiveStatus (deployment replica counts from the informer),
// read from the env spec, served by the shared informer caches (pods,
// builds — in-memory slice filters, not apiserver calls), or absent —
// in which case the state degrades to what IS known instead of
// issuing a fresh kube round-trip. The one builds list per describe
// call is informer-served (kube/crds.go list[T]).
import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/podreason"
	"kuso/server/internal/rollout"
	"kuso/server/internal/scaledown"
)

// Service-state enum. Strings cross the wire (web badge, CLI table,
// JSON consumers) so spellings are frozen — add new states, never
// reword existing ones.
const (
	stateRunning        = "running"         // desired replicas all ready
	stateDegraded       = "degraded"        // some (but not all) replicas ready
	stateCrashLooping   = "crashlooping"    // CrashLoopBackOff / restart storm
	stateDeploying      = "deploying"       // rollout in progress
	stateBuilding       = "building"        // active build for this env
	stateBuildFailed    = "build_failed"    // latest build failed, nothing healthy serving
	stateReleaseFailed  = "release_failed"  // release hook failed (last green keeps serving BY DESIGN)
	stateSleeping       = "sleeping"        // scaled to zero by the sleep controller
	stateStopped        = "stopped"         // deliberately down (kuso stop, or scaled to 0)
	stateNoImage        = "no_image"        // never built / no image ever deployed
	stateStuck          = "stuck"           // pods can't start: unschedulable, image pull, bad config, or rollout stalled >10m
	stateRolloutFailing = "rollout_failing" // the new version's pods fail while the previous version keeps serving
	stateUnknown        = "unknown"         // not enough data to say
	stateDeleting       = "deleting"        // deletion requested; finalizers still hold the CR
)

// deletionStuckAfter is when a deletion still held by finalizers is called
// blocked rather than in progress.
const deletionStuckAfter = 5 * time.Minute

// envStateInput is the pure input set for deriveEnvState. Kept flat
// and kube-free so the derivation is trivially table-testable.
type envStateInput struct {
	// DeletingFor is how long ago the env's deletion was requested;
	// Finalizers are what still hold it. Zero = not being deleted.
	DeletingFor time.Duration
	Deleting    bool
	Finalizers  []string
	// Stopped is env.spec.stopped — the explicit hard stop.
	Stopped bool
	// VolumeHold: stopped by kuso while a volume is backed up or restored.
	VolumeHold bool
	// SleepMarked: the env is (or recently was) under sleep control —
	// spec.sleep.enabled, or scaledown's pre-sleep-replicas annotation.
	SleepMarked bool
	// HasImage: an image has ever been stamped on this env (spec.image
	// or spec.pendingImage with a repository). False = never deployed.
	HasImage bool
	// HasReplicaInfo: populateLiveStatus found the backing Deployment.
	HasReplicaInfo          bool
	Desired, Ready, Updated int32
	// CrashLooping + CrashDetail come from the pod informer scan.
	CrashLooping bool
	CrashDetail  string
	// ReleaseHook: the release hook of a deployed image failed, so the
	// image is held back (ReleaseHookFailure). Image deploys have no build
	// record to say so.
	ReleaseHook string
	// Stuck is the worst pod issue podreason found (nil = none).
	Stuck *podreason.Issue
	// Placing is why no node has room for a pod that still has time to find
	// one.
	Placing string
	// PortHint: a new pod runs while its port doesn't answer (podreason
	// .NotListening), not long enough to be stuck.
	PortHint string
	// Rollout: the Deployment is mid-way between two ReplicaSets
	// (analyzeRollout over the same pod snapshot).
	Rollout rollout.Facts
	// BuildPhase is the latest branch-matching, non-dry-run build's
	// phase ("" = no build known — includes builds older than the 24h
	// CR retention window; see populateRollupState).
	BuildPhase string
}

// deriveEnvState maps the input to (state, stateDetail). The detail never
// restates the state ("build_failed" + "nothing is running"): clients
// render it after the state's own label.
//
// Precedence, first match wins — pinned by TestDeriveEnvState:
//
//  0. deleting       — a deletion was requested; nothing else about the
//     env matters any more.
//  1. stopped        — spec.stopped is an explicit operator decision;
//     it outranks everything, including a build in
//     flight (matches the canvas hard-stop override).
//  2. building       — an active build means the user just pushed;
//     "we see it" beats reporting a crashloop the
//     new build may be about to fix.
//  3. no_image group — an env that never deployed can't be running:
//     latest build failed → build_failed; release
//     hook failed → release_failed; else no_image.
//  4. sleeping       — scale-to-zero by the sleep controller is
//     healthy-idle, not an outage.
//     4b. rollout_failing — the new ReplicaSet's pods fail (health check,
//     crash, image pull, config) while an older ReplicaSet's
//     pods still serve. Outranks crashlooping/stuck: those
//     describe the new pod, but the service is up on the
//     previous version and the fix is the change, not the pod.
//  5. crashlooping   — pod-level truth beats deployment arithmetic:
//     a crashlooping pod often still counts toward
//     "updated" and can flap ready.
//     5b. stuck        — a pod can't start (unschedulable, image pull,
//     bad config) or a rollout has been pending past
//     podreason.StallAfter; stateDetail is the human
//     reason, status.stuck carries the raw facts.
//  6. release_failed — the release-hook gate held promotion; state
//     is release_failed even while the last green
//     image keeps serving (that serving is BY
//     DESIGN and the detail says so). A later change
//     that is still rolling out comes first.
//  7. unknown        — no deployment info; can't reason further.
//  8. deploying      — desired==0 without stop or sleep markers: a start
//     the Deployment hasn't caught up with.
//  9. build_failed   — latest build failed AND nothing ready. When
//     last-green replicas ARE serving, the state
//     stays running/degraded/deploying below with a
//     "latest build failed" note in the detail
//     (last-green semantics: green is what's live).
//  10. deploying      — ready==0 or updated<desired: rollout in
//     progress.
//  11. degraded       — some but not all replicas ready.
//  12. running        — all desired replicas ready.
func deriveEnvState(in envStateInput) (string, string) {
	if in.Deleting {
		if in.DeletingFor >= deletionStuckAfter && len(in.Finalizers) > 0 {
			return stateDeleting, fmt.Sprintf("deletion blocked by finalizer %s for %s", strings.Join(in.Finalizers, ", "), in.DeletingFor.Truncate(time.Minute))
		}
		return stateDeleting, "being deleted"
	}
	if in.VolumeHold {
		return stateStopped, "stopped while a volume backup or restore runs; kuso starts it again afterwards"
	}
	if in.Stopped {
		return stateStopped, "stopped via kuso stop; will not wake on traffic"
	}
	switch in.BuildPhase {
	case "queued", "pending", "running":
		if in.Ready > 0 {
			return stateBuilding, "build " + in.BuildPhase + "; current version still serving"
		}
		return stateBuilding, "build " + in.BuildPhase
	}
	if !in.HasImage {
		switch in.BuildPhase {
		case "failed":
			return stateBuildFailed, "no image has ever deployed"
		case "release-failed":
			return stateReleaseFailed, "no image has ever deployed"
		}
		return stateNoImage, "no image built yet — waiting for the first build"
	}
	if in.SleepMarked && in.Ready == 0 && (!in.HasReplicaInfo || in.Desired == 0) {
		return stateSleeping, "scaled to zero by sleep; wakes on the next request"
	}
	if in.Rollout.Failing && in.Rollout.PreviousServing && in.Ready > 0 {
		return stateRolloutFailing, in.Rollout.Cause + "; the previous version is still serving"
	}
	if in.CrashLooping {
		if in.CrashDetail != "" {
			return stateCrashLooping, in.CrashDetail
		}
		return stateCrashLooping, "keeps crashing"
	}
	if in.Stuck != nil && in.Stuck.Kind != podreason.KindCrashLoop {
		if in.Ready > 0 {
			return stateStuck, in.Stuck.Summary + "; the previous version is still serving"
		}
		return stateStuck, in.Stuck.Summary
	}
	if in.ReleaseHook != "" {
		if in.Ready > 0 {
			return stateReleaseFailed, in.ReleaseHook
		}
		return stateReleaseFailed, strings.TrimSuffix(in.ReleaseHook, "; the previous image keeps serving") + "; no replicas are ready"
	}
	// A change made after the failed build still rolls out; until it has,
	// that is what the state is about.
	rolling := in.HasReplicaInfo && (in.Rollout.InFlight || in.Updated < in.Desired)
	if in.BuildPhase == "release-failed" && !rolling {
		if in.Ready > 0 {
			return stateReleaseFailed, "last green build still serving"
		}
		return stateReleaseFailed, "no replicas are ready"
	}
	// lastBuildFailed note: when the latest build failed but last-green
	// replicas are still serving, the state stays runtime-derived and
	// the failure travels in the detail (see precedence 9).
	failedNote := ""
	switch in.BuildPhase {
	case "failed":
		failedNote = "latest build failed; "
	case "release-failed":
		failedNote = "release hook of the latest build failed; "
	}
	if !in.HasReplicaInfo {
		if failedNote != "" {
			return stateUnknown, "latest build failed; live replica state unknown"
		}
		return stateUnknown, ""
	}
	if in.Desired == 0 {
		// Neither stopped nor asleep (both handled above): kuso asked for
		// replicas and the Deployment hasn't caught up. This read
		// "Stopped" for ~10 s on a first deploy and failed start --wait.
		return stateDeploying, "starting: no replica requested yet"
	}
	if in.Ready == 0 {
		if in.BuildPhase == "failed" && !rolling {
			return stateBuildFailed, "nothing is running"
		}
		if in.PortHint != "" {
			return stateDeploying, in.PortHint
		}
		return stateDeploying, fmt.Sprintf("%s0/%d replicas ready — rollout in progress", failedNote, in.Desired)
	}
	// Old pods still around next to fully-updated new ones (or a change
	// the operator hasn't applied yet): the deployment arithmetic says
	// done, but the previous version hasn't been replaced.
	if in.Rollout.InFlight && in.Updated >= in.Desired {
		return stateDeploying, failedNote + rollingOutDetail(in.Rollout)
	}
	if in.Updated < in.Desired {
		return stateDeploying, fmt.Sprintf("%srolling out — %d/%d replicas updated", failedNote, in.Updated, in.Desired)
	}
	if in.Ready < in.Desired {
		return stateDegraded, fmt.Sprintf("%s%d/%d replicas ready", failedNote, in.Ready, in.Desired)
	}
	if failedNote != "" {
		return stateRunning, "running on last green build; latest build failed"
	}
	return stateRunning, fmt.Sprintf("%d/%d replicas ready", in.Ready, in.Desired)
}

// rollingOutDetail names the versions when the pods say which they are:
// "rolling out v2 — the previous version (v1) is serving until …".
func rollingOutDetail(f rollout.Facts) string {
	what, prev := "rolling out", "the previous version"
	if t := rollout.ImageTag(f.NewImage); t != "" {
		what += " " + t
	}
	if t := rollout.ImageTag(f.PreviousImage); t != "" {
		prev += " (" + t + ")"
	}
	return what + " — " + prev + " is serving until the new one is ready"
}

// crashLoopSignal scans an env's pods (informer-served snapshot) for
// crashloop evidence: a container waiting in CrashLoopBackOff, or a
// restart storm (>=3 restarts, not ready, last exit within 10 min —
// catches the window where kubelet is between backoffs and the
// waiting reason is momentarily absent). Terminating pods and
// completed Job pods (release hooks share the instance label) are
// skipped. Pure function — table-tested alongside deriveEnvState.
func crashLoopSignal(pods []*corev1.Pod) (bool, string, string) {
	const (
		stormRestarts = 3
		stormWindow   = 10 * time.Minute
	)
	for _, p := range pods {
		if p == nil || p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded {
			continue
		}
		for i := range p.Status.ContainerStatuses {
			cs := &p.Status.ContainerStatuses[i]
			// People read this line: plain words, the raw state is in
			// the pod list.
			if w := cs.State.Waiting; w != nil && w.Reason == "CrashLoopBackOff" {
				if t := cs.LastTerminationState.Terminated; t != nil {
					return true, fmt.Sprintf("crashes on start, exit code %d (restarted %d times)", t.ExitCode, cs.RestartCount), p.Name
				}
				return true, fmt.Sprintf("crashes on start (restarted %d times)", cs.RestartCount), p.Name
			}
			if cs.Ready || cs.RestartCount < stormRestarts {
				continue
			}
			if t := cs.LastTerminationState.Terminated; t != nil && time.Since(t.FinishedAt.Time) < stormWindow {
				return true, fmt.Sprintf("keeps restarting, exit code %d (restarted %d times)", t.ExitCode, cs.RestartCount), p.Name
			}
		}
	}
	return false, "", ""
}

// buildsByService lists the project's live build CRs ONCE per describe
// call (informer-served — a warm cache makes this a slice filter, not
// an apiserver LIST) and groups them by service FQN, newest first
// (creationTimestamp desc, name desc on ties — same ordering contract
// as builds.Service.List). Best-effort: any error returns nil and the
// state derivation simply proceeds without build knowledge.
//
// Honest limitation: build CRs live ~24h before the retention sweep
// archives them to Postgres. A build older than that is invisible
// here (reading the archive would add a DB query per describe), so a
// day-old failed build reads as "no build known" — which is fine:
// if last-green is serving the state is running anyway, and a
// never-deployed env still reads no_image.
func (s *Service) buildsByService(ctx context.Context, ns, project string) map[string][]kube.KusoBuild {
	if s.Kube == nil {
		return nil
	}
	raw, err := s.Kube.ListKusoBuildsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil || len(raw) == 0 {
		return nil
	}
	sort.SliceStable(raw, func(i, j int) bool {
		ti, tj := raw[i].CreationTimestamp, raw[j].CreationTimestamp
		if !ti.Equal(&tj) {
			return tj.Before(&ti)
		}
		return raw[i].Name > raw[j].Name
	})
	out := make(map[string][]kube.KusoBuild)
	for i := range raw {
		out[raw[i].Spec.Service] = append(out[raw[i].Spec.Service], raw[i])
	}
	return out
}

// latestBuildFor picks the newest non-dry-run build relevant to this
// env: branch must match env.spec.branch when both are set (mirrors
// the builds/latest handler's env-aware filter — a staging push must
// not repaint production). Dry-runs never promote, so they carry no
// state signal. nil = no build known.
func latestBuildFor(e *kube.KusoEnvironment, svcBuilds []kube.KusoBuild) *kube.KusoBuild {
	for i := range svcBuilds {
		b := &svcBuilds[i]
		if b.Spec.DryRun {
			continue
		}
		if e.Spec.Branch != "" && b.Spec.Branch != "" && b.Spec.Branch != e.Spec.Branch {
			continue
		}
		return b
	}
	return nil
}

// populateRollupState stamps status.state + status.stateDetail on the
// env. Called from listEnvsForProjectWithServices AFTER
// populateLiveStatus so the replica counts it already computed (and
// stored on status.replicas) are reused rather than re-fetched.
// Pod-level crashloop evidence comes from the shared pod informer
// only — a cold cache degrades to "no pod knowledge", it never falls
// back to a live LIST (that would reintroduce the per-env N+1 the
// describe path was scrubbed of).
func (s *Service) populateRollupState(ctx context.Context, ns string, e *kube.KusoEnvironment, buildsBySvc map[string][]kube.KusoBuild) {
	if e.Status == nil {
		e.Status = map[string]any{}
	}
	in := envStateInput{
		Deleting:   e.DeletionTimestamp != nil,
		Finalizers: e.Finalizers,
		Stopped:    e.Spec.Stopped,
		VolumeHold: e.Annotations[kube.AnnVolumeHold] != "",
		SleepMarked: (e.Spec.Sleep != nil && e.Spec.Sleep.Enabled) ||
			e.Annotations[scaledown.PreSleepReplicasAnnotation] != "",
		HasImage: (e.Spec.Image != nil && e.Spec.Image.Repository != "") ||
			(e.Spec.PendingImage != nil && e.Spec.PendingImage.Repository != ""),
		ReleaseHook: ReleaseHookFailure(e),
	}
	if e.DeletionTimestamp != nil {
		in.DeletingFor = time.Since(e.DeletionTimestamp.Time)
	}
	if r, ok := e.Status["replicas"].(map[string]any); ok {
		if v, ok := statusInt32(r, "desired"); ok {
			in.HasReplicaInfo = true
			in.Desired = v
		}
		if v, ok := statusInt32(r, "ready"); ok {
			in.Ready = v
		}
		if v, ok := statusInt32(r, "updated"); ok {
			in.Updated = v
		}
	}
	if b := latestBuildFor(e, buildsBySvc[e.Spec.Service]); b != nil {
		in.BuildPhase = builds.Phase(b)
	}
	crashPod := ""
	if s.Kube != nil && s.Kube.Cache != nil {
		dep, _ := s.Kube.Cache.GetDeployment(ns, e.Name)
		if pods, ok := s.Kube.Cache.ListPodsByInstance(ns, e.Name); ok {
			current := rollout.CurrentPods(pods)
			in.CrashLooping, in.CrashDetail, crashPod = crashLoopSignal(current)
			in.Stuck = podreason.Worst(current, time.Now())
			if in.Stuck.AwaitingPlacement(time.Now()) {
				in.Placing, in.Stuck = in.Stuck.Summary, nil
			}
			in.Rollout = rollout.Analyze(pods, e.Spec.Healthcheck, rollout.DeadlineExceeded(dep), time.Now())
			if w, pod := portWait(current, time.Now()); w != nil {
				listening := s.podListeningPort(ctx, ns, pod)
				in.PortHint = w.Summary(listening)
				e.Status["notListening"] = notListeningStatus(w, listening)
				if in.Stuck != nil && in.Stuck.Kind == podreason.KindNotListening {
					in.Stuck.Summary = in.PortHint
				}
				if in.Rollout.Kind == rollout.KindNotListening {
					in.Rollout.Cause = "the new version runs but " + strings.TrimPrefix(in.PortHint, "The app is running but ")
				}
			}
		}
		// The env already asks for a new image but the operator hasn't
		// rendered it into the Deployment: every pod is still the old
		// version, so this is a rollout in flight, not "running" the new tag.
		if !in.Rollout.InFlight && e.Spec.Image != nil && e.Spec.Image.Repository != "" {
			want := e.Spec.Image.Ref()
			if cur, pending := rollout.PendingApply(dep, want); pending {
				in.Rollout = rollout.Facts{InFlight: true, PreviousServing: in.Ready > 0, NewImage: want, PreviousImage: cur}
			}
		}
	}
	// An app that exits non-zero on SIGTERM reads as a crash; the kubelet's
	// Killing event says its liveness check stopped it.
	if livenessOn(&e.Spec) {
		if in.Rollout.Failing && in.Rollout.Kind == rollout.KindCrash && s.livenessKilled(ctx, ns, in.Rollout.NewPod) {
			in.Rollout.Kind, in.Rollout.Cause = rollout.KindHealthcheck, rollout.LivenessCause("the new version", livenessPathOf(&e.Spec))
		}
		if in.CrashLooping && s.livenessKilled(ctx, ns, crashPod) {
			in.CrashDetail = rollout.LivenessCause("it", livenessPathOf(&e.Spec))
		}
	}
	probe := ""
	if in.Rollout.Failing && in.Rollout.Kind == rollout.KindHealthcheck && hcPathOf(&e.Spec) != "" {
		if probe = s.probeFailure(ctx, ns, in.Rollout.NewPod); probe != "" {
			in.Rollout.Cause = fmt.Sprintf("the new version fails its health check (GET %s → %s)", e.Spec.Healthcheck.Path, probe)
		}
	}
	if in.Rollout.Failing && in.Rollout.Kind == rollout.KindImagePull && in.Rollout.PullCause == "" {
		if c := s.pullFailure(ctx, ns, in.Rollout.NewPod); c != "" {
			in.Rollout.PullCause = c
			in.Rollout.Cause = rollout.PullFailureCause(c, in.Rollout.NewImage)
		}
	}
	state, detail := deriveEnvState(in)
	if in.Placing != "" && state == stateDeploying {
		detail = "waiting for a node: " + in.Placing
	}
	if state == stateRolloutFailing || (state == stateDeploying && in.Rollout.InFlight) {
		hcPath := ""
		if e.Spec.Healthcheck != nil {
			hcPath = e.Spec.Healthcheck.Path
		}
		e.Status["rollout"] = rolloutStatus(in.Rollout, hcPath, probe)
	}
	e.Status["state"] = state
	if detail != "" {
		e.Status["stateDetail"] = detail
	}
	if state == stateStuck && in.Stuck != nil {
		pull := ""
		if in.Stuck.Kind == podreason.KindImagePull {
			if pull = rollout.PullCause(in.Stuck.Message); pull == "" {
				pull = s.pullFailure(ctx, ns, in.Stuck.Pod)
			}
		}
		e.Status["stuck"] = stuckStatus(in.Stuck, pull)
	}
}

// statusInt32 reads a numeric value out of the status.replicas map.
// In-process the values are int32 (populateLiveStatus writes them
// straight from the Deployment status), but tolerate the other
// numeric shapes a JSON round-trip or a test fixture may produce.
func statusInt32(m map[string]any, key string) (int32, bool) {
	switch n := m[key].(type) {
	case int32:
		return n, true
	case int:
		return int32(n), true
	case int64:
		return int32(n), true
	case float64:
		return int32(n), true
	}
	return 0, false
}

// stuckStatus is the wire shape of status.stuck (additive):
// {reason: podreason kind, summary, message: raw scheduler/kubelet
// text, since: RFC3339, pullCause: rollout.Pull* for an image pull}.
func stuckStatus(is *podreason.Issue, pullCause string) map[string]any {
	out := map[string]any{"reason": is.Kind, "summary": is.Summary}
	if pullCause != "" {
		out["pullCause"] = pullCause
	}
	if is.Message != "" {
		out["message"] = is.Message
	}
	if !is.Since.IsZero() {
		out["since"] = is.Since.UTC().Format(time.RFC3339)
	}
	return out
}
