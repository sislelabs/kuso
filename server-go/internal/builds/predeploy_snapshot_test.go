package builds

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/releaserun"
)

// countingSnapshotter names its snapshots K1, K2, ...
type countingSnapshotter struct {
	n      int
	during func(ctx context.Context) error
}

func (c *countingSnapshotter) Snapshot(ctx context.Context, _ string, _ *kube.KusoEnvironment) ([]string, error) {
	if c.during != nil {
		if err := c.during(ctx); err != nil {
			return nil, err
		}
	}
	c.n++
	return []string{fmt.Sprintf("K%d", c.n)}, nil
}

type runnerFunc func(ctx context.Context) (releaserun.Result, error)

func (f runnerFunc) Run(ctx context.Context, _ string, _ *kube.KusoEnvironment, _ *kube.KusoImage) (releaserun.Result, error) {
	return f(ctx)
}

func snapshotPoller(t *testing.T) (*Poller, *countingSnapshotter, *kube.KusoBuild) {
	t.Helper()
	s := fakeService(t, seedReleaseFailedBuild("alpha-api-def"), seedService("alpha", "api"), seedEnvWithRelease("alpha", "api", []string{"migrate"}))
	ctx := context.Background()
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-api-production", func(e *kube.KusoEnvironment) error {
		e.Spec.SnapshotBeforeDeploy = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryRelease(ctx, "alpha", "api", "alpha-api-def"); err != nil {
		t.Fatal(err)
	}
	snap := &countingSnapshotter{}
	b, err := s.Kube.GetKusoBuild(ctx, "kuso", "alpha-api-def")
	if err != nil {
		t.Fatal(err)
	}
	return &Poller{Svc: s, Interval: time.Hour, Snapshotter: snap}, snap, b
}

// A promotion cut off while the migration runs is picked up by another
// leader: the snapshot on offer stays the one from before the migration.
func TestPredeploySnapshot_OncePerAttempt(t *testing.T) {
	t.Parallel()
	p, snap, b := snapshotPoller(t)
	ctx, cancel := context.WithCancel(context.Background())
	p.ReleaseRunner = runnerFunc(func(ctx context.Context) (releaserun.Result, error) {
		cancel()
		return releaserun.Result{}, ctx.Err()
	})
	if _, err := p.promoteImageCount(ctx, "kuso", b); !errors.Is(err, errReleaseStillRunning) {
		t.Fatalf("err = %v", err)
	}
	failed := &fakeReleaseRunner{outcome: releaserun.OutcomeFailed}
	p.ReleaseRunner = failed
	if _, err := p.promoteImageCount(context.Background(), "kuso", b); err != nil {
		t.Fatal(err)
	}
	b, _ = p.Svc.Kube.GetKusoBuild(context.Background(), "kuso", b.Name)
	if snap.n != 1 || b.Annotations[annPredeploySnapshotKeys] != "K1" || buildPhase(b) != "release-failed" {
		t.Fatalf("%d snapshots, keys %q, phase %s", snap.n, b.Annotations[annPredeploySnapshotKeys], buildPhase(b))
	}
	// A retry is a new attempt, and doesn't forget the first one's.
	if err := p.setRetry(b.Name, "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.promoteImageCount(context.Background(), "kuso", b); err != nil {
		t.Fatal(err)
	}
	b, _ = p.Svc.Kube.GetKusoBuild(context.Background(), "kuso", b.Name)
	if b.Annotations[annPredeploySnapshotKeys] != "K1,K2" {
		t.Errorf("keys after a retry = %q, want K1,K2", b.Annotations[annPredeploySnapshotKeys])
	}
}

func (p *Poller) setRetry(build, at string) error {
	ctx := context.Background()
	raw, err := p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace("kuso").Get(ctx, build, metav1.GetOptions{})
	if err != nil {
		return err
	}
	a := raw.GetAnnotations()
	a[annRetryRelease], a[annPhase] = at, "running"
	raw.SetAnnotations(a)
	_, err = p.Svc.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace("kuso").Update(ctx, raw, metav1.UpdateOptions{})
	return err
}

