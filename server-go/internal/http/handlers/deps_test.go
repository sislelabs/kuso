package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/deps"
	"kuso/server/internal/github"
	"kuso/server/internal/kube"
)

// depsKube seeds projects a (repo o/ra, installation 7) and b (q/rb, 9)
// plus the Kuso config CR.
func depsKube(t *testing.T) *kube.Client {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVRKuso: "KusoList",
	})
	seed := func(gvr schema.GroupVersionResource, kind string, obj any) {
		t.Helper()
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		u.SetNamespace("kuso")
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct {
		name, repo string
		inst       int64
	}{{"a", "https://github.com/o/ra", 7}, {"b", "https://github.com/q/rb", 9}} {
		seed(kube.GVRProjects, "KusoProject", &kube.KusoProject{
			ObjectMeta: metav1.ObjectMeta{Name: p.name},
			Spec: kube.KusoProjectSpec{
				DefaultRepo: &kube.KusoRepoRef{URL: p.repo},
				GitHub:      &kube.KusoProjectGithubSpec{InstallationID: p.inst},
			},
		})
		seed(kube.GVRServices, "KusoService", &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{Name: p.name + "-web"},
			Spec:       kube.KusoServiceSpec{Project: p.name},
		})
	}
	seed(kube.GVRKuso, "Kuso", &kube.Kuso{ObjectMeta: metav1.ObjectMeta{Name: "kuso"}, Spec: map[string]any{}})
	return &kube.Client{Dynamic: dyn}
}

type stubBumps struct {
	mu    sync.Mutex
	calls []string
	prs   map[string][]github.BumpPR
}

func (s *stubBumps) ListBumpPRs(_ context.Context, inst int64, owner, repo string) ([]github.BumpPR, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, owner+"/"+repo)
	return s.prs[owner+"/"+repo], nil
}

func depsRouter(kc *kube.Client, enabled bool, prs *stubBumps) chi.Router {
	r := chi.NewRouter()
	(&DepsHandler{
		Kube: kc, Namespace: "kuso", Logger: quietLogger(), PRs: prs,
		Settings: func() deps.Settings { return deps.Settings{Enabled: enabled, Hour: 3} },
	}).Mount(r)
	return r
}

