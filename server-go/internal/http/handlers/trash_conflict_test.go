package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/trash"
)

func seedDyn(t *testing.T, dyn *dynamicfake.FakeDynamicClient, gvr schema.GroupVersionResource, kind string, obj any) {
	t.Helper()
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

// Re-creating the name of something in the recycle bin says that the bin
// holds it and how to restore or purge it, not a bare "already exists".
func TestCreate_NameHeldByBin(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	if _, err := d.DB.Exec(`DELETE FROM "TrashItem"`); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRServices: "KusoServiceList", kube.GVRCrons: "KusoCronList", kube.GVRBuilds: "KusoBuildList", kube.GVRRuns: "KusoRunList",
		addons.GVRCNPGCluster: "ClusterList",
	})
	seedDyn(t, dyn, kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "smoke", Namespace: "kuso", UID: "u1"}})
	seedDyn(t, dyn, kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "smoke-db", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "smoke"}},
		Spec:       kube.KusoAddonSpec{Project: "smoke", Kind: "postgres"},
	})
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-smoke-db-0", Namespace: "kuso",
		Labels: map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": "smoke-db", kube.LabelProject: "smoke"}}}
	kept := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-smoke-files-0", Namespace: "kuso",
		Labels: map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": "smoke-files"}}}
	keptConn := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "smoke-files-conn", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "smoke"}}}
	cs := fake.NewSimpleClientset(pvc, kept, keptConn)
	kc := &kube.Client{Dynamic: dyn, Clientset: cs}
	logger := slog.New(slog.DiscardHandler)
	psvc, asvc := projects.New(kc, "kuso"), addons.New(kc, "kuso")
	bin := &trash.Service{DB: d, Kube: kc, Namespace: "kuso", Projects: psvc, Addons: asvc, Retention: 48 * time.Hour, Logger: logger}
	r := chi.NewRouter()
	(&ProjectsHandler{Svc: psvc, DB: d, Bin: bin, Logger: logger}).Mount(r)
	(&AddonsHandler{Svc: asvc, DB: d, Bin: bin, Logger: logger}).Mount(r)
	root := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(auth.WithClaimsForTest(context.Background(), root)))
		return rec
	}
	held := func(rec *httptest.ResponseRecorder, ref string) {
		t.Helper()
		if rec.Code != http.StatusConflict {
			t.Fatalf("create: %d %s, want 409", rec.Code, rec.Body)
		}
		for _, want := range []string{"recycle bin", "kuso trash restore smoke " + ref, "kuso trash purge smoke " + ref} {
			if !strings.Contains(rec.Body.String(), want) {
				t.Errorf("create: %s\nmissing %q", rec.Body, want)
			}
		}
	}

	// Data an earlier delete kept has no object left to put in the bin:
	// --purge-data still reaches it.
	if rec := do(http.MethodDelete, "/api/projects/smoke/addons/files?confirm=files&purgeData=true", ""); rec.Code >= 300 {
		t.Fatalf("purge kept data: %d %s", rec.Code, rec.Body)
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims("kuso").Get(context.Background(), kept.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("kept data volume after --purge-data: %v", err)
	}

	if rec := do(http.MethodDelete, "/api/projects/smoke/addons/db?confirm=db", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"inBin":true`) {
		t.Fatalf("delete addon: %d %s", rec.Code, rec.Body)
	}
	held(do(http.MethodPost, "/api/projects/smoke/addons", `{"name":"db","kind":"postgres"}`), "addon/db")

	if rec := do(http.MethodDelete, "/api/projects/smoke?purgeData=true", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"inBin":true`) {
		t.Fatalf("delete project: %d %s", rec.Code, rec.Body)
	}
	held(do(http.MethodPost, "/api/projects", `{"name":"smoke"}`), "project/smoke")

	// --purge-data still goes to the bin, and the purge after it takes
	// the data too.
	items, err := d.ListTrash(context.Background(), "smoke")
	if err != nil {
		t.Fatal(err)
	}
	var proj *db.TrashItem
	for i := range items {
		if items[i].Kind == trash.KindProject {
			proj = &items[i]
		}
	}
	if proj == nil || !proj.PurgeData {
		t.Fatalf("project bin item = %+v, want one that purges data", proj)
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims("kuso").Get(context.Background(), pvc.Name, metav1.GetOptions{}); err != nil {
		t.Fatalf("the bin took the data before the purge: %v", err)
	}
	if err := bin.Purge(context.Background(), proj, false); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims("kuso").Get(context.Background(), pvc.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("data volume after the purge: %v", err)
	}
	if _, err := d.DB.Exec(`DELETE FROM "TrashItem"`); err != nil {
		t.Fatal(err)
	}

	// A plain conflict, with nothing in the bin, keeps its own message.
	seedDyn(t, dyn, kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "live", Namespace: "kuso"}})
	if rec := do(http.MethodPost, "/api/projects", `{"name":"live"}`); rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "recycle bin") {
		t.Errorf("live project: %d %s", rec.Code, rec.Body)
	}

	// Services and environments go through the same lookup, by short
	// name and by environment CR name.
	for _, it := range []db.TrashItem{
		{Kind: trash.KindService, Name: "web"},
		{Kind: trash.KindEnvironment, Name: "smoke-web-staging"},
	} {
		it.Project, it.Namespace, it.DeletedAt, it.PurgeAt = "smoke", "kuso", time.Now(), time.Now().Add(time.Hour)
		if err := d.InsertTrashItem(context.Background(), &it); err != nil {
			t.Fatal(err)
		}
	}
	if err := binHolds(context.Background(), bin, projects.ErrConflict, projects.ErrConflict, trash.KindService, "smoke", isName("web")); !strings.Contains(err.Error(), "kuso trash purge smoke service/web") {
		t.Errorf("service: %v", err)
	}
	if err := binHolds(context.Background(), bin, projects.ErrConflict, projects.ErrConflict, trash.KindEnvironment, "smoke", isName("smoke-web-staging")); !strings.Contains(err.Error(), "kuso trash purge smoke environment/smoke-web-staging") {
		t.Errorf("environment: %v", err)
	}
	// A service in the bin doesn't explain an addon of the same name.
	if err := binHolds(context.Background(), bin, addons.ErrConflict, addons.ErrConflict, trash.KindAddon, "smoke", isName("web")); err != addons.ErrConflict {
		t.Errorf("addon web: %v", err)
	}
}
