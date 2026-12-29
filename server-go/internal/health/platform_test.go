package health

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

type platformHarness struct {
	w      *Watcher
	cs     *fake.Clientset
	now    time.Time
	events []notify.Event
}

func newPlatformHarness(t *testing.T) *platformHarness {
	t.Helper()
	one := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: "traefik"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "traefik"}},
		},
	}
	h := &platformHarness{cs: fake.NewSimpleClientset(dep), now: time.Date(2026, 11, 10, 3, 0, 0, 0, time.UTC)}
	h.w = New(&kube.Client{Clientset: h.cs}, testNS, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.w.now = func() time.Time { return h.now }
	h.w.emit = func(e notify.Event) { h.events = append(h.events, e) }
	return h
}

func traefikPod(waiting string, ready bool, restarts int32, lastReason string) *corev1.Pod {
	st := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	if waiting != "" {
		st = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: waiting}}
	}
	cond := corev1.ConditionFalse
	if ready {
		cond = corev1.ConditionTrue
	}
	cs := corev1.ContainerStatus{Name: "traefik", State: st, RestartCount: restarts}
	if lastReason != "" {
		cs.LastTerminationState = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: lastReason, ExitCode: 137}}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "traefik-abc", Namespace: "traefik", UID: "u1",
			Labels: map[string]string{"app.kubernetes.io/name": "traefik"}},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: cond}},
			ContainerStatuses: []corev1.ContainerStatus{cs},
		},
	}
}

