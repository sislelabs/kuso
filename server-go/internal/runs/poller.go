// Runs phase-write poller — watches the Jobs the kusorun helm chart
// renders, observes terminal transitions, and stamps phase
// annotations back onto the KusoRun CR.
//
// Same shape as builds.Poller but smaller in scope: there's no env
// promotion (a run doesn't deploy anything). It keeps the output (see
// output.go) and writes the metadata so the UI / CLI can render "this
// run succeeded" vs "this run failed with <message>".
//
// Leader-gated by the caller (cmd/kuso-server starts the Run inside
// the startSingletons closure). Without that gate, multi-replica
// installs would N-times-patch the same annotation set, which is
// idempotent but wasteful.

package runs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
	"kuso/server/internal/serverstate"
)

// Annotation keys mirror the conventions used in
// internal/runs/runs.go's Create + Cancel paths. Kept here as
// constants so a future helper can reuse them.
const (
	annRunPhase       = "kuso.sislelabs.com/run-phase"
	annRunStartedAt   = "kuso.sislelabs.com/run-started-at"
	annRunCompletedAt = "kuso.sislelabs.com/run-completed-at"
	annRunMessage     = "kuso.sislelabs.com/run-message"

	// labelRunPhase mirrors annRunPhase as a label so the poller can
	// filter terminal runs out before decode. Runs created before the
	// label existed have none and still match nonTerminalRunSelector;
	// the annotation stays the source of truth.
	labelRunPhase = "kuso.sislelabs.com/run-phase"
	// labelRunOwed marks a finished run whose outcome isn't announced yet.
	labelRunOwed           = "kuso.sislelabs.com/run-outcome-owed"
	nonTerminalRunSelector = labelRunPhase + " notin (succeeded,failed,cancelled)"
)

// HeartbeatInterval is the poller's default tick cadence, exported so
// main.go can register runs-poller in the serverstate liveness registry
// at the interval it beats. main.go sets Poller.Interval to this same
// value, and Run falls back to it when Interval is unset.
const HeartbeatInterval = 5 * time.Second

// Poller ticks every Interval, scans every namespace kuso-server
// owns for in-flight KusoRun CRs (phase != terminal), and reconciles
// each against its underlying kube Job.
type Poller struct {
	Svc      *Service
	Interval time.Duration
	Logger   *slog.Logger
	// RunRetention overrides DefaultRunRetention for finished-run GC.
	RunRetention time.Duration

	// owed: finished runs may wait for announceOwed. Starts out unknown, as
	// an earlier leader may have left some.
	owed, owedKnown bool
	// announced: runs whose outcome went out but whose mark is still there.
	announced map[types.UID]bool
}

// Run blocks until ctx is cancelled. Idempotent — multiple calls to
// tick on the same CR re-patch the same annotation set, the no-op
// case is cheap (the merge-patch sees no diff).
func (p *Poller) Run(ctx context.Context) error {
	if p == nil || p.Svc == nil {
		return nil
	}
	interval := p.Interval
	if interval <= 0 {
		interval = HeartbeatInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	// Fire once at boot so a freshly-acquired leader catches up
	// without waiting a full interval.
	if err := p.tick(ctx); err != nil {
		p.logger().Warn("runs poller: initial tick", "err", err)
	}
	// GC rides this leader-only loop so it is covered by the poller's
	// liveness heartbeat; a pass is bounded by runGCBatch deletes.
	lastGC := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			if err := p.tick(ctx); err != nil {
				p.logger().Warn("runs poller: tick", "err", err)
			}
			if now := time.Now(); now.Sub(lastGC) >= runGCInterval {
				lastGC = now
				p.sweepFinishedRuns(ctx, now)
			}
			// Liveness heartbeat: the loop completed an iteration. Stamped
			// even on a tick that logged an error — the goroutine is alive,
			// which is what liveness tracks. A no-op unless this loop was
			// registered (leader-gated in main.go's startSingletons).
			serverstate.LoopHeartbeat(serverstate.LoopRunsPoller)
		}
	}
}

