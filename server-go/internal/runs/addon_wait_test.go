package runs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/kube"
)

func initWaiting(since time.Duration) *corev1.PodStatus {
	return &corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{{Name: waitForAddonsContainer,
		State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(time.Now().Add(-since))}}}}}
}

// A run stuck in wait-for-addons read as "running" with no output, and a
// short timeout ended it with only "timed out after 60s". It is pending
// with the wait as the reason, which the timeout message then carries.
func TestObserve_AddonWaitIsTheReason(t *testing.T) {
	t.Parallel()
	p, _ := runFixture(t, nil, batchv1.JobStatus{Active: 1}, initWaiting(40*time.Second))
	r := observed(t, p)
	if r.Annotations[annRunPhase] != "pending" || !strings.Contains(r.Annotations[annRunMessage], "waiting for its addons") {
		t.Errorf("annotations = %v, want pending with the addon wait", r.Annotations)
	}
	p, _ = runFixture(t, nil, batchv1.JobStatus{Active: 1}, initWaiting(2*time.Second))
	if r := observed(t, p); r.Annotations[annRunPhase] != "pending" || r.Annotations[annRunMessage] != StillStarting {
		t.Errorf("a wait that only just began: %v, want only still starting", r.Annotations)
	}
}

func TestWaitingAddons(t *testing.T) {
	t.Parallel()
	out := `wait-for-addons: waiting for postgres at shop-db:5432
wait-for-addons: waiting for redis at shop-cache:6379
wait-for-addons: redis reachable at shop-cache:6379
`
	if got := waitingAddons(out); !slices.Equal(got, []addonTarget{{"postgres", "shop-db:5432"}}) {
		t.Errorf("waitingAddons = %v", got)
	}
}

func TestAddonStateNamesTheBin(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kube.GVRAddons: "KusoAddonList"})
	add := func(name string, ann map[string]string, stopped bool) {
		m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Annotations: ann},
			Spec:       kube.KusoAddonSpec{Project: "shop", Kind: "postgres", Stopped: stopped},
		})
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
		if err := dyn.Tracker().Create(kube.GVRAddons, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	add("shop-db", map[string]string{kube.AnnInBin: "item"}, true)
	add("shop-old", nil, true)
	add("shop-live", nil, false)
	s := &Service{Kube: &kube.Client{Dynamic: dyn}}
	for addr, want := range map[string]string{
		"shop-db:5432":                        "addon db is in the recycle bin; bring it back with `kuso trash restore shop addon/db`",
		"shop-db-pooler.kuso.svc:5432":        "addon db is in the recycle bin",
		"shop-old:5432":                       "addon old is stopped",
		"shop-live.kuso.svc.cluster.local:80": "addon live is not answering",
		"db.example.com:5432":                 "no addon of this project",
	} {
		if got := s.addonState(context.Background(), "kuso", addr); !strings.HasPrefix(got, want) {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
}
