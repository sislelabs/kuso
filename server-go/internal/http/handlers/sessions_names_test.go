package handlers

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/kube"
)

// The staging copy of box runs as box-staging with a production env CR;
// an undo preview must not tell the approver it touches production.
func TestSessionStepsNameAGroupCopyByItsGroup(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList",
	})
	for _, o := range []struct {
		gvr        schema.GroupVersionResource
		kind, name string
		obj        map[string]any
	}{
		{kube.GVRProjects, "KusoProject", "shop", map[string]any{}},
		{kube.GVREnvironments, "KusoEnvironment", "shop-box-staging-production", map[string]any{
			"metadata": map[string]any{"labels": map[string]any{kube.LabelEnv: "staging"}, "annotations": map[string]any{kube.AnnEnvGroupSource: "shop-box"}},
			"spec":     map[string]any{"project": "shop", "service": "shop-box-staging"},
		}},
	} {
		u := &unstructured.Unstructured{Object: o.obj}
		u.SetGroupVersionKind(o.gvr.GroupVersion().WithKind(o.kind))
		u.SetName(o.name)
		u.SetNamespace("kuso")
		if err := dyn.Tracker().Create(o.gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	h := &SessionsHandler{Kube: &kube.Client{Dynamic: dyn}, Namespace: "kuso"}
	steps := []undoStep{
		{Project: "shop", Kind: "environment", Name: "box-staging-production", Summary: "env production: env set MCPVAR"},
		{Project: "shop", Kind: "service", Name: "box", Summary: "env set A"},
	}
	h.nameEnvSteps(context.Background(), steps)
	if steps[0].Shown != "box/staging" || steps[0].Summary != "env staging: env set MCPVAR" {
		t.Errorf("env step = %+v", steps[0])
	}
	if steps[1].Shown != "" || steps[1].Summary != "env set A" {
		t.Errorf("service step changed: %+v", steps[1])
	}
}
