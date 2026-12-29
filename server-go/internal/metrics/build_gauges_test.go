package metrics

import (
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func TestBuildGaugesKeepTheirCountWhenTheReadFails(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{kube.GVRBuilds: "KusoBuildList"})
	if err := dyn.Tracker().Create(kube.GVRBuilds, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoBuild",
		"metadata": map[string]any{"name": "b", "namespace": "kuso", "labels": map[string]any{"kuso.sislelabs.com/build-state": "queued"}},
		"spec":     map[string]any{},
	}}, "kuso"); err != nil {
		t.Fatal(err)
	}
	cs := fake.NewClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "b", Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/component": "kusobuild"}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	})
	down := false
	fail := func(k8stesting.Action) (bool, runtime.Object, error) {
		return down, nil, errors.New("apiserver timeout")
	}
	dyn.PrependReactor("list", "*", fail)
	cs.PrependReactor("list", "pods", fail)

	b := &buildQueueProbe{kc: &kube.Client{Clientset: cs, Dynamic: dyn}}
	for _, down = range []bool{false, true} {
		if q, r := b.snapshot(); q != 1 || r != 1 {
			t.Errorf("read failing=%v: %d queued, %d running, want 1 and 1", down, q, r)
		}
	}
	down = false
	if err := cs.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "kuso", "b"); err != nil {
		t.Fatal(err)
	}
	if _, r := b.snapshot(); r != 0 {
		t.Errorf("%d running after the last build pod went, want 0", r)
	}
}
