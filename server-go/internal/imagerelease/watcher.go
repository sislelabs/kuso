// Package imagerelease runs the pre-deploy release hook (migrations) for
// runtime=image services, which skip the build pipeline and so are never
// seen by the build poller's release path. It reconciles KusoEnvironments
// carrying a withheld spec.pendingImage: it runs the release Job against
// that image and, on success, promotes pendingImage→image (the chart then
// scales the held-at-0 pod up onto the migrated image). On failure the
// image stays withheld and the failure is surfaced.
package imagerelease

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/releaserun"
	"kuso/server/internal/serverstate"
)

// DefaultTickInterval is the watcher's tick cadence when Watcher.Tick is
// unset. Exported so main.go can register imagerelease in the serverstate
// liveness registry at the cadence it beats. main.go leaves Tick unset, so
// this is the effective interval.
const DefaultTickInterval = 15 * time.Second

// releaseTimeout bounds one detached release run: the hook's own timeout,
// and an hour for what runs around it (a rehearsal, a pre-deploy snapshot).
// A backstop against a wedged goroutine, not the primary timeout.
func releaseTimeout(e *kube.KusoEnvironment) time.Duration {
	return time.Hour + e.Spec.Release.Timeout()
}

// Runner is the release-Job runner (releaserun.Runner satisfies it).
type Runner interface {
	Run(ctx context.Context, ns string, env *kube.KusoEnvironment, image *kube.KusoImage) (releaserun.Result, error)
}

// Annotations recording a failed release on the env CR, so a broken
// migration is retried with backoff and then left alone instead of being
// re-run against production every tick.
const (
	AnnFailedImage    = "kuso.sislelabs.com/release-failed-image"
	AnnFailedAttempts = "kuso.sislelabs.com/release-failed-attempts"
	AnnFailedAt       = "kuso.sislelabs.com/release-failed-at"
	AnnFailedReason   = "kuso.sislelabs.com/release-failed-reason"
)

// annSnapshotTaken names the image and attempt the pre-deploy snapshot was
// taken for: a run that is picked up again must not take one of a database
// its hook has already changed.
const annSnapshotTaken = "kuso.sislelabs.com/release-snapshot-taken"

func snapshotMark(e *kube.KusoEnvironment) string {
	attempt := "0"
	if e.Annotations[AnnFailedImage] == imageKey(e.Spec.PendingImage) {
		attempt = e.Annotations[AnnFailedAttempts]
	}
	return attempt + " " + e.Annotations[kube.AnnPendingAt] + " " + imageKey(e.Spec.PendingImage)
}

func (w *Watcher) noteSnapshot(ctx context.Context, ns string, e *kube.KusoEnvironment, mark any) {
	if err := w.Kube.PatchCR(ctx, kube.GVREnvironments, ns, e.Name, kube.CRPatch{Annotations: map[string]any{annSnapshotTaken: mark}}); err != nil {
		w.Logger.Warn("imagerelease: record the snapshot", "env", e.Name, "err", err)
	}
}

// maxAttempts is how many times one pending image's release hook runs
// before the watcher stops retrying it. A new image resets the count.
const maxAttempts = 3

// retryBackoff is the wait after the n-th failure (n >= 1) before the next
// attempt.
func retryBackoff(n int) time.Duration {
	if n <= 1 {
		return 5 * time.Minute
	}
	return 30 * time.Minute
}

func imageKey(img *kube.KusoImage) string {
	if img.Ref() != img.TagRef() {
		return img.Ref()
	}
	return img.Repository + ":" + img.Tag
}

type Watcher struct {
	Kube      *kube.Client
	Namespace string
	// Namespaces lists every namespace holding env CRs (home plus each
	// project's own namespace). nil = Namespace only.
	Namespaces func(ctx context.Context) []string
	Logger     *slog.Logger
	Tick       time.Duration
	Release    Runner
	// Notify is optional — a func to surface a release failure (bell/webhook).
	Notify func(env *kube.KusoEnvironment, msg string)
	// Snapshot backs up the env's databases before its hook runs, for envs
	// with snapshotBeforeDeploy. An error keeps the hook from running.
	Snapshot func(ctx context.Context, ns string, env *kube.KusoEnvironment) ([]string, error)
	// OnPromoted runs after a pending image went live.
	OnPromoted func(ctx context.Context, env *kube.KusoEnvironment, img kube.KusoImage, build string) error

	// running holds the envs whose release is in flight, so later ticks
	// skip them instead of starting a duplicate run.
	mu      sync.Mutex
	running map[string]struct{}
	wg      sync.WaitGroup
}

func (w *Watcher) Run(ctx context.Context) {
	if w.Logger == nil {
		w.Logger = slog.Default()
	}
	tick := w.Tick
	if tick <= 0 {
		tick = DefaultTickInterval
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := w.reconcileOnce(ctx); err != nil {
				w.Logger.Error("imagerelease reconcile", "err", err)
			}
			serverstate.LoopHeartbeat(serverstate.LoopImageRelease)
		}
	}
}

