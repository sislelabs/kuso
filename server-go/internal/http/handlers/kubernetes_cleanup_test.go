package handlers

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

func TestCleanupCompleted_KeepsTheJobOfAnUnfinishedRun(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kube.GVRRuns: "KusoRunList"})
	cs := kubefake.NewSimpleClientset()
	now := metav1.Now()
	for name, done := range map[string]bool{"open": false, "closed": true} {
		u := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": name, "namespace": "kuso"}, "spec": map[string]any{"done": done}}}
		u.SetGroupVersionKind(kube.GVRRuns.GroupVersion().WithKind("KusoRun"))
		if err := dyn.Tracker().Create(kube.GVRRuns, u, "kuso"); err != nil {
			t.Fatal(err)
		}
		if err := cs.Tracker().Add(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Status: batchv1.JobStatus{CompletionTime: &now}}); err != nil {
			t.Fatal(err)
		}
		if err := cs.Tracker().Add(&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: name}}},
			Status:     corev1.PodStatus{Phase: corev1.PodSucceeded},
		}); err != nil {
			t.Fatal(err)
		}
	}
	h := &KubernetesHandler{Kube: &kube.Client{Clientset: cs, Dynamic: dyn}, Logger: slog.Default()}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r = r.WithContext(auth.WithClaimsForTest(r.Context(), &auth.Claims{Permissions: []string{string(auth.PermSettingsAdmin)}}))
	rr := httptest.NewRecorder()
	h.CleanupCompleted(rr, r)
	jobs, err := cs.BatchV1().Jobs("kuso").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pods, err := cs.CoreV1().Pods("kuso").List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 1 || jobs.Items[0].Name != "open" || len(pods.Items) != 1 || pods.Items[0].Name != "open" {
		t.Errorf("%d %s: left %d jobs and %d pods, want the unfinished run's", rr.Code, rr.Body, len(jobs.Items), len(pods.Items))
	}
}
