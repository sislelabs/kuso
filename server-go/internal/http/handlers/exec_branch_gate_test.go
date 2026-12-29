package handlers

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

func execBranchRouter(t *testing.T, d *db.DB) http.Handler {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
			kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList",
			kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList", kube.GVRBuilds: "KusoBuildList",
		})
	seed := func(gvr schema.GroupVersionResource, kind, name string, labels map[string]string, obj any) {
		t.Helper()
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetAPIVersion("application.kuso.sislelabs.com/v1alpha1")
		u.SetKind(kind)
		u.SetName(name)
		u.SetNamespace("kuso")
		u.SetLabels(labels)
		if _, err := dyn.Resource(gvr).Namespace("kuso").Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	lbl := func(service, env string) map[string]string {
		return map[string]string{kube.LabelProject: "p1", kube.LabelService: service, kube.LabelEnv: env}
	}
	env := func(service, kind, branch string) *kube.KusoEnvironment {
		return &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "p1", Service: service, Kind: kind, Branch: branch}}
	}
	repo := func(branch string) *kube.KusoRepoRef {
		return &kube.KusoRepoRef{URL: "https://bot:deploy-tok@github.com/acme/web", DefaultBranch: branch}
	}
	seed(kube.GVRProjects, "KusoProject", "p1", nil, &kube.KusoProject{Spec: kube.KusoProjectSpec{DefaultRepo: repo("main")}})
	seed(kube.GVRServices, "KusoService", "p1-web", map[string]string{kube.LabelProject: "p1"},
		&kube.KusoService{Spec: kube.KusoServiceSpec{Project: "p1", Port: 8080}})
	seed(kube.GVRServices, "KusoService", "p1-web-staging", map[string]string{kube.LabelProject: "p1", kube.LabelEnv: "staging"},
		&kube.KusoService{Spec: kube.KusoServiceSpec{Project: "p1", Repo: repo("develop")}})
	seed(kube.GVREnvironments, "KusoEnvironment", "p1-web-production", lbl("web", "production"), env("p1-web", "production", "main"))
	seed(kube.GVREnvironments, "KusoEnvironment", "p1-web-qa", lbl("web", "qa"), env("p1-web", "production", "qa"))
	seed(kube.GVREnvironments, "KusoEnvironment", "p1-web-pr-7", lbl("web", "preview-pr-7"), env("p1-web", "preview", "feature"))
	seed(kube.GVREnvironments, "KusoEnvironment", "p1-web-staging-staging", lbl("web-staging", "staging"), env("p1-web-staging", "production", "develop"))

	k := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	h := &ProjectsHandler{Svc: projects.New(k, "kuso"), Kube: k, DB: d, Logger: quietLogger(), Namespace: "kuso",
		Audit: &audit.Service{DB: d, Enabled: true}}
	r := chi.NewRouter()
	r.Patch("/api/projects/{project}", h.Update)
	r.Post("/api/projects/{project}/services/{service}/envs", h.AddEnvironment)
	r.Patch("/api/projects/{project}/env-groups/{name}/services/{service}/branch", h.SetEnvGroupServiceBranch)
	r.Post("/api/projects/{project}/revisions/{id}/revert", h.RevertRevision)
	return r
}

