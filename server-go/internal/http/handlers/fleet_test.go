package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/hostcheck"
	"kuso/server/internal/kube"
	"kuso/server/internal/uptime"
)

func fleetKube(t *testing.T, projects ...string) *kube.Client {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", hostcheck.GVRCertificates: "CertificateList",
	})
	add := func(gvr schema.GroupVersionResource, kind, name string, spec ...map[string]any) {
		u := &unstructured.Unstructured{Object: map[string]interface{}{}}
		if len(spec) > 0 {
			u.Object["spec"] = spec[0]
		}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		u.SetName(name)
		u.SetNamespace("kuso")
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range projects {
		add(kube.GVRProjects, "KusoProject", p)
		add(kube.GVRServices, "KusoService", p+"-web")
		add(kube.GVREnvironments, "KusoEnvironment", p+"-web-production", map[string]any{
			"project": p, "service": p + "-web", "kind": "production", "additionalHosts": []any{p + ".example.com"},
		})
	}
	return &kube.Client{Dynamic: dyn}
}

type stubUptime struct{ targets []uptime.Target }

func (s stubUptime) Targets(context.Context, string) ([]uptime.Target, error) { return s.targets, nil }

type fleetLive struct {
	stubLive
	images []db.VulnImage
}

func (f fleetLive) AllImages(context.Context) ([]db.VulnImage, error) {
	return slices.Clone(f.images), nil
}

// The fleet endpoints answer for exactly the projects the caller may view:
// by membership, and for a scoped token by its project limit.
func TestFleetEndpointsFilterByAccess(t *testing.T) {
	t.Parallel()
	d := vulnsTestDB(t)
	ctx := context.Background()
	kc := fleetKube(t, "alpha", "beta")
	seedUserWithProjectRole(t, d, "member", "alpha", db.ProjectRoleViewer)
	seedInstanceAdmin(t, d, "boss")
	var images []db.VulnImage
	var targets []uptime.Target
	for _, p := range []string{"alpha", "beta"} {
		if err := d.InsertErrorEvent(ctx, db.ErrorEvent{Project: p, Service: p + "-web", Fingerprint: "a", Message: "boom", Ts: time.Now().Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		images = append(images, db.VulnImage{OwnerKind: db.VulnOwnerService, Project: p, Service: "web", Env: "production", Digest: vulnDigest})
		targets = append(targets, uptime.Target{Namespace: "kuso", Env: p + "-web-production", Project: p, Service: "web"})
	}
	r := chi.NewRouter()
	(&ErrorsHandler{DB: d, Logger: slog.Default(), Kube: kc, Namespace: "kuso"}).Mount(r)
	(&UptimeHandler{DB: d, Logger: slog.Default(), Kube: kc, Namespace: "kuso", Cluster: stubUptime{targets}}).Mount(r)
	(&VulnsHandler{DB: d, Logger: slog.Default(), Kube: kc, Namespace: "kuso", Live: fleetLive{images: images}}).Mount(r)
	(&ProjectsHandler{DB: d, Logger: slog.Default(), Kube: kc, Namespace: "kuso"}).Mount(r)

	for name, c := range map[string]struct {
		claims *auth.Claims
		want   []string
	}{
		"admin":                 {adminClaims, []string{"alpha", "beta"}},
		"member":                {&auth.Claims{UserID: "member"}, []string{"alpha"}},
		"admin's scoped token":  {scopedClaims("boss", auth.AccessRead, "beta"), []string{"beta"}},
		"member's scoped token": {scopedClaims("member", auth.AccessRead, "beta"), nil},
		"outsider":              {&auth.Claims{UserID: "nobody"}, nil},
	} {
		got := map[string][]string{}
		for _, path := range []string{"/api/errors/summary", "/api/uptime", "/api/vulns", "/api/domains/status"} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rr := httptest.NewRecorder()
			r.ServeHTTP(rr, req.WithContext(auth.WithClaimsForTest(req.Context(), c.claims)))
			var body struct {
				Projects map[string]json.RawMessage `json:"projects"`
				Images   []struct {
					Project string `json:"project"`
				} `json:"images"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || rr.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", name, path, rr.Code, rr.Body)
			}
			for p, raw := range body.Projects {
				if len(raw) < 5 {
					t.Errorf("%s %s: project %s is empty: %s", name, path, p, raw)
				}
				got[path] = append(got[path], p)
			}
			for _, im := range body.Images {
				got[path] = append(got[path], im.Project)
			}
			slices.Sort(got[path])
			if !slices.Equal(got[path], c.want) {
				t.Errorf("%s %s: projects %v, want %v", name, path, got[path], c.want)
			}
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/errors/summary", nil)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("no claims: %d", rr.Code)
	}
}

// A project whose counts can't be read is reported as failed, not as a
// project without errors, and doesn't take the others down with it.
func TestFleetErrorSummaryReportsFailedProjects(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	names := []string{"\x00unreadable"}
	for i := range fleetSummaryChunk + 5 {
		names = append(names, fmt.Sprintf("p%02d", i))
	}
	last := names[len(names)-1]
	if err := d.InsertErrorEvent(context.Background(), db.ErrorEvent{Project: last, Service: last + "-web", Fingerprint: "a", Message: "boom", Ts: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	(&ErrorsHandler{DB: d, Logger: slog.Default(), Kube: fleetKube(t, names...), Namespace: "kuso"}).Mount(r)
	var out fleetErrorSummaryResponse
	adminGet(t, r, "/api/errors/summary", &out)
	if len(out.Failed) != fleetSummaryChunk || !slices.Contains(out.Failed, names[0]) {
		t.Errorf("failed = %q, want the unreadable project's chunk", out.Failed)
	}
	if out.Projects[last]["web"].Occurrences != 1 {
		t.Errorf("%s = %+v, want 1 occurrence", last, out.Projects[last])
	}
	for _, p := range out.Failed {
		if _, ok := out.Projects[p]; ok {
			t.Errorf("%s is both failed and counted", p)
		}
	}
}