// tick replaces the Traefik pod, runs one platform check, advances 1m.
func (h *platformHarness) tick(t *testing.T, p *corev1.Pod) {
	t.Helper()
	ctx := context.Background()
	_ = h.cs.CoreV1().Pods("traefik").Delete(ctx, p.Name, metav1.DeleteOptions{})
	if _, err := h.cs.CoreV1().Pods("traefik").Create(ctx, p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	h.w.checkPlatform(ctx)
	h.now = h.now.Add(time.Minute)
}

// A crashlooping Traefik pages once after the grace (never on the first
// sighting) and recovers once after a stable healthy window.
func TestPlatformCrashloopPagesOnceAndRecovers(t *testing.T) {
	t.Parallel()
	h := newPlatformHarness(t)
	h.tick(t, traefikPod("CrashLoopBackOff", false, 4, "OOMKilled"))
	if len(h.events) != 0 {
		t.Fatalf("paged on first sighting: %+v", h.events)
	}
	for i := 0; i < 5; i++ {
		h.tick(t, traefikPod("CrashLoopBackOff", false, 4, "OOMKilled"))
	}
	if n := countType(h.events, notify.EventPlatformUnhealthy); n != 1 {
		t.Fatalf("platform.unhealthy = %d, want 1", n)
	}
	if got := h.events[0].Extra["component"]; got != "Traefik" {
		t.Fatalf("component = %q", got)
	}
	for i := 0; i < healthyTicks+1; i++ {
		h.tick(t, traefikPod("", true, 4, ""))
	}
	if n := countType(h.events, notify.EventPlatformRecovered); n != 1 {
		t.Fatalf("platform.recovered = %d, want 1", n)
	}
}

// Repeated OOM kills page even when the pod is Ready at every tick.
// Restarts that predate the first sighting don't count.
func TestPlatformRepeatedOOMPages(t *testing.T) {
	t.Parallel()
	h := newPlatformHarness(t)
	h.tick(t, traefikPod("", true, 7, "OOMKilled")) // seeds at 7
	h.tick(t, traefikPod("", true, 7, "OOMKilled"))
	if len(h.events) != 0 {
		t.Fatalf("pre-existing restarts paged: %+v", h.events)
	}
	h.tick(t, traefikPod("", true, 9, "OOMKilled"))
	h.tick(t, traefikPod("", true, 10, "OOMKilled")) // 3 OOMs in window; episode opens
	for i := 0; i < 3; i++ {
		h.tick(t, traefikPod("", true, 10+int32(i+1), "OOMKilled"))
	}
	if n := countType(h.events, notify.EventPlatformUnhealthy); n != 1 {
		t.Fatalf("platform.unhealthy = %d, want 1", n)
	}
}

// A platform workload that doesn't exist on this install is skipped.
func TestPlatformMissingWorkloadIgnored(t *testing.T) {
	t.Parallel()
	h := newPlatformHarness(t)
	for i := 0; i < 10; i++ {
		h.w.checkPlatform(context.Background())
		h.now = h.now.Add(time.Minute)
	}
	// Traefik has a Deployment but no pods: that IS down.
	if n := countType(h.events, notify.EventPlatformUnhealthy); n != 1 {
		t.Fatalf("platform.unhealthy = %d, want 1 (traefik, no pods); others must be skipped", n)
	}
}

// When the page can't be delivered (the control-plane DB is the thing
// that's down) the episode stays un-alerted and the next tick retries.
func TestPlatformUndeliveredPageRetries(t *testing.T) {
	t.Parallel()
	h := newPlatformHarness(t)
	h.w.emit = nil
	fails := 2
	h.w.emitDurable = func(e notify.Event) error {
		if fails > 0 {
			fails--
			return errors.New("outbox down")
		}
		h.events = append(h.events, e)
		return nil
	}
	for i := 0; i < 10; i++ {
		h.tick(t, traefikPod("CrashLoopBackOff", false, 4, ""))
	}
	if n := countType(h.events, notify.EventPlatformUnhealthy); n != 1 {
		t.Fatalf("platform.unhealthy = %d, want 1 delivered after retries", n)
	}
}

// A core component scaled to zero is down unless annotated as deliberate;
// a non-core target with no pods (an old buildkitd Deployment at 0) is skipped.
func TestPlatformCoreScaledToZero(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, annotated := range []bool{false, true} {
		h := newPlatformHarness(t)
		dep, _ := h.cs.AppsV1().Deployments("traefik").Get(ctx, "traefik", metav1.GetOptions{})
		zero := int32(0)
		dep.Spec.Replicas = &zero
		if annotated {
			dep.Annotations = map[string]string{IntentionallyOffAnnotation: "true"}
		}
		if _, err := h.cs.AppsV1().Deployments("traefik").Update(ctx, dep, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		bk := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "kuso-buildkitd", Namespace: testNS},
			Spec: appsv1.DeploymentSpec{Replicas: &zero}}
		if _, err := h.cs.AppsV1().Deployments(testNS).Create(ctx, bk, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 7; i++ {
			h.w.checkPlatform(ctx)
			h.now = h.now.Add(time.Minute)
		}
		want := 1
		if annotated {
			want = 0
		}
		if n := countType(h.events, notify.EventPlatformUnhealthy); n != want {
			t.Fatalf("annotated=%v: platform.unhealthy = %d, want %d (%+v)", annotated, n, want, h.events)
		}
	}
}

// OPS-8: with the kuso-postgres Cluster present, zero instance pods is an
// outage (CNPG lost them), not "not installed here".
func TestPlatformCNPGZeroPodsIsDown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	target := PlatformTarget{Component: "control-plane Postgres", Selector: "cnpg.io/cluster=kuso-postgres", CNPGCluster: "kuso-postgres"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{cnpgClusterGVR: "ClusterList"})
	k := &kube.Client{Clientset: fake.NewSimpleClientset(), Dynamic: dyn}

	obs, _, err := observeTarget(ctx, k, target, testNS)
	if err != nil || !obs.missing {
		t.Fatalf("no Cluster (external Postgres): obs=%+v err=%v, want missing", obs, err)
	}
	cluster := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]any{"name": "kuso-postgres", "namespace": testNS},
	}}
	if err := dyn.Tracker().Create(cnpgClusterGVR, cluster, testNS); err != nil {
		t.Fatal(err)
	}
	obs, _, err = observeTarget(ctx, k, target, testNS)
	if err != nil || obs.missing || !obs.unready {
		t.Fatalf("Cluster with no pods: obs=%+v err=%v, want unready", obs, err)
	}
}

