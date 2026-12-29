package vulnscan

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/kube"
)

type brokenCluster struct{}

func (brokenCluster) Pods(context.Context) ([]corev1.Pod, error) {
	return nil, errors.New("forbidden")
}
func (brokenCluster) Environments(context.Context) ([]kube.KusoEnvironment, error) { return nil, nil }

// A sweep that fails every night, and a queue nothing works through, must be
// said once each: the old results still read like today's.
func TestTick_AlertsWhenScanningStopped(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	sweptAt := func(at time.Time) {
		if err := d.SetSetting(ctx, lastSweepKey, at.Format(time.RFC3339), "t"); err != nil {
			t.Fatal(err)
		}
	}
	em := &captureEmitter{}
	s := &Sweeper{DB: d, Cluster: brokenCluster{}, Notify: em, Now: func() time.Time { return now }}
	tick := func(want int, what string) {
		t.Helper()
		s.Tick(ctx)
		if len(em.events) != want {
			t.Fatalf("%s: %d events, want %d: %+v", what, len(em.events), want, em.events)
		}
	}
	sweptAt(now.Add(-30 * time.Hour))
	tick(0, "one night missed")
	sweptAt(now.Add(-51 * time.Hour))
	tick(1, "two nights missed")
	tick(1, "still missed")
	s = &Sweeper{DB: d, Cluster: brokenCluster{}, Notify: em, Now: s.Now}
	tick(1, "after a restart")

	sweptAt(now)
	if _, err := d.Exec(`INSERT INTO "VulnScan" ("imageRef", "digest", "createdAt") VALUES ('r/a', 'sha256:a', $1)`, now.Add(-51*time.Hour)); err != nil {
		t.Fatal(err)
	}
	tick(2, "queue stuck")
	if _, err := d.Exec(`UPDATE "VulnScan" SET "status" = 'succeeded'`); err != nil {
		t.Fatal(err)
	}
	tick(2, "worked through")
	sweptAt(now.Add(-52 * time.Hour))
	tick(3, "stopped again")
}
