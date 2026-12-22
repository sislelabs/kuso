package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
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

// worker last built long before its busy sibling's 150 builds and runs an
// older build than its newest: the canvas still names both.
func TestLatestPerService_QuietServiceNextToABusyOne(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ctx := context.Background()
	if err := d.DeleteBuildRecordsForProject(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "BuildRecord"("buildName","project","service","branch","commitSha","status","createdAt")
		SELECT 'p1-web-' || g, 'p1', 'web', 'main', 'aaa', 'succeeded', now() - interval '1 day' + g * interval '1 second'
		  FROM generate_series(1, 150) g
		UNION ALL VALUES ('p1-worker-1', 'p1', 'worker', 'main', 'bbb', 'succeeded', now() - interval '9 days'),
		                 ('p1-worker-2', 'p1', 'worker', 'main', 'ccc', 'failed', now() - interval '8 days')`); err != nil {
		t.Fatal(err)
	}
	env := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "p1", Service: "p1-worker"}}
	env.APIVersion, env.Kind = kube.GVREnvironments.GroupVersion().String(), "KusoEnvironment"
	env.Name, env.Namespace = "p1-worker-production", "kuso"
	env.Labels = map[string]string{kube.LabelProject: "p1", kube.LabelService: "worker", kube.LabelEnv: "production"}
	env.Annotations = map[string]string{kube.AnnPromotedBuild: "p1-worker-1"}
	objs := []any{env}
	for _, s := range []string{"web", "worker"} {
		svc := &kube.KusoService{Spec: kube.KusoServiceSpec{Project: "p1"}}
		svc.APIVersion, svc.Kind = kube.GVRServices.GroupVersion().String(), "KusoService"
		svc.Name, svc.Namespace, svc.Labels = "p1-"+s, "kuso", map[string]string{kube.LabelProject: "p1"}
		objs = append(objs, svc)
	}
	proj := &kube.KusoProject{}
	proj.APIVersion, proj.Kind, proj.Name, proj.Namespace = kube.GVRProjects.GroupVersion().String(), "KusoProject", "p1", "kuso"
	objs = append(objs, proj)
	us := make([]runtime.Object, len(objs))
	for i, o := range objs {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(o)
		if err != nil {
			t.Fatal(err)
		}
		us[i] = &unstructured.Unstructured{Object: m}
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRBuilds: "KusoBuildList",
	}, us...)
	h := &BuildsHandler{Svc: builds.New(&kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}, "kuso"), DB: d, Logger: quietLogger()}
	r := chi.NewRouter()
	h.Mount(r)
	req := httptest.NewRequest(http.MethodGet, "/api/projects/p1/builds/latest?env=production", nil)
	req = req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "u1", Permissions: []string{string(auth.PermSettingsAdmin)}}))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	var out map[string]buildSummary
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if out["web"].ID != "p1-web-150" || out["worker"].ID != "p1-worker-2" {
		t.Fatalf("latest = %+v", out)
	}
	if live := out["worker"].Live; live == nil || live.ID != "p1-worker-1" || live.Ref != "bbb" {
		t.Errorf("worker live = %+v, want build 1 with its commit", live)
	}
}