// Losing the lease while the snapshot is taken is not a failed release.
func TestPredeploySnapshot_LostLeaseIsNotAFailure(t *testing.T) {
	t.Parallel()
	p, snap, b := snapshotPoller(t)
	ctx, cancel := context.WithCancel(context.Background())
	snap.during = func(ctx context.Context) error { cancel(); return ctx.Err() }
	rr := &fakeReleaseRunner{outcome: releaserun.OutcomeSucceeded}
	p.ReleaseRunner = rr
	if _, err := p.promoteImageCount(ctx, "kuso", b); !errors.Is(err, errReleaseStillRunning) {
		t.Fatalf("err = %v", err)
	}
	b, _ = p.Svc.Kube.GetKusoBuild(context.Background(), "kuso", b.Name)
	if buildPhase(b) == "release-failed" || rr.calls != 0 {
		t.Errorf("phase %s, hook ran %d times", buildPhase(b), rr.calls)
	}
}

// Without its snapshot on record the migration doesn't start.
func TestPredeploySnapshot_RecordedBeforeTheHook(t *testing.T) {
	t.Parallel()
	p, _, b := snapshotPoller(t)
	p.ReleaseRunner = runnerFunc(func(context.Context) (releaserun.Result, error) {
		cur, _ := p.Svc.Kube.GetKusoBuild(context.Background(), "kuso", b.Name)
		if cur.Annotations[annPredeploySnapshotKeys] != "K1" {
			t.Errorf("hook started with keys %q on record", cur.Annotations[annPredeploySnapshotKeys])
		}
		return releaserun.Result{Outcome: releaserun.OutcomeSucceeded}, nil
	})
	if _, err := p.promoteImageCount(context.Background(), "kuso", b); err != nil {
		t.Fatal(err)
	}
}

// The database is busy when the hook would start: the deploy waits, and the
// hook gets a snapshot of what it then runs on.
func TestPredeploySnapshot_BusyDatabaseWaits(t *testing.T) {
	t.Parallel()
	p, snap, b := snapshotPoller(t)
	ctx := context.Background()
	p.ReleaseRunner = &fakeReleaseRunner{infraErr: fmt.Errorf("release hook: %w", addonop.ErrBusy)}
	if _, err := p.promoteImageCount(ctx, "kuso", b); !errors.Is(err, errReleaseStillRunning) {
		t.Fatalf("err = %v", err)
	}
	p.ReleaseRunner = &fakeReleaseRunner{outcome: releaserun.OutcomeFailed}
	if _, err := p.promoteImageCount(ctx, "kuso", b); err != nil {
		t.Fatal(err)
	}
	if snap.n != 2 {
		t.Errorf("%d snapshots, want a fresh one", snap.n)
	}
	snap.during = func(context.Context) error { return addonop.ErrBusy }
	if err := p.setRetry(b.Name, "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.promoteImageCount(ctx, "kuso", b); !errors.Is(err, errReleaseStillRunning) {
		t.Errorf("busy snapshot: %v", err)
	}
}

// A hook held back by a restore of its database says so to anyone waiting on
// the build, and stops saying it once the hook has started.
func TestReleaseWait_ShownWhileTheDatabaseIsBusy(t *testing.T) {
	t.Parallel()
	p, _, b := snapshotPoller(t)
	ctx := context.Background()
	p.ReleaseRunner = &fakeReleaseRunner{infraErr: fmt.Errorf("release hook: %w: a restore of alpha-db-staging is under way", addonop.ErrBusy)}
	if _, err := p.promoteImageCount(ctx, "kuso", b); !errors.Is(err, errReleaseStillRunning) {
		t.Fatalf("err = %v", err)
	}
	cur, err := p.Svc.Kube.GetKusoBuild(ctx, "kuso", b.Name)
	if err != nil {
		t.Fatal(err)
	}
	if got := WaitingFor(cur); !strings.Contains(got, "a restore of alpha-db-staging is under way") || !strings.HasPrefix(got, "the release hook") {
		t.Errorf("WaitingFor = %q", got)
	}
	p.ReleaseRunner = &fakeReleaseRunner{outcome: releaserun.OutcomeSucceeded}
	if _, err := p.promoteImageCount(ctx, "kuso", cur); err != nil {
		t.Fatal(err)
	}
	cur, err = p.Svc.Kube.GetKusoBuild(ctx, "kuso", b.Name)
	if err != nil {
		t.Fatal(err)
	}
	if got := WaitingFor(cur); got != "" {
		t.Errorf("after the hook started, WaitingFor = %q", got)
	}
}