// tick scans every namespace, lists in-flight KusoRun CRs, and
// observes each. ScanNamespaces (on builds.Service) walks the
// project list; we reproduce that locally so this package doesn't
// depend on builds.
func (p *Poller) tick(ctx context.Context) error {
	if p.Svc.Kube == nil {
		return nil
	}
	namespaces := p.scanNamespaces(ctx)
	p.announceOwed(ctx, namespaces)
	for _, ns := range namespaces {
		runs, err := p.Svc.Kube.ListKusoRunsSelector(ctx, ns, nonTerminalRunSelector)
		if err != nil {
			p.logger().Warn("runs poller: list", "ns", ns, "err", err)
			continue
		}
		now := time.Now()
		for i := range runs {
			r := &runs[i]
			if isTerminal(r.Annotations[annRunPhase]) {
				continue
			}
			if r.IsSandbox() && sandboxExpired(r, now) {
				p.expireSandbox(ctx, ns, r)
				continue
			}
			err := p.observe(ctx, ns, r)
			if apierrors.IsNotFound(err) {
				if msg := releaseFailure(r.Status); msg != "" {
					p.failRun(ctx, ns, r, "run job could not be created: "+msg)
					continue
				}
				p.failIfJobLost(ctx, ns, r, time.Now())
				continue
			}
			if err != nil {
				p.logger().Warn("runs poller: observe", "run", r.Name, "ns", ns, "err", err)
			}
		}
	}
	return nil
}

// jobLostGrace is how long past its own timeout a run may have no Job
// before the poller gives up on it.
const jobLostGrace = 30 * time.Minute

// failIfJobLost fails a run whose Job is still missing well past the run's
// timeout: it never rendered, or was removed before the poller saw it
// finish. Such a run stayed non-terminal forever and was never GC'd.
func (p *Poller) failIfJobLost(ctx context.Context, ns string, r *kube.KusoRun, now time.Time) {
	if r.CreationTimestamp.IsZero() {
		return
	}
	limit := time.Duration(r.Spec.TimeoutSeconds)*time.Second + jobLostGrace
	if now.Sub(r.CreationTimestamp.Time) < limit {
		return
	}
	p.failRun(ctx, ns, r, "run job not found: it never started, or was removed before kuso saw it finish")
}

func (p *Poller) failRun(ctx context.Context, ns string, r *kube.KusoRun, msg string) {
	if err := p.markFailed(ctx, ns, r, msg, nil); err != nil {
		if !apierrors.IsConflict(err) {
			p.logger().Warn("runs poller: fail run", "run", r.Name, "ns", ns, "err", err)
		}
		return
	}
	p.emitTerminal(ctx, ns, r, "failed", msg)
}

// releaseFailure is the message of the helm-operator's ReleaseFailed or
// Irreconcilable condition on a run, "" when neither holds. The apiserver
// refusing the Job (a request above its limit) fails the release, and the
// Job never appears.
func releaseFailure(status map[string]any) string {
	conds, _ := status["conditions"].([]any)
	for _, raw := range conds {
		c, ok := raw.(map[string]any)
		if !ok || c["status"] != "True" || c["type"] != "ReleaseFailed" && c["type"] != "Irreconcilable" {
			continue
		}
		if m, _ := c["message"].(string); m != "" {
			return m
		}
		return fmt.Sprint(c["type"])
	}
	return ""
}

