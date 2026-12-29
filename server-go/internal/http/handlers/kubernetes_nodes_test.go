package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"kuso/server/internal/kube"
	"kuso/server/internal/pkgupdates"
)

// The read is shared by every open tab: the first one closing must not leave
// the others with an empty answer, now or from the cache.
func TestNodeMetrics_ClosedTabDoesNotBlankOthers(t *testing.T) {
	reset := func() {
		nodeMetricsCache.mu.Lock()
		nodeMetricsCache.entry = nodeMetricsEntry{}
		nodeMetricsCache.mu.Unlock()
	}
	reset()
	t.Cleanup(reset)
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[{"metadata":{"name":"n1"},"usage":{"cpu":"500m","memory":"1Gi"}}]}`)
	}))
	t.Cleanup(srv.Close)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	kc := &kube.Client{Clientset: cs}

	down.Store(true)
	if u := nodeMetrics(t.Context(), kc, nil); len(u) != 0 {
		t.Fatalf("metrics API down: %v", u)
	}
	down.Store(false)
	closed, cancel := context.WithCancel(t.Context())
	cancel()
	if u := nodeMetrics(closed, kc, nil); u["n1"].CPUMilli != 500 {
		t.Errorf("shared read = %v, want n1 at 500m", u)
	}
}

// Nodes, their updates and the crons' run state are polled by open tabs, so
// a warm cache answers them without a LIST.
func TestPolledReadsUseTheCache(t *testing.T) {
	t.Parallel()
	sched := metav1.NewTime(time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC))
	cs := kubefake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n2"}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}},
		&batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/name": "kusocron"}},
			Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c"}}}}}}},
			Status: batchv1.CronJobStatus{LastScheduleTime: &sched},
		},
	)
	kc := &kube.Client{Clientset: cs, Dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	})}
	kc.Cache = kube.NewCache(kc)
	kc.Cache.Start()
	t.Cleanup(kc.Cache.Stop)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if !kc.Cache.WaitForSync(ctx) {
		t.Fatal("cache not synced")
	}
	cs.ClearActions()

	nodes, err := kc.ListNodesOrLive(ctx)
	if err != nil || len(nodes) != 2 || nodes[0].Name != "n1" {
		t.Errorf("nodes = %v %v, want n1 then n2", nodes, err)
	}
	if adv, err := (&pkgupdates.Watcher{Kube: kc}).List(ctx); err != nil || len(adv) != 2 {
		t.Errorf("updates = %v %v", adv, err)
	}
	out := withCronJobStatus(ctx, kc, []kube.KusoCron{{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "kuso"}}})
	if out[0].Status["lastScheduleTime"] != "2026-12-22T03:00:00Z" {
		t.Errorf("cron status = %v", out[0].Status)
	}
	if a := cs.Actions(); len(a) != 0 {
		t.Errorf("went to the apiserver: %v", a)
	}
	cjs, _ := kc.Cache.ListCronJobs("kuso", labels.Everything())
	if len(cjs) != 1 || len(cjs[0].Spec.JobTemplate.Spec.Template.Spec.Containers) != 0 {
		t.Errorf("the cache keeps the pod template: %+v", cjs)
	}
}
