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

// Two services' staging environments share staging's own database. With one
// in the bin, deleting the other stops the database; it must be neither
// dropped while the first can still come back, nor left stopped when it does.
func TestRestoreEnv_BringsBackItsScopeAddons(t *testing.T) {
	t.Parallel()
	for _, purgeSibling := range []bool{false, true} {
		d := dbtest.Open(t)
		ctx := context.Background()
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList",
			kube.GVRServices: "KusoServiceList", kube.GVRCrons: "KusoCronList", kube.GVRBuilds: "KusoBuildList", kube.GVRRuns: "KusoRunList",
			addons.GVRCNPGCluster: "ClusterList",
		})
		seedDyn(t, dyn, kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "kuso", UID: "u1"}})
		seedDyn(t, dyn, kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "shop-db-staging", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop", kube.LabelEnv: "staging"}},
			Spec:       kube.KusoAddonSpec{Project: "shop", Kind: "postgres"},
		})
		for _, svc := range []string{"web", "api"} {
			seedDyn(t, dyn, kube.GVRServices, "KusoService", &kube.KusoService{
				ObjectMeta: metav1.ObjectMeta{Name: "shop-" + svc, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop", kube.LabelService: svc}},
				Spec:       kube.KusoServiceSpec{Project: "shop"},
			})
			seedDyn(t, dyn, kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
				ObjectMeta: metav1.ObjectMeta{Name: "shop-" + svc + "-staging", Namespace: "kuso",
					Labels: map[string]string{kube.LabelProject: "shop", kube.LabelService: svc, kube.LabelEnv: "staging"}},
				Spec: kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-" + svc, Kind: "custom"},
			})
		}
		kc := &kube.Client{Dynamic: dyn, Clientset: fake.NewSimpleClientset()}
		logger := slog.New(slog.DiscardHandler)
		psvc, asvc := projects.New(kc, "kuso"), addons.New(kc, "kuso")
		bin := &trash.Service{DB: d, Kube: kc, Namespace: "kuso", Projects: psvc, Addons: asvc, Retention: 48 * time.Hour, Logger: logger}
		r := chi.NewRouter()
		(&ProjectsHandler{Svc: psvc, DB: d, Bin: bin, Kube: kc, Namespace: "kuso", Logger: logger}).Mount(r)
		(&TrashHandler{Bin: bin, DB: d, Kube: kc, Logger: logger}).Mount(r)
		root := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
		do := func(method, path string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(method, path, nil).WithContext(auth.WithClaimsForTest(ctx, root)))
			return rec
		}
		addon := func(when string) *kube.KusoAddon {
			t.Helper()
			a, err := kc.GetKusoAddon(ctx, "kuso", "shop-db-staging")
			if err != nil {
				t.Fatalf("purgeSibling=%v, %s: staging's database: %v", purgeSibling, when, err)
			}
			return a
		}
		for _, env := range []string{"shop-web-staging", "shop-api-staging"} {
			if rec := do(http.MethodDelete, "/api/projects/shop/envs/"+env); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"inBin":true`) {
				t.Fatalf("delete %s: %d %s", env, rec.Code, rec.Body)
			}
		}
		if a := addon("both in the bin"); !kube.InBin(a.Annotations) {
			t.Fatalf("staging's database was not stopped with its last environment")
		}
		if purgeSibling {
			if rec := do(http.MethodDelete, "/api/projects/shop/trash/environment:shop-api-staging?confirm=shop-api-staging"); rec.Code >= 300 {
				t.Fatalf("purge api's staging: %d %s", rec.Code, rec.Body)
			}
			addon("after the sibling's purge")
		}
		if rec := do(http.MethodPost, "/api/projects/shop/trash/environment:shop-web-staging/restore"); rec.Code != http.StatusOK {
			t.Fatalf("restore web's staging: %d %s", rec.Code, rec.Body)
		}
		if a := addon("after the restore"); kube.InBin(a.Annotations) || a.Spec.Stopped {
			t.Errorf("purgeSibling=%v: web's staging is back and its database is still in the bin (stopped=%v)", purgeSibling, a.Spec.Stopped)
		}
		if !purgeSibling {
			// api's staging comes back later without stopping it again.
			if rec := do(http.MethodPost, "/api/projects/shop/trash/environment:shop-api-staging/restore"); rec.Code != http.StatusOK {
				t.Fatalf("restore api's staging: %d %s", rec.Code, rec.Body)
			}
			if a := addon("after both restores"); kube.InBin(a.Annotations) || a.Spec.Stopped {
				t.Errorf("after both restores the database is stopped=%v, in bin=%v", a.Spec.Stopped, kube.InBin(a.Annotations))
			}
		}
	}
}
