package handlers

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/trash"
)

// The bin named an env group's copy by its CR, "p-web-staging-production".
func TestTrashListed_LabelsEnvGroupCopy(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kube.GVRServices: "KusoServiceList"})
	seed := func(gvr schema.GroupVersionResource, kind string, obj any) {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	copyMeta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: "kuso",
			Labels:      map[string]string{kube.LabelProject: "p", kube.LabelEnv: "staging"},
			Annotations: map[string]string{kube.AnnEnvGroupSource: "p-web"}}
	}
	seed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{ObjectMeta: copyMeta("p-web-staging-production"),
		Spec: kube.KusoEnvironmentSpec{Project: "p", Service: "p-web-staging", Kind: "production"}})
	seed(kube.GVRServices, "KusoService", &kube.KusoService{ObjectMeta: copyMeta("p-web-staging"), Spec: kube.KusoServiceSpec{Project: "p"}})
	seed(kube.GVRServices, "KusoService", &kube.KusoService{Spec: kube.KusoServiceSpec{Project: "p"},
		ObjectMeta: metav1.ObjectMeta{Name: "p-web", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "p"}}})
	h := &TrashHandler{Kube: &kube.Client{Dynamic: dyn}}

	for _, c := range []struct{ kind, name, want string }{
		{trash.KindEnvironment, "p-web-staging-production", "web · staging"},
		{trash.KindService, "web-staging", "web · staging"},
		{trash.KindAddon, "db", ""},
	} {
		got := h.listed(context.Background(), db.TrashItem{Kind: c.kind, Project: "p", Name: c.name, Namespace: "kuso"})
		if got.Label != c.want || got.Name != c.name {
			t.Errorf("%s/%s: label %q name %q, want label %q", c.kind, c.name, got.Label, got.Name, c.want)
		}
	}

	// The service takes its staging copy along.
	got := h.listed(context.Background(), db.TrashItem{Kind: trash.KindService, Project: "p", Name: "web", Namespace: "kuso"})
	if len(got.Environments) != 1 || got.Environments[0] != "staging" {
		t.Errorf("environments = %v, want [staging]", got.Environments)
	}
}
