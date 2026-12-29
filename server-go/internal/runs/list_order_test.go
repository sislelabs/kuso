package runs

import (
	"context"
	"fmt"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func TestList_NewestFirst(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	var crs []*kube.KusoRun
	for i := 1; i <= 8; i++ {
		crs = append(crs, &kube.KusoRun{
			ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("bar-web-%02d", i), Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "bar"}, CreationTimestamp: metav1.NewTime(base.Add(time.Duration(i) * time.Minute))},
			Spec: kube.KusoRunSpec{Project: "bar", Service: "bar-web", Command: []string{"echo"}},
		})
	}
	kinds := map[schema.GroupVersionResource]string{kube.GVRRuns: "KusoRunList", kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList", kube.GVRCrons: "KusoCronList"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds)
	for _, r := range crs {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(r)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(kube.GVRRuns.GroupVersion().WithKind("KusoRun"))
		if err := dyn.Tracker().Create(kube.GVRRuns, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	kc := &kube.Client{Clientset: kubefake.NewSimpleClientset(), Dynamic: dyn}
	kc.Cache = kube.NewCache(kc)
	kc.Cache.Start()
	t.Cleanup(kc.Cache.Stop)
	s := &Service{Kube: kc, Namespace: "kuso"}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if !kc.Cache.WaitForSync(ctx) {
		t.Fatal("cache never synced")
	}
	for try := 0; try < 4; try++ {
		out, err := s.List(ctx, "bar", "web")
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		sorted := true
		for i, r := range out {
			names = append(names, r.Name[len("bar-web-"):])
			if i > 0 && r.CreationTimestamp.After(out[i-1].CreationTimestamp.Time) {
				sorted = false
			}
		}
		if !sorted {
			t.Errorf("list %d (want 08..01): %v", try, names)
		}
	}
}
