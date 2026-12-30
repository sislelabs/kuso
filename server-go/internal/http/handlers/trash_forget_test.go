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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/trash"
)

// e2e-1: deleting for good what is already in the recycle bin takes its
// bin item with it, and a restore of an item whose objects are gone fails
// instead of answering "restored".
func TestDeleteNow_DropsTheBinItem(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRServices: "KusoServiceList", kube.GVRCrons: "KusoCronList", kube.GVRBuilds: "KusoBuildList", kube.GVRRuns: "KusoRunList",
		addons.GVRCNPGCluster: "ClusterList",
	})
	labels := func(extra ...string) map[string]string {
		m := map[string]string{kube.LabelProject: "shop"}
		for i := 0; i+1 < len(extra); i += 2 {
			m[extra[i]] = extra[i+1]
		}
		return m
	}
	seedDyn(t, dyn, kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "kuso", UID: "u1"}})
	for _, a := range []string{"cache", "queue", "files"} {
		seedDyn(t, dyn, kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "shop-" + a, Namespace: "kuso", Labels: labels()},
			Spec:       kube.KusoAddonSpec{Project: "shop", Kind: "redis"},
		})
	}
	seedDyn(t, dyn, kube.GVRServices, "KusoService", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web", Namespace: "kuso", Labels: labels(kube.LabelService, "web")},
		Spec:       kube.KusoServiceSpec{Project: "shop"},
	})
	for env, name := range map[string]string{"production": "shop-web-production", "qa": "shop-web-qa"} {
		seedDyn(t, dyn, kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: labels(kube.LabelService, "web", kube.LabelEnv, env)},
			Spec:       kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web", Kind: map[bool]string{true: "production", false: "custom"}[env == "production"]},
		})
	}
	kc := &kube.Client{Dynamic: dyn, Clientset: fake.NewSimpleClientset()}
	logger := slog.New(slog.DiscardHandler)
	psvc, asvc := projects.New(kc, "kuso"), addons.New(kc, "kuso")
	bin := &trash.Service{DB: d, Kube: kc, Namespace: "kuso", Projects: psvc, Addons: asvc, Retention: 48 * time.Hour, Logger: logger}
	r := chi.NewRouter()
	(&ProjectsHandler{Svc: psvc, DB: d, Bin: bin, Kube: kc, Namespace: "kuso", Logger: logger}).Mount(r)
	(&AddonsHandler{Svc: asvc, DB: d, Bin: bin, Logger: logger}).Mount(r)
	(&TrashHandler{Bin: bin, DB: d, Kube: kc, Logger: logger}).Mount(r)
	root := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
	do := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, path, nil).WithContext(auth.WithClaimsForTest(context.Background(), root)))
		return rec
	}
	binned := func(path string) {
		t.Helper()
		if rec := do(http.MethodDelete, path); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"inBin":true`) {
			t.Fatalf("DELETE %s: %d %s, want it in the bin", path, rec.Code, rec.Body)
		}
	}
	inBin := func() []string {
		t.Helper()
		items, err := d.ListTrash(context.Background(), "shop")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			out = append(out, it.Kind+"/"+it.Name)
		}
		return out
	}

	for _, tc := range []struct{ ref, path, now string }{
		{"addon/cache", "/api/projects/shop/addons/cache?confirm=cache", "&purgeData=true&now=true"},
		{"environment/shop-web-qa", "/api/projects/shop/envs/shop-web-qa", "?now=true"},
		{"service/web", "/api/projects/shop/services/web", "?now=true"},
	} {
		binned(tc.path)
		if got := inBin(); len(got) != 1 || got[0] != tc.ref {
			t.Fatalf("bin = %v, want %s", got, tc.ref)
		}
		if rec := do(http.MethodDelete, tc.path+tc.now); rec.Code >= 300 {
			t.Fatalf("DELETE %s%s: %d %s", tc.path, tc.now, rec.Code, rec.Body)
		}
		if got := inBin(); len(got) != 0 {
			t.Errorf("after deleting %s for good the bin still holds %v", tc.ref, got)
		}
	}

	// An item whose object went some other way: the restore says so.
	binned("/api/projects/shop/addons/queue?confirm=queue")
	if err := dyn.Resource(kube.GVRAddons).Namespace("kuso").Delete(context.Background(), "shop-queue", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	rec := do(http.MethodPost, "/api/projects/shop/trash/addon:queue/restore")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no longer exists") {
		t.Errorf("restore of an erased addon: %d %s, want 404 saying it no longer exists", rec.Code, rec.Body)
	}
	if got := inBin(); len(got) != 0 {
		t.Errorf("the bin still offers %v", got)
	}

	// An item that owes the purge of the data keeps owing it when a later
	// delete removes the addon and keeps the data.
	binned("/api/projects/shop/addons/files?confirm=files&purgeData=true")
	if rec := do(http.MethodDelete, "/api/projects/shop/addons/files?confirm=files&now=true"); rec.Code >= 300 {
		t.Fatalf("delete now: %d %s", rec.Code, rec.Body)
	}
	if rec := do(http.MethodPost, "/api/projects/shop/trash/addon:files/restore"); rec.Code != http.StatusNotFound {
		t.Errorf("restore of an erased addon whose data is still owed: %d %s, want 404", rec.Code, rec.Body)
	}
	items, err := d.ListTrash(context.Background(), "shop")
	if err != nil || len(items) != 1 || items[0].Name != "files" || !items[0].PurgeData {
		t.Errorf("bin = %+v (%v), want the files item that still purges the data", items, err)
	}
}
