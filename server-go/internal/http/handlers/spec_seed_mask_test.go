package handlers

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/crons"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/spec"
)

// An editor reads the seed command masked, in the export and in a plan, and
// applying the export back keeps the stored one.
func TestSpecMasksPreviewSeed(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "seed-ed", "p1", db.ProjectRoleEditor)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRCrons: "KusoCronList", kube.GVRBuilds: "KusoBuildList", kube.GVRKuso: "KusoList",
	})
	const seed = "PGPASSWORD=hunter2 npm run seed"
	for _, o := range []struct {
		gvr        schema.GroupVersionResource
		kind, name string
		spec       map[string]any
	}{
		{kube.GVRProjects, "KusoProject", "p1", map[string]any{"baseDomain": "p1.example.com"}},
		{kube.GVRServices, "KusoService", "p1-web", map[string]any{"project": "p1", "runtime": "dockerfile", "port": int64(8080),
			"previews": map[string]any{"seed": seed}}},
	} {
		if _, err := dyn.Resource(o.gvr).Namespace("kuso").Create(t.Context(), &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": o.kind,
			"metadata": map[string]any{"name": o.name, "namespace": "kuso", "labels": map[string]any{kube.LabelProject: "p1"}}, "spec": o.spec,
		}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	k := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	h := &ProjectsHandler{DB: d, Logger: slog.Default(), Kube: k, Namespace: "kuso",
		Reconciler: &spec.Reconciler{Projects: projects.New(k, "kuso"), Addons: addons.New(k, "kuso"), Crons: crons.New(k, "kuso")}}
	r := chi.NewRouter()
	r.Get("/api/projects/{project}/spec", h.Spec)
	r.Post("/api/projects/{project}/apply", h.Apply)
	do := func(method, path, body string) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/projects/p1/"+path, strings.NewReader(body))
		req = req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "seed-ed", Username: "ed"}))
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, rr.Code, rr.Body)
		}
		return rr.Body.String()
	}
	out := do(http.MethodGet, "spec", "")
	if strings.Contains(out, "hunter2") || !strings.Contains(out, "npm run seed") {
		t.Errorf("export: %s", out)
	}
	if plan := do(http.MethodPost, "apply?dryRun=1", strings.Replace(out, "npm run seed", "npm run other", 1)); strings.Contains(plan, "hunter2") {
		t.Errorf("plan: %s", plan)
	}
	if res := do(http.MethodPost, "apply", strings.Replace(out, "port: 8080", "port: 9090", 1)); strings.Contains(res, `"errors"`) {
		t.Errorf("apply: %s", res)
	}
	svc, err := k.GetKusoService(t.Context(), "kuso", "p1-web")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Port != 9090 || svc.Spec.Previews == nil || svc.Spec.Previews.Seed != seed {
		t.Errorf("port %d, previews %+v", svc.Spec.Port, svc.Spec.Previews)
	}
}