// observe reads the Job, decides what to patch, and writes the
// annotations. NotFound on the Job is treated as still-pending —
// the helm-operator's reconcile may not have rendered the Job yet
// (CR was just created). We'll catch it on a subsequent tick.
func (p *Poller) observe(ctx context.Context, ns string, r *kube.KusoRun) error {
	// Shared Job informer when warm; live Get on a miss. The caller
	// treats NotFound as "not rendered yet", so a cold cache must fall
	// through rather than masquerade as NotFound.
	var job *batchv1.Job
	if p.Svc.Kube.Cache != nil {
		if cached, ok := p.Svc.Kube.Cache.GetJob(ns, r.Name); ok {
			job = cached
		}
	}
	if job == nil {
		var err error
		job, err = p.Svc.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, r.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
	}
	if cond := jobTerminalCondition(job); cond != nil {
		pods, perr := p.Svc.runPods(ctx, ns, r.Name)
		phase := "failed"
		if cond.Type == batchv1.JobComplete {
			phase = "succeeded"
		}
		if perr == nil {
			perr = p.Svc.archiveOutput(ctx, ns, r, pods, phase)
		}
		if perr != nil {
			// spec.done deletes the pod, and the output with it.
			if time.Since(cond.LastTransitionTime.Time) < logRetryFor {
				return perr
			}
			p.logger().Warn("runs poller: run output not kept", "run", r.Name, "ns", ns, "err", perr)
		}
		if phase == "succeeded" {
			if err := p.markSucceeded(ctx, ns, r); err != nil {
				return ignoreConflict(err)
			}
			p.emitTerminal(ctx, ns, r, "succeeded", "")
			return nil
		}
		msg, code := failure(r, cond, pods)
		if err := p.markFailed(ctx, ns, r, msg, code); err != nil {
			return ignoreConflict(err)
		}
		p.emitTerminal(ctx, ns, r, "failed", msg)
		return nil
	}
	// A timed-out Job deletes its pod before it turns Failed, so its output
	// has to be read now.
	if jobEnding(job) {
		pods, err := p.Svc.runPods(ctx, ns, r.Name)
		if err == nil {
			err = p.Svc.archiveOutput(ctx, ns, r, pods, "failed")
		}
		if err != nil {
			p.logger().Warn("runs poller: output of ending run not kept", "run", r.Name, "ns", ns, "err", err)
		}
		return nil
	}
	// Job exists but isn't terminal yet. Promote phase=pending →
	// phase=running once the Job has any active pod so the UI
	// distinguishes "waiting for helm-operator" from "actually
	// executing." Idempotent: if we already wrote running, the
	// merge-patch is a no-op.
	if job.Status.Active == 0 {
		return nil
	}
	issue, err := p.Svc.waitingIssue(ctx, ns, r.Name)
	if err != nil {
		return err
	}
	if issue != "" {
		if r.Annotations[annRunPhase] == "pending" && r.Annotations[annRunMessage] == issue {
			return nil
		}
		return ignoreConflict(p.markLive(ctx, ns, r, "pending", issue))
	}
	if r.Annotations[annRunPhase] != "running" || r.Annotations[annRunMessage] != "" {
		if err := p.markLive(ctx, ns, r, "running", ""); err != nil {
			return ignoreConflict(err)
		}
		// The clone is done once the sandbox container runs.
		if r.IsSandbox() && r.Spec.Sandbox != nil && r.Spec.Sandbox.Repo != nil && r.Spec.Sandbox.Repo.Private {
			p.Svc.dropGitToken(ctx, ns, r.Name)
		}
	}
	return nil
}

// emitTerminal fires a succeeded/failed notify event on terminal
// transition. Idempotency note: the markSucceeded/markFailed patch
// runs BEFORE we get here, so a duplicate observe-on-already-done
// run is filtered out by the isTerminal check in tick() the next
// time around. But within a single observe call we'd double-emit
// without this gate — the kube call to get the Job doesn't see the
// annotation we're about to write. So we read the pre-write phase
// annotation from r (the cached snapshot) and only emit when it
// was non-terminal at the start of the observe call.
func (p *Poller) emitTerminal(ctx context.Context, ns string, r *kube.KusoRun, kind, message string) {
	if p.Svc == nil || p.Svc.Notifier == nil || r.IsSandbox() {
		return
	}
	prev := r.Annotations[annRunPhase]
	if prev == "succeeded" || prev == "failed" || prev == "cancelled" {
		return
	}
	p.announce(ctx, ns, r, kind, message)
}

// announce emits a run's outcome and takes the owed mark off it. While the
// event can't be recorded the mark stays, and announceOwed tries again.
func (p *Poller) announce(ctx context.Context, ns string, r *kube.KusoRun, kind, message string) {
	if !p.announced[r.UID] {
		if err := p.Svc.Notifier.Emit(RunEvent{
			Kind:       kind,
			Project:    r.Spec.Project,
			Service:    serviceShort(r.Spec.Project, r.Spec.Service),
			Env:        r.Annotations[AnnRunEnvLabel],
			RunName:    r.Name,
			Command:    ShownCommand(r),
			UserName:   r.Spec.TriggeredByUser,
			Message:    message,
			DurationMs: computeRunDurationMs(r.Annotations),
		}); err != nil {
			p.logger().Warn("runs poller: notify", "run", r.Name, "ns", ns, "err", err)
			p.owed = true
			return
		}
	}
	if p.clearOwed(ctx, ns, r.Name) {
		delete(p.announced, r.UID)
		return
	}
	if p.announced == nil {
		p.announced = map[types.UID]bool{}
	}
	p.announced[r.UID], p.owed = true, true
}