// S-2 (2026-11-30): the branch, repo and path a service builds from are
// admin-gated on the service, but the same choice one level up (the
// project's default repo, a new environment, an env-group branch, or a
// revert of one) took only the editor role.
func TestBranchChoicesNeedProjectAdmin(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "ed-branch", "p1", db.ProjectRoleEditor)
	editor := &auth.Claims{UserID: "ed-branch", Username: "ed"}
	if err := d.InsertRevision(context.Background(), db.Revision{ID: "s2-branch", Project: "p1", Kind: "environment", Name: "web-qa",
		Snapshot: []byte(`{"op":"environment.branch","service":"web","env":"qa","branch":"old"}`)}); err != nil {
		t.Fatal(err)
	}
	const (
		proj  = "/api/projects/p1"
		envs  = "/api/projects/p1/services/web/envs"
		group = "/api/projects/p1/env-groups/staging/services/web/branch"
	)
	cases := []struct {
		name, method, path, body string
		editorWant, adminWant    int
	}{
		{"default branch", http.MethodPatch, proj, `{"defaultRepo":{"defaultBranch":"evil"}}`, 403, 200},
		{"default path", http.MethodPatch, proj, `{"defaultRepo":{"path":"attacker"}}`, 403, 200},
		{"unchanged repo", http.MethodPatch, proj, `{"description":"x","defaultRepo":{"url":"https://github.com/acme/web.git","defaultBranch":"main"}}`, 200, 200},
		{"other settings", http.MethodPatch, proj, `{"description":"x"}`, 200, 200},
		{"env on untracked branch", http.MethodPost, envs, `{"name":"x","branch":"evil"}`, 403, 201},
		{"env on a preview's branch", http.MethodPost, envs, `{"name":"x","branch":"feature"}`, 403, 201},
		{"env on a tracked branch", http.MethodPost, envs, `{"name":"x","branch":"qa"}`, 201, 201},
		{"tracked branch sharing production addons", http.MethodPost, envs, `{"name":"x","branch":"qa","shareAddons":true}`, 403, 201},
		{"production branch sharing addons", http.MethodPost, envs, `{"name":"x","branch":"main","shareAddons":true}`, 201, 201},
		{"group branch", http.MethodPatch, group, `{"branch":"evil"}`, 403, 204},
		{"group branch unchanged", http.MethodPatch, group, `{"branch":"develop"}`, 204, 204},
		{"group branch to production's", http.MethodPatch, group, `{"branch":"main"}`, 204, 204},
		{"revert an env branch", http.MethodPost, "/api/projects/p1/revisions/s2-branch/revert", ``, 403, 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, who := range []struct {
				role   string
				claims *auth.Claims
				want   int
			}{{"editor", editor, c.editorWant}, {"admin", auditAdmin, c.adminWant}} {
				r := execBranchRouter(t, d)
				if rr := auditDo(t, r, who.claims, c.method, c.path, c.body); rr.Code != who.want {
					t.Errorf("%s: %d %s, want %d", who.role, rr.Code, rr.Body.String(), who.want)
				}
			}
		})
	}
}

// S-7: a project settings change must leave a row in the audit chain, with
// what changed and without the repo's deploy token.
func TestAudit_ProjectUpdateAndEnvironmentBranch(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	r := execBranchRouter(t, d)
	if rr := auditDo(t, r, auditAdmin, http.MethodPatch, "/api/projects/p1",
		`{"baseDomain":"apps.example.com","defaultRepo":{"url":"https://bot:other-tok@github.com/acme/other","defaultBranch":"release"}}`); rr.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rr.Code, rr.Body.String())
	}
	expectOneAuditRow(t, d, "project.update", "defaultRepo.defaultBranch: main -> release", "-tok")
	if msg := auditRowsFor(t, d, "project.update")[0].message; !strings.Contains(msg, "baseDomain") || !strings.Contains(msg, "acme/other") {
		t.Errorf("row misses a changed field: %s", msg)
	}
	if rr := auditDo(t, r, auditAdmin, http.MethodPatch, "/api/projects/p1", `{"baseDomain":"apps.example.com"}`); rr.Code != http.StatusOK {
		t.Fatalf("no-op update: %d", rr.Code)
	}
	expectOneAuditRow(t, d, "project.update", "", "")

	if rr := auditDo(t, r, auditAdmin, http.MethodPost, "/api/projects/p1/services/web/envs", `{"name":"x","branch":"evil"}`); rr.Code != http.StatusCreated {
		t.Fatalf("add env: %d %s", rr.Code, rr.Body.String())
	}
	expectOneAuditRow(t, d, "environment.create", "evil", "")
	if rr := auditDo(t, r, auditAdmin, http.MethodPatch, "/api/projects/p1/env-groups/staging/services/web/branch", `{"branch":"hotfix"}`); rr.Code != http.StatusNoContent {
		t.Fatalf("group branch: %d %s", rr.Code, rr.Body.String())
	}
	expectOneAuditRow(t, d, "environment.branch", "hotfix", "")
}
