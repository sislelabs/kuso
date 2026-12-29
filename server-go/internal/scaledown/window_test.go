package scaledown

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func sleepyFixture(stamp string) *fixture {
	f := &fixture{}
	f.service("alpha-web", nil, map[string]any{"sleep": map[string]any{"enabled": true, "afterMinutes": int64(30)}})
	ann := map[string]string{}
	if stamp != "" {
		ann[LastActivityAnnotation] = stamp
	}
	f.env("alpha-web-production", "alpha-web", map[string]string{kube.LabelEnv: "production"}, ann,
		map[string]any{"kind": "production"}, 3, "kuso-activator")
	return f
}

func TestSleepTurnedOnWaitsAFullWindow(t *testing.T) {
	t.Parallel()
	const env = "alpha-web-production"
	start := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	now := start
	w := sleepyFixture("").watcher(t, start)
	w.Now = func() time.Time { return now }
	for _, c := range []struct {
		after time.Duration
		want  int32
	}{{0, 3}, {29 * time.Minute, 3}, {31 * time.Minute, 0}} {
		now = start.Add(c.after)
		w.evaluate(context.Background())
		if got := replicas(t, w.Kube, env); got != c.want {
			t.Errorf("%s after sleep was turned on: %d replicas, want %d", c.after, got, c.want)
		}
	}
}

func TestStampFromBeforeSleepWasOffIsDropped(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	f := sleepyFixture(now.Add(-48 * time.Hour).Format(time.RFC3339))
	f.svcs[0]["spec"] = map[string]any{}
	kc := f.run(t, now)
	if got := getEnv(t, kc, "alpha-web-production").Annotations[LastActivityAnnotation]; got != "" {
		t.Errorf("last activity still %q: turning sleep on again would put the env to sleep at once", got)
	}
}

func TestFinishedRolloutStartsTheIdleWindow(t *testing.T) {
	t.Parallel()
	const env = "alpha-web-production"
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	for age, want := range map[time.Duration]int32{time.Minute: 3, 31 * time.Minute: 0} {
		f := sleepyFixture(now.Add(-2 * time.Hour).Format(time.RFC3339))
		for _, o := range f.deps {
			if d, ok := o.(*appsv1.Deployment); ok {
				d.Status.Conditions = []appsv1.DeploymentCondition{{
					Type: appsv1.DeploymentProgressing, Status: "True", Reason: "NewReplicaSetAvailable",
					LastUpdateTime: metav1.NewTime(now.Add(-age)),
				}}
			}
		}
		if got := replicas(t, f.run(t, now), env); got != want {
			t.Errorf("%s after a deploy: %d replicas, want %d", age, got, want)
		}
	}
}

// Sleeping an env whose size can't be read would wake it at 1 replica.
func TestUnreadableDeploymentIsNotSlept(t *testing.T) {
	t.Parallel()
	const env = "alpha-web-production"
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	w := sleepyFixture(now.Add(-2*time.Hour).Format(time.RFC3339)).watcher(t, now)
	w.Kube.Clientset.(*kfake.Clientset).PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver timeout")
	})
	if err := w.scaleToZero(context.Background(), testNS, env, 30); err == nil {
		t.Error("slept an env whose Deployment could not be read")
	}
	if got := getEnv(t, w.Kube, env).Annotations[PreSleepReplicasAnnotation]; got != "" {
		t.Errorf("pre-sleep replicas recorded as %q", got)
	}
}

func TestWakingAnAwakeEnvWritesNothing(t *testing.T) {
	t.Parallel()
	const env = "alpha-web-production"
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	w := sleepyFixture(now.Add(-2*time.Hour).Format(time.RFC3339)).watcher(t, now)
	writes := 0
	w.Kube.Dynamic.(*fake.FakeDynamicClient).PrependReactor("update", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		writes++
		return false, nil, nil
	})
	wake := func(at time.Time) {
		t.Helper()
		if err := Wake(context.Background(), w.Kube, nil, testNS, env, at); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 10 {
		wake(now.Add(time.Duration(i) * 5 * time.Second))
	}
	if writes != 1 {
		t.Errorf("10 wakes of an awake env in 50s wrote it %d times, want 1", writes)
	}

	asleep := now.Add(time.Hour)
	w.Now = func() time.Time { return asleep }
	if err := w.scaleToZero(context.Background(), testNS, env, 30); err != nil {
		t.Fatal(err)
	}
	wake(asleep.Add(time.Second))
	if got := replicas(t, w.Kube, env); got != 3 {
		t.Errorf("woken env has %d replicas, want 3", got)
	}
}
