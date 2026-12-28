package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/db"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/kube"
)

// The page was empty for every pull request: it listed only services with
// previews.reviewUrl, which nothing could set.
func TestPreviewReview_ListsServicesWithAnAddress(t *testing.T) {
	d := openHandlerTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `TRUNCATE TABLE "PreviewReview" RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	rev, _, err := d.CreatePreviewReview(ctx, db.PreviewReview{Project: "shop", PRNumber: 7})
	if err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
	})
	seed := func(gvr schema.GroupVersionResource, kind string, obj any) {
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
	seed(kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "kuso"}})
	for name, host := range map[string]string{"web": "web-pr-7.example.com", "worker": ""} {
		fqn := "shop-" + name
		seed(kube.GVRServices, "KusoService", &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: fqn, Namespace: "kuso"}, Spec: kube.KusoServiceSpec{Project: "shop"}})
		seed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: fqn + "-pr-7", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop", kube.LabelEnv: "preview-pr-7"}},
			Spec:       kube.KusoEnvironmentSpec{Project: "shop", Service: fqn, Host: host},
		})
	}
	r := chi.NewRouter()
	(&httphandlers.PreviewReviewHandler{DB: d, Kube: &kube.Client{Dynamic: dyn}, Namespace: "kuso"}).Mount(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/reviews/"+rev.Token, nil))
	var view httphandlers.PublicReviewerView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
	var got []string
	for _, s := range view.Services {
		got = append(got, s.Service)
	}
	if !slices.Equal(got, []string{"web"}) {
		t.Errorf("services = %v, want only web", view.Services)
	}
}
