package leader

import (
	"context"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
)

func TestDefaultTimings(t *testing.T) {
	t.Parallel()
	cfg := withDefaults(Config{})
	if cfg.RetryPeriod < 5*time.Second {
		t.Errorf("RetryPeriod = %v: every retry is a lease write; want >= 5s", cfg.RetryPeriod)
	}
	if failover := cfg.LeaseDuration + cfg.RetryPeriod; failover > 20*time.Second {
		t.Errorf("a crashed holder is replaced after ~%v; want <= 20s", failover)
	}
	// client-go refuses timings it can't hold a lease with.
	_, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: &resourcelock.LeaseLock{
			LeaseMeta:  metaFor("kuso", "test"),
			Client:     fake.NewSimpleClientset().CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{Identity: "a"},
		},
		LeaseDuration: cfg.LeaseDuration,
		RenewDeadline: cfg.RenewDeadline,
		RetryPeriod:   cfg.RetryPeriod,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(context.Context) {},
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		t.Fatalf("client-go rejects the defaults: %v", err)
	}

	set := withDefaults(Config{LeaseDuration: time.Minute, RenewDeadline: 30 * time.Second, RetryPeriod: time.Second})
	if set.LeaseDuration != time.Minute || set.RenewDeadline != 30*time.Second || set.RetryPeriod != time.Second {
		t.Errorf("explicit timings overridden: %+v", set)
	}
}
