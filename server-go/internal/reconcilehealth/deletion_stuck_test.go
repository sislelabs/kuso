package reconcilehealth

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// A deleted env held by a foreign finalizer hung its host and said nothing.
func TestScan_ReportsDeletionHeldByFinalizer(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList",
	})
	env := func(name string, age time.Duration) *kube.KusoEnvironment {
		e := fixtureEnv(name, "kuso", "fin", "live", nil)
		when := metav1.NewTime(time.Now().Add(-age))
		e.DeletionTimestamp, e.Finalizers = &when, []string{"example.com/hold"}
		return e
	}
	for _, e := range []*kube.KusoEnvironment{env("fin-web-production", 20*time.Minute), env("fin-web-staging", time.Minute)} {
		u := toUnstructured(t, "KusoEnvironment", e)
		if err := dyn.Tracker().Create(kube.GVREnvironments, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	s := &Scanner{Kube: &kube.Client{Dynamic: dyn, Clientset: fake.NewSimpleClientset()}}
	rep, err := s.Scan(context.Background(), "kuso")
	if err != nil {
		t.Fatal(err)
	}
	var held []string
	for _, iss := range rep.Issues {
		if iss.Kind == KindDeletionStuck {
			held = append(held, iss.Resource+" "+iss.Summary)
		}
	}
	if len(held) != 1 || held[0] != "fin-web-production Deleted 20m0s ago but still held by finalizer example.com/hold, so it is not gone." {
		t.Fatalf("deletion issues = %q, want only the 20-minute-old one", held)
	}
}