func (p *Poller) clearOwed(ctx context.Context, ns, name string) bool {
	if err := p.patch(ctx, ns, name, fmt.Sprintf(`{"metadata":{"labels":{%q:null}}}`, labelRunOwed)); err != nil && !apierrors.IsNotFound(err) {
		p.logger().Warn("runs poller: record notified", "run", name, "ns", ns, "err", err)
		return false
	}
	return true
}

// owedMaxAge: an outcome older than this is nobody's news any more.
const owedMaxAge = 24 * time.Hour

// announceOwed emits the outcomes that couldn't be recorded when their run
// finished. Runs from before the mark existed carry none.
func (p *Poller) announceOwed(ctx context.Context, namespaces []string) {
	if p.Svc.Notifier == nil || p.owedKnown && !p.owed {
		return
	}
	p.owed, p.owedKnown = false, true
	for _, ns := range namespaces {
		runs, err := p.Svc.Kube.ListKusoRunsSelector(ctx, ns, labelRunOwed)
		if err != nil {
			p.logger().Warn("runs poller: list unannounced", "ns", ns, "err", err)
			p.owedKnown = false
			continue
		}
		for i := range runs {
			r := &runs[i]
			phase := r.Annotations[annRunPhase]
			at, err := time.Parse(time.RFC3339, r.Annotations[annRunCompletedAt])
			if phase != "succeeded" && phase != "failed" || err != nil || time.Since(at) > owedMaxAge {
				p.clearOwed(ctx, ns, r.Name)
				continue
			}
			p.announce(ctx, ns, r, phase, r.Annotations[annRunMessage])
		}
	}
}

// computeRunDurationMs reads start + completed timestamps off the
// CR's annotations and returns the wall-clock duration in ms. Zero
// when either stamp is missing (a run that failed before the pod
// even started). Mirrors builds.buildDurationMs.
func computeRunDurationMs(annos map[string]string) int64 {
	start := annos[annRunStartedAt]
	// completedAt is what markSucceeded/markFailed wrote — but that
	// patch went out before this function was called and the cached
	// r.Annotations doesn't reflect it. Use "now" as the close-off
	// approximation; within sub-second of the actual write so the
	// duration reads honestly.
	if start == "" {
		return 0
	}
	startT, err := time.Parse(time.RFC3339, start)
	if err != nil {
		return 0
	}
	if at, err := time.Parse(time.RFC3339, annos[annRunCompletedAt]); err == nil {
		return at.Sub(startT).Milliseconds()
	}
	return time.Since(startT).Milliseconds()
}

// serviceShort strips the project prefix off the CR-name-shape
// service field so the notify card shows "web" not "alpha-web".
// Mirrors builds.short logic.
func serviceShort(project, fqn string) string {
	prefix := project + "-"
	if len(fqn) > len(prefix) && fqn[:len(prefix)] == prefix {
		return fqn[len(prefix):]
	}
	return fqn
}

// jobTerminalCondition is a tiny local copy of builds.completedCondition.
// We don't import builds to avoid a layering inversion (builds + runs
// are siblings under server-go/internal; either could conceivably
// pull on the other later, and a shared util is the right place to
// hoist this if it grows).
func jobTerminalCondition(j *batchv1.Job) *batchv1.JobCondition {
	for i := range j.Status.Conditions {
		c := &j.Status.Conditions[i]
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == "True" {
			return c
		}
	}
	return nil
}

// jobEnding reports a Job that has failed but is still removing its pods.
func jobEnding(j *batchv1.Job) bool {
	for i := range j.Status.Conditions {
		if c := &j.Status.Conditions[i]; c.Type == batchv1.JobFailureTarget && c.Status == "True" {
			return true
		}
	}
	return false
}

// isTerminal reports whether a phase annotation means "no more
// observations needed." We skip these in the poller's hot path so a
// long-lived install doesn't re-scan thousands of historical runs
// every tick.
func isTerminal(phase string) bool {
	switch phase {
	case "succeeded", "failed", "cancelled":
		return true
	}
	return false
}

