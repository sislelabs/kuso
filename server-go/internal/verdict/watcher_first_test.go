package verdict

import (
	"testing"
	"time"

	"kuso/server/internal/kube"
)

// An env that went to sleep during its window still gets its verdict.
func TestWatcherDecidesAnEnvThatFellAsleep(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	e := env("b1", "reg/web:1", r.now.Add(-10*time.Second))
	r.tick(e)
	e.Desired = 0
	r.now = r.now.Add(3 * time.Minute)
	r.tick(e)
	if got := r.row(0); got.State == StateWatching {
		t.Fatalf("still watching an env at zero replicas: %+v", got)
	}
}

// A new service's (or a new preview's) first deploy is judged too; with
// nothing before it, the guard has nowhere to go back to.
func TestWatcherJudgesAFreshFirstRollout(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	e := env("b1", "reg/web:1", r.now.Add(-10*time.Second))
	e.Verify = &kube.KusoServiceVerify{Guard: true}
	r.tick(e)
	if got := r.row(0); got.State != StateWatching || got.PreviousImage != "" {
		t.Fatalf("fresh first rollout: %+v", got)
	}
	r.cluster.restarts = 1
	r.now = r.now.Add(3 * time.Minute)
	r.tick(e)
	if got := r.row(0); got.State != StateRegressed || got.Guard != GuardHeld || len(r.acts.reverts) != 0 {
		t.Fatalf("first rollout regressed: %+v reverts=%d", got, len(r.acts.reverts))
	}
}
