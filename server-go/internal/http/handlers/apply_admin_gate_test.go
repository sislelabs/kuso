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

// kuso.yml asks for the role the API does for the same setting.
func TestApplyAsksForTheRoleOfEachSetting(t *testing.T) {
	t.Setenv("KUSO_TCP_PROXY_PORTS", "30000-30009")
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "gate-ed", "p1", db.ProjectRoleEditor)
	seedUserWithProjectRole(t, d, "gate-pa", "p1", db.ProjectRoleAdmin)
	editor := &auth.Claims{UserID: "gate-ed", Username: "ed"}
	projectAdmin := &auth.Claims{UserID: "gate-pa", Username: "pa"}
	admin := &auth.Claims{UserID: "admin", Permissions: []string{string(auth.PermSettingsAdmin)}}

	do := func(claims *auth.Claims, body string) *httptest.ResponseRecorder {
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
			kube.GVRAddons: "KusoAddonList", kube.GVRCrons: "KusoCronList", kube.GVRBuilds: "KusoBuildList", kube.GVRKuso: "KusoList",
		})
		for _, o := range []struct {
			gvr        schema.GroupVersionResource
			kind, name string
			spec       map[string]any
		}{
			{kube.GVRProjects, "KusoProject", "p1", map[string]any{"baseDomain": "p1.example.com"}},
			{kube.GVRAddons, "KusoAddon", "p1-db", map[string]any{"project": "p1", "kind": "postgres"}},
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
		r.Post("/api/projects/{project}/apply", h.Apply)
		req := httptest.NewRequest(http.MethodPost, "/api/projects/p1/apply", strings.NewReader("project: p1\n"+body))
		req = req.WithContext(auth.WithClaimsForTest(req.Context(), claims))
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr
	}
	const public = "addons: [{name: db, kind: postgres, publicTCP: {enabled: true}}]\n"
	const pooler = "addons: [{name: db, kind: postgres, pooler: {enabled: false, externalBackend: true, host: db.example.com}}]\n"
	for _, c := range []struct {
		name   string
		claims *auth.Claims
		body   string
		want   int
	}{
		{"editor, description", editor, "description: x\n", http.StatusOK},
		{"project admin, public port", projectAdmin, public, http.StatusForbidden},
		{"instance admin, public port", admin, public, http.StatusOK},
		{"project admin, quota", projectAdmin, "quota: {cpu: '8'}\n", http.StatusForbidden},
		{"instance admin, quota", admin, "quota: {cpu: '8'}\n", http.StatusOK},
		{"editor, pooler host", editor, pooler, http.StatusForbidden},
		{"project admin, pooler host", projectAdmin, pooler, http.StatusOK},
		{"editor, preview seed", editor, "services: [{name: w, runtime: dockerfile, previews: {seed: env}}]\n", http.StatusForbidden},
	} {
		rr := do(c.claims, c.body)
		if rr.Code != c.want || strings.Contains(rr.Body.String(), `"errors"`) {
			t.Errorf("%s: %d %s, want %d", c.name, rr.Code, rr.Body, c.want)
		}
	}
}
