package handlers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/spec"
)

// costRig is project "shop": web in production (1 × 100m/256Mi, a 2Gi
// disk) and staging, and addon db (small postgres).
func costRig(t *testing.T) *ProjectsHandler {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList",
	})
	seed := func(gvr schema.GroupVersionResource, kind, name string, labels map[string]string, obj any) {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		u.SetName(name)
		u.SetNamespace("kuso")
		u.SetLabels(labels)
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	one := 1
	res := map[string]any{"requests": map[string]any{"cpu": "100m", "memory": "256Mi"}}
	seed(kube.GVREnvironments, "KusoEnvironment", "shop-web-production",
		map[string]string{kube.LabelProject: "shop", kube.LabelEnv: "production"},
		&kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web", Kind: "production", Resources: res, ReplicaCount: &one,
			Volumes: []kube.KusoVolume{{Name: "data", SizeGi: 2}}}})
	seed(kube.GVREnvironments, "KusoEnvironment", "shop-web-staging",
		map[string]string{kube.LabelProject: "shop", kube.LabelEnv: "staging"},
		&kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web", Resources: res, ReplicaCount: &one}})
	seed(kube.GVRAddons, "KusoAddon", "shop-db", map[string]string{kube.LabelProject: "shop"},
		&kube.KusoAddon{Spec: kube.KusoAddonSpec{Project: "shop", Kind: "postgres", Size: "small"}})
	seed(kube.GVRProjects, "KusoProject", "shop", nil, &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "shop"}})
	return &ProjectsHandler{Kube: &kube.Client{Dynamic: dyn}, Namespace: "kuso", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestPlanCost_LinesForWhatChanges(t *testing.T) {
	t.Parallel()
	h := costRig(t)
	two := 2
	f := &spec.File{Project: "shop",
		Services: []spec.ServiceSpec{{Name: "web", Scale: &spec.ScaleSpec{Min: &two}}},
		Addons:   []spec.AddonSpec{{Name: "db", Kind: "postgres", Size: "medium"}, {Name: "cache", Kind: "valkey"}},
	}
	plan := &spec.Plan{}
	c := h.planCost(t.Context(), "kuso", f, plan)
	if c == nil {
		t.Fatal("no cost")
	}
	got := map[string]string{}
	for _, l := range c.Lines {
		got[l.Resource] = l.Delta
	}
	want := map[string]string{
		"service:web": "+0.1 vCPU, +256 MiB memory",
		"addon:db":    "+0.15 vCPU, +256 MiB memory, +15 GiB disk",
		"addon:cache": "+0.05 vCPU, +96 MiB memory, +5 GiB disk",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s delta = %q, want %q (all: %v)", k, got[k], v, got)
		}
	}
	if len(c.Lines) != 3 || c.Delta == "" {
		t.Fatalf("plan cost = %+v", c)
	}
}

func TestPlanCost_ReadsResourcesAndCountsWhatStays(t *testing.T) {
	t.Parallel()
	h := costRig(t)
	three := 3
	f := &spec.File{Project: "shop", Services: []spec.ServiceSpec{{Name: "big", Scale: &spec.ScaleSpec{Min: &three},
		Resources: &spec.ResourcesSpec{Requests: map[string]string{"cpu": "2", "memory": "4Gi"}}}}}
	c := h.planCost(t.Context(), "kuso", f, &spec.Plan{})
	if c == nil || c.Delta != "+6 vCPU, +12 GiB memory" {
		t.Fatalf("new service: %+v", c)
	}
	// web (0.1 vCPU, 256 MiB, 2 GiB) and db (0.1, 256 MiB, 5 GiB) stay.
	if c.Before.Text != "0.2 vCPU, 512 MiB memory, 7 GiB disk" || c.After.Text != "6.2 vCPU, 12.5 GiB memory, 7 GiB disk" {
		t.Fatalf("totals: %q then %q", c.Before.Text, c.After.Text)
	}

	f.Services = []spec.ServiceSpec{{Name: "web", Resources: &spec.ResourcesSpec{Requests: map[string]string{"cpu": "1", "memory": "256Mi"}}}}
	if c := h.planCost(t.Context(), "kuso", f, &spec.Plan{}); c == nil || c.Lines[0].Delta != "+0.9 vCPU" {
		t.Fatalf("raised resources: %+v", c)
	}
}

func TestProjectCost_PerEnvAndAddon(t *testing.T) {
	t.Parallel()
	h := costRig(t)
	r := httptest.NewRequest(http.MethodGet, "/api/projects/shop/cost", nil)
	rc := chi.NewRouteContext()
	rc.URLParams.Add("project", "shop")
	ctx := auth.ContextWithClaims(r.Context(), &auth.Claims{UserID: "u", Permissions: []string{string(auth.PermSettingsAdmin)}})
	r = r.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rc))
	w := httptest.NewRecorder()
	h.ProjectCost(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out projectCostResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Priced || len(out.Services) != 1 || len(out.Services[0].Envs) != 2 || out.Services[0].Envs[0].Env != "production" || len(out.Addons) != 1 {
		t.Fatalf("cost = %s", w.Body)
	}
	if out.Total.Text != "0.3 vCPU, 768 MiB memory, 7 GiB disk" {
		t.Fatalf("total = %q", out.Total.Text)
	}
}