func depsDo(r chi.Router, claims *auth.Claims, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(auth.WithClaimsForTest(req.Context(), claims))
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func TestDepsHandler_RunDisabled409(t *testing.T) {
	t.Parallel()
	kc := depsKube(t)
	r := depsRouter(kc, false, &stubBumps{})
	rr := depsDo(r, adminClaims, http.MethodPost, "/api/deps/run", `{"project":"a"}`)
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), deps.ErrDisabled.Error()) {
		t.Fatalf("disabled: %d %s", rr.Code, rr.Body)
	}

	if rr := depsDo(r, &auth.Claims{UserID: "member"}, http.MethodPost, "/api/deps/run", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("non-admin: %d %s", rr.Code, rr.Body)
	}

	r = depsRouter(kc, true, &stubBumps{})
	if rr := depsDo(r, adminClaims, http.MethodPost, "/api/deps/run", `{"project":"nope"}`); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown project: %d %s", rr.Code, rr.Body)
	}
	rr = depsDo(r, adminClaims, http.MethodPost, "/api/deps/run", `{"project":"a"}`)
	if rr.Code != http.StatusAccepted || !strings.Contains(rr.Body.String(), `"queued":true`) {
		t.Fatalf("enabled: %d %s", rr.Code, rr.Body)
	}
	u, err := kc.Dynamic.Resource(kube.GVRKuso).Namespace("kuso").Get(context.Background(), "kuso", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := u.GetAnnotations()[deps.AnnotationRunRequested]; got != "a" {
		t.Fatalf("run request = %q, want a", got)
	}

	if rr := depsDo(r, adminClaims, http.MethodPost, "/api/deps/run", `{"service":"web"}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("service without project: %d %s", rr.Code, rr.Body)
	}
	if rr := depsDo(r, adminClaims, http.MethodPost, "/api/deps/run", `{"project":"a","service":"nope"}`); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown service: %d %s", rr.Code, rr.Body)
	}
	if rr := depsDo(r, adminClaims, http.MethodPost, "/api/deps/run", `{"project":"a","service":"web"}`); rr.Code != http.StatusAccepted {
		t.Fatalf("service run: %d %s", rr.Code, rr.Body)
	}
	u, err = kc.Dynamic.Resource(kube.GVRKuso).Namespace("kuso").Get(context.Background(), "kuso", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The pending whole-project request already covers a/web.
	if got := u.GetAnnotations()[deps.AnnotationRunRequested]; got != "a" {
		t.Fatalf("run request = %q, want a", got)
	}
}

func TestDepsHandler_ListScopedToProject(t *testing.T) {
	t.Parallel()
	stub := &stubBumps{prs: map[string][]github.BumpPR{
		"o/ra": {{Repo: "o/ra", Number: 1, State: github.BumpRed, Reason: "lint"}, {Repo: "o/ra", Number: 2, State: github.BumpGreen}},
		"q/rb": {{Repo: "q/rb", Number: 3, State: github.BumpRed}},
	}}
	r := depsRouter(depsKube(t), true, stub)

	var body struct {
		PRs []github.BumpPR `json:"prs"`
	}
	rr := depsDo(r, adminClaims, http.MethodGet, "/api/deps/prs?project=a", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rr.Code, rr.Body)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.PRs) != 2 || body.PRs[0].Project != "a" || body.PRs[1].Project != "a" {
		t.Fatalf("prs = %+v, want project a's two", body.PRs)
	}
	if len(stub.calls) != 1 || stub.calls[0] != "o/ra" {
		t.Fatalf("GitHub calls = %v, want only o/ra", stub.calls)
	}

	rr = depsDo(r, adminClaims, http.MethodGet, "/api/deps/prs?failing=true", "")
	body.PRs = nil
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("failing: %d %s", rr.Code, rr.Body)
	}
	if len(body.PRs) != 2 || body.PRs[0].Number != 1 || body.PRs[1].Number != 3 || body.PRs[1].Project != "b" {
		t.Fatalf("failing prs = %+v, want #1 (a) and #3 (b)", body.PRs)
	}
}

func TestDepsHandler_RunWithoutGithubApp503(t *testing.T) {
	t.Parallel()
	r := chi.NewRouter()
	(&DepsHandler{
		Kube: depsKube(t), Namespace: "kuso", Logger: quietLogger(),
		Settings: func() deps.Settings { return deps.Settings{Enabled: true, Hour: 3} },
	}).Mount(r)
	if rr := depsDo(r, adminClaims, http.MethodPost, "/api/deps/run", `{}`); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("no app: %d %s", rr.Code, rr.Body)
	}
}

// An installation that lacks a permission gets no runs at all; the list is
// where people look when no PRs turn up.
func TestDepsHandler_ListReportsMissingPermissions(t *testing.T) {
	t.Parallel()
	r := chi.NewRouter()
	(&DepsHandler{
		Kube: depsKube(t), Namespace: "kuso", Logger: quietLogger(), PRs: &stubBumps{},
		MissingPermissions: func(_ context.Context, inst int64) ([]string, error) {
			if inst == 7 {
				return []string{"issues:read"}, nil
			}
			return nil, nil
		},
	}).Mount(r)
	var body struct{ Errors []depsRepoError }
	rr := depsDo(r, adminClaims, http.MethodGet, "/api/deps/prs", "")
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Errors) != 1 || body.Errors[0].Repo != "o/ra" || !strings.Contains(body.Errors[0].Error, "issues:read") {
		t.Fatalf("errors = %+v, want o/ra lacking issues:read", body.Errors)
	}
}
