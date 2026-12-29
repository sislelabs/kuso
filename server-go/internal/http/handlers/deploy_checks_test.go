package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/fixbrief"
	"kuso/server/internal/kube"
)

func TestDeployChecksAndFixBrief(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRBuilds: "KusoBuildList", kube.GVRAddons: "KusoAddonList",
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
	seed(kube.GVRProjects, "KusoProject", "shop", nil, nil, &kube.KusoProject{})
	seed(kube.GVRServices, "KusoService", "shop-web", map[string]string{kube.LabelProject: "shop"}, nil, &kube.KusoService{Spec: kube.KusoServiceSpec{Project: "shop"}})
	for _, b := range []struct{ name, tag, started string }{{"shop-web-b1", "t1", "2026-12-01T10:00:00Z"}, {"shop-web-b2", "t2", "2026-12-01T11:00:00Z"}} {
		seed(kube.GVRBuilds, "KusoBuild", b.name, map[string]string{kube.LabelProject: "shop", kube.LabelService: "shop-web"},
			map[string]string{"kuso.sislelabs.com/build-phase": "succeeded", "kuso.sislelabs.com/build-started-at": b.started},
			&kube.KusoBuild{Spec: kube.KusoBuildSpec{Project: "shop", Service: "shop-web", Branch: "main", Image: &kube.KusoImage{Tag: b.tag}}})
	}
	at := time.Date(2026, 12, 1, 11, 5, 0, 0, time.UTC)
	row := &db.DeployVerdict{Namespace: "kuso", EnvName: "shop-web-production", Project: "shop", Service: "web", Env: "production",
		Build: "shop-web-b2", PreviousBuild: "shop-web-b1", DeployedAt: at, ServingSince: at, WindowEndsAt: at.Add(2 * time.Minute), State: "watching"}
	if _, err := d.InsertDeployVerdict(ctx, row); err != nil {
		t.Fatal(err)
	}
	row.State, row.Summary, row.DecidedAt = "regressed", "12.0% of requests answered 5xx (was 0.1%)", at.Add(2*time.Minute)
	if _, err := d.DecideDeployVerdict(ctx, *row); err != nil {
		t.Fatal(err)
	}

	k := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	svc := builds.New(k, "kuso")
	r := chi.NewRouter()
	(&DeployChecksHandler{DB: d, Builds: svc, Logger: quietLogger()}).Mount(r)
	(&BuildsHandler{Svc: svc, DB: d, Logger: quietLogger()}).Mount(r)
	get := func(path string, out any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "u1", Permissions: []string{string(auth.PermSettingsAdmin)}}))
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rr.Code, rr.Body)
		}
		if err := json.Unmarshal(rr.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}

	var checks []deployCheck
	get("/api/projects/shop/services/web/deploy-checks?env=production", &checks)
	if len(checks) != 1 || checks[0].State != "regressed" || checks[0].Build != "shop-web-b2" || checks[0].DecidedAt == nil {
		t.Fatalf("deploy checks = %+v", checks)
	}

	var list []buildSummary
	get("/api/projects/shop/services/web/builds", &list)
	for _, b := range list {
		switch b.ID {
		case "shop-web-b2":
			if len(b.DeployChecks) != 1 || b.DeployChecks[0].State != "regressed" || b.DeployChecks[0].Environment != "production" {
				t.Errorf("b2 deploy checks = %+v", b.DeployChecks)
			}
		case "shop-web-b1":
			if len(b.DeployChecks) != 0 {
				t.Errorf("b1 has a verdict it never got: %+v", b.DeployChecks)
			}
		}
	}

	var brief fixbrief.Brief
	get("/api/projects/shop/services/web/fix-brief", &brief)
	if brief.Status != "failing" || brief.FirstBad == nil || brief.FirstBad.ID != "shop-web-b2" || brief.LastGood == nil || brief.LastGood.ID != "shop-web-b1" {
		t.Fatalf("brief = %+v", brief)
	}
	if brief.Next.Kind != fixbrief.ActionRollback || brief.Next.Command != "kuso build rollback shop web --previous" || brief.ImageFrom != "t1" || brief.ImageTo != "t2" {
		t.Errorf("next = %+v, image %s→%s", brief.Next, brief.ImageFrom, brief.ImageTo)
	}
	if brief.CompareNote == "" {
		t.Error("no note on why the commit list is empty")
	}

	// An archived build whose record holds only the clone's exit code:
	// the log says the branch is gone, and the brief must say so too.
	if err := d.SaveBuildRecord(ctx, db.BuildRecord{BuildName: "shop-web-b0", Project: "shop", Service: "web", Branch: "gone",
		Status: "failed", StartedAt: "2026-12-01T09:00:00Z", ErrorMessage: "container exited with code 1 (clone)"}); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveBuildLog(ctx, "shop-web-b0", "shop", "web", "failed", "fatal: couldn't find remote ref refs/heads/gone\n"); err != nil {
		t.Fatal(err)
	}
	get("/api/projects/shop/services/web/fix-brief?build=shop-web-b0", &brief)
	if brief.Next.Kind != fixbrief.ActionSetBranch {
		t.Errorf("missing-branch build: next = %+v", brief.Next)
	}
}