// reconcileOnce lists envs with a withheld pendingImage + release hook and
// drives each through the release Job → promote/withhold decision.
func (w *Watcher) reconcileOnce(ctx context.Context) error {
	nss := []string{w.Namespace}
	if w.Namespaces != nil {
		nss = w.Namespaces(ctx)
	}
	var firstErr error
	for _, ns := range nss {
		envs, err := w.Kube.ListKusoEnvironments(ctx, ns)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		for i := range envs {
			e := &envs[i]
			w.recordLiveImage(ctx, ns, e)
			if e.Spec.PendingImage == nil || e.Spec.Kind == "preview" {
				continue
			}
			if e.Spec.Release == nil || len(e.Spec.Release.Command) == 0 {
				// The hook was removed while this image waited on it (often
				// after it failed): nothing is left to run, so the image goes
				// out like any deploy without a hook.
				w.promoteUnhooked(ctx, ns, e)
				continue
			}
			if !w.dueForAttempt(e, time.Now()) {
				continue
			}
			w.releaseAsync(ctx, e)
		}
	}
	return firstErr
}

// dueForAttempt reports whether the env's pending image may run its release
// hook now: always for an image that hasn't failed, after a backoff for one
// that has, and never once it has failed maxAttempts times.
func (w *Watcher) dueForAttempt(e *kube.KusoEnvironment, now time.Time) bool {
	if e.Annotations[AnnFailedImage] != imageKey(e.Spec.PendingImage) {
		return true
	}
	n, _ := strconv.Atoi(e.Annotations[AnnFailedAttempts])
	if n >= maxAttempts {
		return false
	}
	at, err := time.Parse(time.RFC3339, e.Annotations[AnnFailedAt])
	if err != nil {
		return true
	}
	return !now.Before(at.Add(retryBackoff(n)))
}

// releaseAsync runs one env's release hook and the promote/withhold decision
// off the tick goroutine. Release.Run blocks until the migration Job ends
// (up to 930s by default); inline, it stalled the loop's heartbeat and
// liveness restarted the leader mid-migration. The context is still a child
// of the loop's, so losing leadership cancels the run. A failed run leaves
// pendingImage set, so the next tick retries exactly as before.
func (w *Watcher) releaseAsync(ctx context.Context, e *kube.KusoEnvironment) {
	key := e.Namespace + "/" + e.Name
	w.mu.Lock()
	if w.running == nil {
		w.running = make(map[string]struct{})
	}
	if _, busy := w.running[key]; busy {
		w.mu.Unlock()
		return
	}
	w.running[key] = struct{}{}
	w.mu.Unlock()

	env := *e // e points into the caller's list, reused next tick
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer func() {
			w.mu.Lock()
			delete(w.running, key)
			w.mu.Unlock()
		}()
		rctx, cancel := context.WithTimeout(ctx, releaseTimeout(&env))
		defer cancel()
		w.release(rctx, &env)
	}()
}

func (w *Watcher) release(ctx context.Context, e *kube.KusoEnvironment) {
	ns := e.Namespace
	if ns == "" {
		ns = w.Namespace
	}
	mark := snapshotMark(e)
	snapshots := e.Spec.SnapshotBeforeDeploy && w.Snapshot != nil
	if snapshots && e.Annotations[annSnapshotTaken] != mark && !w.hookWillSkip(ctx, ns, e) {
		if _, err := w.Snapshot(ctx, ns, e); err != nil {
			if ctx.Err() != nil {
				return
			}
			w.failed(ctx, ns, e, releaserun.Result{}, "pre-deploy snapshot failed: "+err.Error())
			return
		}
		w.noteSnapshot(ctx, ns, e, mark)
	}
	res, err := w.Release.Run(ctx, ns, e, e.Spec.PendingImage)
	if err != nil {
		w.Logger.Error("imagerelease: run", "env", e.Name, "err", err)
		if snapshots && errors.Is(err, addonop.ErrBusy) {
			w.noteSnapshot(ctx, ns, e, nil) // not started: the database may change until it is
		}
		return // transient — retry next tick (Job is idempotent per env,tag)
	}
	switch res.Outcome {
	case releaserun.OutcomeSucceeded:
		moved, err := w.promote(ctx, ns, e.Name, e.Spec.PendingImage)
		if err != nil {
			w.Logger.Error("imagerelease: promote", "env", e.Name, "err", err)
			return
		}
		if !moved {
			w.Logger.Info("imagerelease: another image was deployed while the release ran; not promoted", "env", e.Name, "image", imageKey(e.Spec.PendingImage), "job", res.JobName)
			return
		}
		if w.OnPromoted != nil {
			if err := w.OnPromoted(ctx, e, *e.Spec.PendingImage, e.Annotations[kube.AnnPendingBuild]); err != nil {
				w.Logger.Error("imagerelease: promoted, but what runs the env's image did not all follow; deploy the image again to retry", "env", e.Name, "err", err)
			}
		}
		w.Logger.Info("imagerelease: promoted after release", "env", e.Name, "job", res.JobName)
	default: // Failed / TimedOut
		w.failed(ctx, ns, e, res, "release hook failed for "+e.Spec.PendingImage.Tag+": "+res.Message)
	}
}