// markSucceeded stamps phase=succeeded + completedAt on the CR and
// flips spec.done so the helm chart renders zero objects on the
// next reconcile. Same shape the builds path uses; without
// spec.done, an operator restart's initial cache sync would
// re-install the helm release and resurrect the (already-finished)
// Job. Idempotent.
func (p *Poller) markSucceeded(ctx context.Context, ns string, r *kube.KusoRun) error {
	now := time.Now().UTC().Format(time.RFC3339)
	return p.patchRun(ctx, ns, r, "succeeded", map[string]any{
		annRunPhase: "succeeded", annRunCompletedAt: now, annRunExitCode: "0", annRunMessage: nil,
	}, true)
}

// markFailed stamps phase=failed + message + completedAt + spec.done.
// The message comes from the Job's terminal condition; user-facing
// surfaces (UI run list, CLI `kuso run get`) render it verbatim.
func (p *Poller) markFailed(ctx context.Context, ns string, r *kube.KusoRun, msg string, exitCode *int32) error {
	ann := map[string]any{
		annRunPhase:       "failed",
		annRunCompletedAt: time.Now().UTC().Format(time.RFC3339),
		annRunMessage:     msg,
	}
	if exitCode != nil {
		ann[annRunExitCode] = strconv.Itoa(int(*exitCode))
	}
	return p.patchRun(ctx, ns, r, "failed", ann, true)
}

// markLive writes a non-terminal phase: running once the container runs,
// pending with the reason while something keeps it from starting.
func (p *Poller) markLive(ctx context.Context, ns string, r *kube.KusoRun, phase, msg string) error {
	ann := map[string]any{annRunPhase: phase, annRunMessage: nil}
	if msg != "" {
		ann[annRunMessage] = msg
	}
	return p.patchRun(ctx, ns, r, phase, ann, false)
}

// patchRun writes a phase with its annotations, conditional on the
// resourceVersion r was read at. The message is JSON-encoded, not %q:
// runtime errors carry bytes Go quoting turns into invalid JSON.
func (p *Poller) patchRun(ctx context.Context, ns string, r *kube.KusoRun, phase string, ann map[string]any, done bool) error {
	labels := map[string]any{labelRunPhase: phase}
	body := map[string]any{"metadata": map[string]any{
		"resourceVersion": r.ResourceVersion,
		"labels":          labels,
		"annotations":     ann,
	}}
	if done {
		if p.Svc.Notifier != nil && !r.IsSandbox() {
			labels[labelRunOwed] = "true"
		}
		body["spec"] = blankedSpec(r)
		ann[annInputs] = inputsCleared
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode run patch: %w", err)
	}
	if err := p.patch(ctx, ns, r.Name, string(raw)); err != nil || !done {
		return err
	}
	if err := p.Svc.dropInputs(ctx, ns, r.Name); err != nil {
		p.logger().Warn("runs poller: finished", "run", r.Name, "ns", ns, "err", err)
	}
	return nil
}

// ignoreConflict drops the 409 a poller write gets when the run changed
// after it was listed, typically a Cancel that landed in between. The
// resourceVersion in every poller patch makes it fail instead of
// overwriting "cancelled"; the next tick re-reads the run.
func ignoreConflict(err error) error {
	if apierrors.IsConflict(err) {
		return nil
	}
	return err
}

// patch is the merge-patch helper. Uses application/merge-patch+json
// (RFC 7396) so the keys in the patch get UNIONED with the CR's
// existing annotations + spec, not replaced. types.MergePatchType
// is the canonical constant.
func (p *Poller) patch(ctx context.Context, ns, name, patch string) error {
	_, err := p.Svc.Kube.Dynamic.
		Resource(kube.GVRRuns).
		Namespace(ns).
		Patch(ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	return err
}

// scanNamespaces returns every namespace this poller should walk:
// the home Namespace plus every distinct spec.namespace declared
// by a KusoProject. Same logic as builds.Service.ScanNamespaces;
// duplicated here to keep the runs package independent of builds.
func (p *Poller) scanNamespaces(ctx context.Context) []string {
	out := []string{p.Svc.Namespace}
	seen := map[string]bool{p.Svc.Namespace: true}
	projects, err := p.Svc.Kube.ListKusoProjects(ctx, p.Svc.Namespace)
	if err != nil {
		return out
	}
	for _, prj := range projects {
		ns := prj.Spec.Namespace
		if ns == "" || seen[ns] {
			continue
		}
		seen[ns] = true
		out = append(out, ns)
	}
	return out
}

func (p *Poller) logger() *slog.Logger {
	if p.Logger != nil {
		return p.Logger
	}
	return slog.Default()
}
