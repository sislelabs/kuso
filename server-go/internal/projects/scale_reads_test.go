package projects

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// Two projects in two namespaces can own an env of the same name: one's
// crash loop must not colour the other.
func TestRollupStateIgnoresOtherNamespaces(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	})
	crashing := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "x", Namespace: "other", Labels: map[string]string{"app.kubernetes.io/instance": "p-web-production"}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 9,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}},
	}
	kc := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset(crashing)}
	kc.Cache = kube.NewCache(kc)
	kc.Cache.Start()
	t.Cleanup(kc.Cache.Stop)
	if !kc.Cache.WaitForSync(t.Context()) {
		t.Fatal("cache never synced")
	}
	s := New(kc, "kuso")
	state := func(ns string) any {
		e := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "p-web-production", Namespace: ns}}
		e.Spec.Image = &kube.KusoImage{Repository: "r/web", Tag: "1"}
		e.Status = map[string]any{"replicas": map[string]any{"desired": int32(1), "ready": int32(1), "updated": int32(1)}}
		s.populateRollupState(context.Background(), ns, e, nil)
		return e.Status["state"]
	}
	if got := state("mine"); got != stateRunning {
		t.Errorf("env in mine: state %v, want %v", got, stateRunning)
	}
	if got := state("other"); got != stateCrashLooping {
		t.Errorf("env in other: state %v, want %v", got, stateCrashLooping)
	}
}

// With metrics-server down, every env of a describe used to issue its own
// failing LIST.
func TestFetchNsMetrics_FailureIsCached(t *testing.T) {
	t.Parallel()
	gvr := schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "PodMetricsList"})
	var lists atomic.Int32
	dyn.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		lists.Add(1)
		return true, nil, errors.New("the server is currently unable to handle the request")
	})
	s := New(&kube.Client{Dynamic: dyn}, "kuso")
	for range 5 {
		s.fetchNsMetrics(context.Background(), "kuso")
	}
	if n := lists.Load(); n != 1 {
		t.Fatalf("5 fetches of a failing metrics API issued %d LISTs, want 1", n)
	}
}

// A caller that already holds the pod metrics (the dashboard summary)
// passes them in; no namespace LIST is issued, not even when the caller's
// own fetch failed.
func TestFetchNsMetrics_UsesTheCallersMetrics(t *testing.T) {
	t.Parallel()
	gvr := schema.GroupVersionResource{Group: "metrics.k8s.io", Version: "v1beta1", Resource: "pods"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "PodMetricsList"})
	s := New(&kube.Client{Dynamic: dyn}, "kuso")
	item := unstructured.Unstructured{Object: map[string]any{
		"metadata":   map[string]any{"labels": map[string]any{"app.kubernetes.io/instance": "p-web-production"}},
		"containers": []any{map[string]any{"usage": map[string]any{"cpu": "250m"}}},
	}}
	ctx := WithPodMetrics(context.Background(), func(ns string) ([]unstructured.Unstructured, bool) {
		return []unstructured.Unstructured{item}, ns == "up"
	})
	if got := s.fetchNsMetrics(ctx, "up"); len(got) != 1 || got[0].cpuMilli != 250 || got[0].instance != "p-web-production" {
		t.Errorf("up: %+v", got)
	}
	if got := s.fetchNsMetrics(ctx, "down"); len(got) != 0 {
		t.Errorf("down: %+v", got)
	}
	if n := len(dyn.Actions()); n != 0 {
		t.Errorf("%d kube calls, want 0", n)
	}
}

func TestEventCacheDropsExpiredEntries(t *testing.T) {
	t.Parallel()
	s := New(&kube.Client{Clientset: kubefake.NewSimpleClientset()}, "kuso")
	for i := range 50 {
		eventCache.Store(fmt.Sprintf("Failed/ns/gone-%d", i), eventCacheEntry{at: time.Now().Add(-2 * eventCacheTTL)})
	}
	s.pullFailure(context.Background(), "ns", "live")
	// The cache is the package's: other tests' pods may be in it.
	var left []any
	eventCache.Range(func(k, _ any) bool {
		if strings.HasPrefix(k.(string), "Failed/ns/") {
			left = append(left, k)
		}
		return true
	})
	if len(left) != 1 || left[0] != "Failed/ns/live" {
		t.Errorf("event cache holds %v, want only the live pod", left)
	}
}

// S-9: the drift poll (every 10s per open service) read the service live.
func TestGetDrift_ReadsTheServiceFromTheInformer(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRKuso: "KusoList", kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	})
	for _, sd := range []seed{
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 9000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	} {
		if err := dyn.Tracker().Create(sd.gvr, sd.obj, sd.obj.GetNamespace()); err != nil {
			t.Fatal(err)
		}
	}
	kc := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	kc.Cache = kube.NewCache(kc)
	kc.Cache.Start()
	t.Cleanup(kc.Cache.Stop)
	if !kc.Cache.WaitForSync(t.Context()) {
		t.Fatal("cache never synced")
	}
	s := New(kc, "kuso")
	dyn.ClearActions()
	d, err := s.GetDrift(context.Background(), "alpha", "web", "")
	if err != nil {
		t.Fatal(err)
	}
	if d.EnvName != "alpha-web-production" || len(d.SpecPending) == 0 {
		t.Errorf("report = %+v, want the env and its port drift", d)
	}
	for _, a := range dyn.Actions() {
		if a.GetVerb() == "get" && a.GetResource() == kube.GVRServices {
			t.Error("drift read the service live")
		}
	}
	if _, err := s.GetDrift(context.Background(), "alpha", "gone", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown service: %v", err)
	}
}
