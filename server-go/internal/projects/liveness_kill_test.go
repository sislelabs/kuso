package projects

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
	"kuso/server/internal/rollout"
)

// livenessPod is an app container that exits 2 on SIGTERM (traefik/whoami)
// and has been restarted by its liveness check.
func livenessPod(name, hash string, ready bool, age time.Duration) *corev1.Pod {
	st := corev1.ConditionFalse
	if ready {
		st = corev1.ConditionTrue
	}
	cs := corev1.ContainerStatus{Name: "app", Ready: ready}
	if !ready {
		cs.RestartCount = 4
		cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}
		cs.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "Error", ExitCode: 2, FinishedAt: metav1.NewTime(time.Now().Add(-time.Minute))}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
			Labels: map[string]string{"app.kubernetes.io/instance": "alpha-web-production", "pod-template-hash": hash}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning,
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: st}},
			ContainerStatuses: []corev1.ContainerStatus{cs}},
	}
}

func livenessKillEvent(pod string) *corev1.Event {
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: pod + ".killing", Namespace: "kuso"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: pod, Namespace: "kuso"},
		Reason:         "Killing", Type: corev1.EventTypeNormal,
		Message:       "Container app failed liveness probe, will be restarted",
		LastTimestamp: metav1.NewTime(time.Now().Add(-time.Minute)),
	}
}

func TestLivenessKill(t *testing.T) {
	t.Parallel()
	if rollout.LivenessKill("Container app failed liveness probe, will be restarted") == "" {
		t.Error("liveness kill not recognised")
	}
	for _, m := range []string{"Stopping container app", "Container app failed startup probe, will be restarted", ""} {
		if rollout.LivenessKill(m) != "" {
			t.Errorf("%q read as a liveness kill", m)
		}
	}
}

func livenessRollupState(t *testing.T, ready int32, objs ...runtime.Object) map[string]any {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	})
	kc := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset(objs...)}
	kc.Cache = kube.NewCache(kc)
	kc.Cache.Start()
	t.Cleanup(kc.Cache.Stop)
	if !kc.Cache.WaitForSync(t.Context()) {
		t.Fatal("cache never synced")
	}
	e := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso"}}
	e.Spec.Image = &kube.KusoImage{Repository: "r/web", Tag: "2"}
	e.Spec.Healthcheck = &kube.KusoHealthcheck{Path: "/x", Port: 9999}
	e.Status = map[string]any{"replicas": map[string]any{"desired": int32(1), "ready": ready, "updated": int32(1)}}
	New(kc, "kuso").populateRollupState(context.Background(), "kuso", e, nil)
	return e.Status
}

// A liveness kill of an app that exits 2 on SIGTERM read "crashes on start,
// exit code 2": the agent debugged the app instead of the health check.
func TestRollupState_LivenessKillIsAHealthCheckFailure(t *testing.T) {
	t.Parallel()
	t.Run("crashloop", func(t *testing.T) {
		pod := livenessPod("lk-crash-a", "bbb", false, 5*time.Minute)
		st := livenessRollupState(t, 0, pod, livenessKillEvent(pod.Name))
		if st["state"] != stateCrashLooping || !strings.Contains(st["stateDetail"].(string), "health check (GET /x)") {
			t.Fatalf("state %v detail %q, want a health-check detail", st["state"], st["stateDetail"])
		}
	})
	t.Run("crashloop without the event stays a crash", func(t *testing.T) {
		pod := livenessPod("lk-crash-b", "bbb", false, 5*time.Minute)
		st := livenessRollupState(t, 0, pod)
		if d, _ := st["stateDetail"].(string); !strings.Contains(d, "exit code 2") {
			t.Fatalf("detail %q, want the exit code", d)
		}
	})
	t.Run("rollout", func(t *testing.T) {
		old := livenessPod("lk-old", "aaa", true, time.Hour)
		pod := livenessPod("lk-new", "bbb", false, 3*time.Minute)
		st := livenessRollupState(t, 1, old, pod, livenessKillEvent(pod.Name))
		r, _ := st["rollout"].(map[string]any)
		if st["state"] != stateRolloutFailing || r["kind"] != rollout.KindHealthcheck {
			t.Fatalf("state %v rollout %+v, want rollout_failing healthcheck", st["state"], r)
		}
		if c, _ := r["cause"].(string); strings.Contains(c, "crashing") || !strings.Contains(c, "/x") {
			t.Fatalf("cause %q", c)
		}
	})
}

func TestCrashReport_LivenessKill(t *testing.T) {
	t.Parallel()
	env := typedSeed(kube.GVREnvironments, "KusoEnvironment", "alpha-web-production", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso"},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web",
			Healthcheck: &kube.KusoHealthcheck{Path: "/x", Port: 9999}},
	})
	report := func(t *testing.T, objs ...runtime.Object) *CrashReport {
		s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}), env)
		s.Kube.Clientset = kubefake.NewSimpleClientset(objs...)
		r, _, err := s.CrashReport(context.Background(), "alpha", "web", "production")
		if err != nil || r == nil {
			t.Fatalf("report %+v, err %v", r, err)
		}
		return r
	}
	pod := livenessPod("lk-report-a", "bbb", false, 5*time.Minute)
	r := report(t, pod, livenessKillEvent(pod.Name))
	if !r.StoppedByHealthcheck || r.Classification == nil || r.Classification.Kind != failures.KindHealthcheckFailed {
		t.Fatalf("report %+v classification %+v, want stopped by the health check", r, r.Classification)
	}
	if fix := r.Classification.Remediation.Fix; !strings.Contains(fix, "kuso service test-healthcheck alpha web --path /x --port 9999") ||
		!strings.Contains(fix, "kuso service set alpha web --healthcheck-path ''") {
		t.Fatalf("fix = %q", fix)
	}
	other := livenessPod("lk-report-b", "bbb", false, 5*time.Minute)
	if r := report(t, other); r.StoppedByHealthcheck {
		t.Fatal("no liveness Killing event, yet the report blames the health check")
	}
}
