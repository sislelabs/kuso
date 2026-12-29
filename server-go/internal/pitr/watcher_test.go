package pitr

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// A finished restore is sealed (spec.restoreFrom.finished, which drops its
// internet egress) before it is reported done.
func TestWatcher_SealsFinishedRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cr := &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "p-copy", Namespace: "kuso"},
		Spec:       kube.KusoAddonSpec{Project: "p", Kind: "postgres", RestoreFrom: &kube.KusoAddonRestoreFrom{ID: "r", SourceAddon: "p-db"}},
	}
	m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(cr)
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList"}, u)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p-copy-0", Namespace: "kuso", Labels: map[string]string{kube.LabelEgressPublic: "true"}},
		Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
			Name:  "pitr-recover",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: `{"restored":"r","recoveredTo":"x"}`}},
		}}},
	}
	cs := kubefake.NewSimpleClientset(pod)
	kc := &kube.Client{Clientset: cs, Dynamic: dyn}
	w := &Watcher{Kube: kc, Namespace: "kuso", Logger: slog.New(slog.DiscardHandler)}
	get := func() *kube.KusoAddon {
		a, err := kc.GetKusoAddon(ctx, "kuso", "p-copy")
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	if st, err := RestoreStatus(ctx, kc, "kuso", get()); err != nil || st.Phase != RestoreRunning {
		t.Fatalf("status before sealing = %+v %v", st, err)
	}
	w.tick(ctx)
	w.tick(ctx)
	a := get()
	if !a.Spec.RestoreFrom.Finished || a.Annotations[RestoreResultAnnotation] != "" {
		t.Fatalf("after the restore: finished=%t annotations=%v", a.Spec.RestoreFrom.Finished, a.Annotations)
	}
	pod.Labels = nil
	update := func() {
		t.Helper()
		if _, err := cs.CoreV1().Pods("kuso").Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	update()
	w.tick(ctx)
	// The data is in, but Postgres is not serving it yet.
	if st, err := RestoreStatus(ctx, kc, "kuso", get()); err != nil || st.Phase != RestoreRunning || st.Message != restoreStarting {
		t.Fatalf("status before the database is ready = %+v %v", st, err)
	}
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "postgres", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff", Message: "back-off"}}}}
	update()
	if st, err := RestoreStatus(ctx, kc, "kuso", get()); err != nil || st.Phase != RestoreRunning || !strings.Contains(st.Message, "CrashLoopBackOff") {
		t.Fatalf("status of a database that won't start = %+v %v", st, err)
	}
	pod.Status.ContainerStatuses = nil
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	update()
	w.tick(ctx)
	if st, err := RestoreStatus(ctx, kc, "kuso", get()); err != nil || st.Phase != RestoreDone {
		t.Fatalf("status after sealing = %+v %v", st, err)
	}
}