func (w *Watcher) promoteUnhooked(ctx context.Context, ns string, e *kube.KusoEnvironment) {
	moved, err := w.promote(ctx, ns, e.Name, e.Spec.PendingImage)
	if err != nil {
		w.Logger.Error("imagerelease: promote after the hook was removed", "env", e.Name, "err", err)
		return
	}
	if !moved {
		return
	}
	if w.OnPromoted != nil {
		if err := w.OnPromoted(ctx, e, *e.Spec.PendingImage, e.Annotations[kube.AnnPendingBuild]); err != nil {
			w.Logger.Error("imagerelease: promoted, but what runs the env's image did not all follow; deploy the image again to retry", "env", e.Name, "err", err)
		}
	}
	w.Logger.Info("imagerelease: release hook removed; promoted the held image", "env", e.Name, "image", imageKey(e.Spec.PendingImage))
}

// hookWillSkip: the hook won't run (it would migrate production's data from
// a non-production env), so there is nothing to snapshot for.
func (w *Watcher) hookWillSkip(ctx context.Context, ns string, e *kube.KusoEnvironment) bool {
	g, ok := w.Release.(interface {
		ProductionDataGuard(ctx context.Context, ns string, env *kube.KusoEnvironment) (string, error)
	})
	if !ok {
		return false
	}
	reason, err := g.ProductionDataGuard(ctx, ns, e)
	return err == nil && reason != ""
}

// failed records one failed attempt and says so; the image stays withheld.
func (w *Watcher) failed(ctx context.Context, ns string, e *kube.KusoEnvironment, res releaserun.Result, msg string) {
	job := res.JobName
	attempts, err := w.recordFailure(ctx, ns, e.Name, e.Spec.PendingImage, res)
	if err != nil {
		w.Logger.Error("imagerelease: record failure", "env", e.Name, "err", err)
	}
	w.Logger.Warn("imagerelease: release failed, image withheld", "env", e.Name, "job", job, "attempt", attempts, "msg", msg)
	if w.Notify == nil {
		return
	}
	next := fmt.Sprintf("retrying in %s (attempt %d of %d)", retryBackoff(attempts), attempts, maxAttempts)
	if attempts >= maxAttempts {
		next = fmt.Sprintf("giving up after %d attempts; set an image (the same one will do) to retry", attempts)
	}
	w.Notify(e, msg+"; "+next)
}

// recordFailure stamps the failed image and attempt count on the env so
// dueForAttempt can back off. Returns the attempt count after this failure.
func (w *Watcher) recordFailure(ctx context.Context, ns, envName string, img *kube.KusoImage, res releaserun.Result) (int, error) {
	attempts := 1
	_, err := w.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, envName, func(env *kube.KusoEnvironment) error {
		if env.Annotations == nil {
			env.Annotations = map[string]string{}
		}
		attempts = 1
		if env.Annotations[AnnFailedImage] == imageKey(img) {
			n, _ := strconv.Atoi(env.Annotations[AnnFailedAttempts])
			attempts = n + 1
		}
		env.Annotations[AnnFailedImage] = imageKey(img)
		env.Annotations[AnnFailedAttempts] = strconv.Itoa(attempts)
		env.Annotations[AnnFailedAt] = time.Now().UTC().Format(time.RFC3339)
		delete(env.Annotations, AnnFailedReason)
		switch {
		case res.ExitCode != 0:
			env.Annotations[AnnFailedReason] = fmt.Sprintf("exit code %d", res.ExitCode)
		case res.Outcome == releaserun.OutcomeTimedOut:
			env.Annotations[AnnFailedReason] = "timed out"
		}
		return nil
	})
	return attempts, err
}

// wait blocks until every in-flight release has finished. Tests only.
func (w *Watcher) wait() { w.wg.Wait() }

// errPendingMoved aborts promote's update when PendingImage no longer holds
// the image whose release just ran.
var errPendingMoved = errors.New("pending image changed during release")

// promote moves img from PendingImage to Image via read-modify-write with
// retry (mirrors the build poller's promoteEnvImageCAS conflict handling).
// It is a no-op unless PendingImage still holds img: if the image changed
// while this release ran (a newer pending image, or one set directly after
// the hook was removed), writing img would roll production back to it.
func (w *Watcher) promote(ctx context.Context, ns, envName string, img *kube.KusoImage) (bool, error) {
	_, err := w.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, envName, func(env *kube.KusoEnvironment) error {
		if env.Spec.PendingImage == nil || imageKey(env.Spec.PendingImage) != imageKey(img) {
			return errPendingMoved
		}
		kube.PromotePending(env, time.Now())
		delete(env.Annotations, AnnFailedImage)
		delete(env.Annotations, AnnFailedAttempts)
		delete(env.Annotations, AnnFailedAt)
		delete(env.Annotations, AnnFailedReason)
		return nil
	})
	if errors.Is(err, errPendingMoved) {
		return false, nil
	}
	return err == nil, err
}