type memSettings map[string]string

func (m memSettings) GetSetting(_ context.Context, k string) (string, error) { return m[k], nil }
func (m memSettings) SetSetting(_ context.Context, k, v, _ string) error     { m[k] = v; return nil }

func platformDep(ns, name string) *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}}}
}

func platformPod(ns, name string, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
}

// Every watched component that was here and is deleted pages and shows up as
// a problem, also after a server restart in between; one that was never here
// doesn't.
func TestPlatformMissingComponentPages(t *testing.T) {
	ctx := context.Background()
	for _, target := range platformTargets {
		t.Run(target.Component+" "+target.Namespace, func(t *testing.T) {
			ns := target.Namespace
			if ns == "" {
				ns = testNS
			}
			lbl := map[string]string{"app": target.Deployment}
			objs := []runtime.Object{&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}}}
			if target.Deployment != "" {
				objs = append(objs, platformDep(ns, target.Deployment))
			} else {
				k, v, _ := strings.Cut(target.Selector, "=")
				lbl = map[string]string{k: v}
			}
			objs = append(objs, platformPod(ns, "p", lbl))
			cs := fake.NewSimpleClientset(objs...)
			store := memSettings{}
			now := time.Now()
			var events []notify.Event
			newWatcher := func() *Watcher {
				w := New(&kube.Client{Clientset: cs}, testNS, nil, slog.New(slog.DiscardHandler))
				w.Store = store
				w.now = func() time.Time { return now }
				w.emit = func(e notify.Event) { events = append(events, e) }
				return w
			}
			newWatcher().checkPlatform(ctx)
			if got := PlatformProblems(ctx, &kube.Client{Clientset: cs}, testNS, store[PlatformSeenSetting]); len(got) != 0 {
				t.Fatalf("problems while healthy: %+v", got)
			}
			_ = cs.AppsV1().Deployments(ns).Delete(ctx, target.Deployment, metav1.DeleteOptions{})
			_ = cs.CoreV1().Pods(ns).Delete(ctx, "p", metav1.DeleteOptions{})
			w := newWatcher()
			for range 4 {
				w.checkPlatform(ctx)
				now = now.Add(time.Minute)
			}
			if n := countType(events, notify.EventPlatformUnhealthy); n != 1 {
				t.Errorf("platform.unhealthy = %d, want 1 (%+v)", n, events)
			}
			if got := PlatformProblems(ctx, &kube.Client{Clientset: cs}, testNS, store[PlatformSeenSetting]); len(got) != 1 || got[0].Component != target.Component {
				t.Errorf("problems = %+v", got)
			}
			t.Setenv(PlatformAbsentEnv, "x, "+strings.ToUpper(target.Component))
			if got := PlatformProblems(ctx, &kube.Client{Clientset: cs}, testNS, store[PlatformSeenSetting]); len(got) != 0 {
				t.Errorf("declared absent, still reported: %+v", got)
			}
		})
	}
}

// Moved to another namespace, or no build node left: not an outage.
func TestPlatformMissingOnPurpose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seen := `["kube-system/traefik/","kuso//app.kubernetes.io/name=kuso-buildkitd"]`
	cs := fake.NewSimpleClientset(platformDep("traefik", "traefik"), platformPod("traefik", "p", map[string]string{"app": "traefik"}),
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"kuso.sislelabs.com/build-daemon": "off"}}})
	if got := PlatformProblems(ctx, &kube.Client{Clientset: cs}, "kuso", seen); len(got) != 0 {
		t.Errorf("problems = %+v", got)
	}
}
