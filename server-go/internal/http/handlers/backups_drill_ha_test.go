package handlers

import (
	"context"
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
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// The user of an HA Postgres can't create a scratch database, so every drill
// was recorded as a failed one.
func TestDrill_HAPostgresIsRefusedUpFront(t *testing.T) {
	t.Parallel()
	addon := &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-db", Namespace: "kuso", Labels: map[string]string{"kuso.sislelabs.com/project": "shop"}},
		Spec:       kube.KusoAddonSpec{Project: "shop", Kind: "postgres", HA: true},
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(addon)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList",
	})
	if err := dyn.Tracker().Create(kube.GVRAddons, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	k := &kube.Client{Clientset: fake.NewSimpleClientset(), Dynamic: dyn}
	h := &BackupsHandler{Kube: k, Namespace: "kuso"}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("project", "shop")
	rctx.URLParams.Add("addon", "db")
	ctx := auth.WithClaimsForTest(context.WithValue(r.Context(), chi.RouteCtxKey, rctx), &auth.Claims{Permissions: []string{string(auth.PermSettingsAdmin)}})
	rr := httptest.NewRecorder()
	h.Drill(rr, r.WithContext(ctx))
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "--into") {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}
