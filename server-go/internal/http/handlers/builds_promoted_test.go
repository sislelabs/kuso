package handlers

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// Production promoted from staging runs a build of the copy web-staging.
// web's list must hold it, newest first, so the Deployments tab shows it
// live and offers production's own earlier build as the rollback (H2).
func TestBuildList_HoldsTheBuildPromotedFromACopy(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRBuilds: "KusoBuildList",
	})
	seed := func(gvr schema.GroupVersionResource, kind, name string, labels, annos map[string]string, obj any) {
		t.Helper()
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		u.SetName(name)
		u.SetNamespace("kuso")
		u.SetLabels(labels)
		u.SetAnnotations(annos)
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	proj := map[string]string{kube.LabelProject: "p1"}
	copyRepo := builds.ServiceRepo("p1", "web-staging")
	seed(kube.GVRProjects, "KusoProject", "p1", nil, nil, &kube.KusoProject{})
	seed(kube.GVRServices, "KusoService", "p1-web", proj, nil, &kube.KusoService{Spec: kube.KusoServiceSpec{Project: "p1"}})
	seed(kube.GVRServices, "KusoService", "p1-web-staging", map[string]string{kube.LabelProject: "p1", kube.LabelEnv: "staging"},
		map[string]string{"kuso.sislelabs.com/env-group-source-service": "p1-web"}, &kube.KusoService{Spec: kube.KusoServiceSpec{Project: "p1"}})
	seed(kube.GVREnvironments, "KusoEnvironment", "p1-web-production",
		map[string]string{kube.LabelProject: "p1", kube.LabelService: "web", kube.LabelEnv: "production"},
		map[string]string{kube.AnnPromotedBuild: "p1-web-staging-b2"},
		&kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "p1", Service: "p1-web", Image: &kube.KusoImage{Repository: copyRepo, Tag: "t2"}}})
	build := func(name, svc, tag, started string) {
		seed(kube.GVRBuilds, "KusoBuild", name, map[string]string{kube.LabelProject: "p1", kube.LabelService: "p1-" + svc},
			map[string]string{"kuso.sislelabs.com/build-phase": "succeeded", "kuso.sislelabs.com/build-started-at": started},
			&kube.KusoBuild{Spec: kube.KusoBuildSpec{Project: "p1", Service: "p1-" + svc, Branch: "main", Image: &kube.KusoImage{Tag: tag}}})
	}
	build("p1-web-staging-b3", "web-staging", "t3", "2026-12-01T12:00:00Z") // never promoted
	build("p1-web-staging-b2", "web-staging", "t2", "2026-12-01T11:00:00Z")
	k := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	h := &BuildsHandler{Svc: builds.New(k, "kuso"), Logger: quietLogger()}
	ctx := context.Background()
	idx, err := h.Svc.PromotionIndex(ctx, "p1", "web")
	if err != nil {
		t.Fatal(err)
	}
	own := []buildSummary{{ID: "p1-web-b1", Status: "succeeded", StartedAt: "2026-12-01T10:00:00Z"}}
	out := mergeByTime(own, h.promotedCopyBuilds(ctx, "p1", "web", idx, own))
	stampPromotion(out, idx)
	if len(out) != 2 || out[0].ID != "p1-web-staging-b2" || out[1].ID != "p1-web-b1" {
		t.Fatalf("list = %+v", out)
	}
	if out[0].PromotedFrom != "web-staging" || len(out[0].LiveEnvs) != 1 || out[0].LiveEnvs[0] != "production" {
		t.Errorf("promoted build = %+v", out[0])
	}
}
