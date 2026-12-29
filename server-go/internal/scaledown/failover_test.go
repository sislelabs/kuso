package scaledown

import (
	"context"
	"log/slog"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// With the activator gone, every awake service that can sleep goes straight
// to its pods, and back once the activator is. Asleep, stopped, maintenance
// and always-direct envs are never touched.
func TestFailover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now()
	f := &fixture{}
	f.service("alpha-web", nil, map[string]any{})
	sleep := map[string]any{"enabled": true}
	f.env("awake", "alpha-web", nil, nil, map[string]any{"sleep": sleep}, 1, "kuso-activator")
	f.env("auto", "alpha-web", nil, nil, map[string]any{"autoSleep": true}, 2, "kuso-activator")
	f.env("asleep", "alpha-web", nil, nil, map[string]any{"sleep": sleep}, 0, "kuso-activator")
	f.env("stopped", "alpha-web", nil, nil, map[string]any{"sleep": sleep, "stopped": true}, 1, "kuso-activator")
	f.env("maint", "alpha-web", nil, nil, map[string]any{"sleep": sleep, "maintenance": map[string]any{"enabled": true}}, 1, "kuso-activator")
	f.env("direct", "alpha-web", nil, nil, map[string]any{}, 1, "direct")
	w := f.watcher(t, now)
	fo := &Failover{Kube: w.Kube, Namespace: testNS, Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }}
	ready := func(n int32) {
		t.Helper()
		deps := w.Kube.Clientset.AppsV1().Deployments(testNS)
		_ = deps.Delete(ctx, activatorDeployment, metav1.DeleteOptions{})
		if _, err := deps.Create(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: activatorDeployment, Namespace: testNS},
			Status: appsv1.DeploymentStatus{ReadyReplicas: n}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, want ...string) {
		t.Helper()
		on := map[string]bool{}
		for _, n := range want {
			on[n] = true
		}
		for _, n := range []string{"awake", "auto", "asleep", "stopped", "maint", "direct"} {
			if got := getEnv(t, w.Kube, n).Spec.ActivatorBypass; got != on[n] {
				t.Errorf("%s: %s bypass = %v", when, n, got)
			}
		}
	}
	pass := func(d time.Duration) { now = now.Add(d); fo.tick(ctx) }

	ready(1)
	pass(0)
	pass(5 * time.Minute)
	check("healthy")
	ready(0)
	pass(FailoverInterval)
	check("a blip")
	ready(1)
	pass(FailoverInterval)
	ready(0)
	pass(FailoverInterval)
	pass(FailoverInterval)
	check("still within grace")
	pass(FailoverInterval)
	check("down", "awake", "auto")
	ready(1)
	pass(FailoverInterval)
	check("just back", "awake", "auto")
	pass(failbackAfter)
	check("back")
}

// r5 L1: an activator outage reroutes awake services within 15s of the
// last replica going, before the operator's Ingress update.
func TestFailoverDetectionBudget(t *testing.T) {
	t.Parallel()
	if worst := FailoverInterval + failoverAfter; worst > 15*time.Second {
		t.Errorf("worst-case detection %s, want <= 15s", worst)
	}
}
