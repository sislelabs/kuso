package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// summaryFakeSvc is a minimal ProjectsAPI for the batched dashboard
// endpoint. Embeds the interface (unused methods panic loudly if hit)
// and overrides List + Describe + the two enrichment hooks the Summary
// handler drives. Describe hands back fresh copies per call so the
// handler's in-place mask/redact can't poison the fixtures.
type summaryFakeSvc struct {
	ProjectsAPI
	projects  []kube.KusoProject
	describes map[string]*projects.DescribeResponse
	// failDescribe simulates one broken project (kube blip) — the
	// handler must degrade that card, not the whole response.
	failDescribe map[string]bool
	// Summary fans projects out to workers, so the hooks run concurrently.
	mu           sync.Mutex
	enrichedSvcs int
	enrichedEnvs int
}

func (f *summaryFakeSvc) List(context.Context) ([]kube.KusoProject, error) {
	return append([]kube.KusoProject(nil), f.projects...), nil
}

func (f *summaryFakeSvc) Describe(_ context.Context, name string) (*projects.DescribeResponse, error) {
	if f.failDescribe[name] {
		return nil, errors.New("kube unavailable")
	}
	d, ok := f.describes[name]
	if !ok {
		return nil, errors.New("no fixture for " + name)
	}
	cp := &projects.DescribeResponse{Project: &kube.KusoProject{}}
	*cp.Project = *d.Project
	cp.Services = make([]kube.KusoService, len(d.Services))
	for i := range d.Services {
		cp.Services[i] = d.Services[i]
		cp.Services[i].Spec.EnvVars = append([]kube.KusoEnvVar(nil), d.Services[i].Spec.EnvVars...)
	}
	cp.Environments = make([]kube.KusoEnvironment, len(d.Environments))
	copy(cp.Environments, d.Environments)
	return cp, nil
}

func (f *summaryFakeSvc) DescribeProject(ctx context.Context, p *kube.KusoProject) (*projects.DescribeResponse, error) {
	return f.Describe(ctx, p.Name)
}

func (f *summaryFakeSvc) EnrichServiceWithManagedSecretKeys(_ context.Context, _, _ string, _ *kube.KusoService) {
	f.mu.Lock()
	f.enrichedSvcs++
	f.mu.Unlock()
}

func (f *summaryFakeSvc) EnrichEnvWithManagedSecretKeys(_ context.Context, _ string, _ *kube.KusoEnvironment) {
	f.mu.Lock()
	f.enrichedEnvs++
	f.mu.Unlock()
}

func newSummaryFake() *summaryFakeSvc {
	mkProject := func(name string) kube.KusoProject {
		return kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}}
	}
	mkDescribe := func(project string) *projects.DescribeResponse {
		p := mkProject(project)
		return &projects.DescribeResponse{
			Project: &p,
			Services: []kube.KusoService{{
				ObjectMeta: metav1.ObjectMeta{Name: project + "-web"},
				Spec: kube.KusoServiceSpec{
					EnvVars: []kube.KusoEnvVar{{Name: "API_KEY", Value: "super-secret"}},
				},
			}},
			Environments: []kube.KusoEnvironment{{
				ObjectMeta: metav1.ObjectMeta{
					Name:   project + "-web",
					Labels: map[string]string{kube.LabelEnv: "production"},
				},
				Spec: kube.KusoEnvironmentSpec{Project: project, Service: project + "-web"},
			}},
		}
	}
	return &summaryFakeSvc{
		projects: []kube.KusoProject{mkProject("p1"), mkProject("p2")},
		describes: map[string]*projects.DescribeResponse{
			"p1": mkDescribe("p1"),
			"p2": mkDescribe("p2"),
		},
		failDescribe: map[string]bool{},
	}
}

func summaryResponse(t *testing.T, h *ProjectsHandler, claims *auth.Claims) []projectSummaryItem {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/projects/summary", nil)
	r = r.WithContext(auth.WithClaimsForTest(r.Context(), claims))
	rr := httptest.NewRecorder()
	h.Summary(rr, r)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d want 200 (body=%s)", rr.Code, rr.Body.String())
	}
	var got []projectSummaryItem
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, rr.Body.String())
	}
	return got
}

// TestProjectsSummary_AdminShape proves the batched endpoint returns one
// item per project with the describe-shaped payload + metrics rollup,
// runs the enrichment before serialization, and (admin path, DB-free)
// leaves env values plaintext. No Kube wired → metrics fall through to
// the zeros/"—" state with Envs still counted from the describe.
func TestProjectsSummary_AdminShape(t *testing.T) {
	t.Parallel()
	fake := newSummaryFake()
	h := &ProjectsHandler{Svc: fake, DB: nil, Logger: slog.Default(), Namespace: "kuso"}

	got := summaryResponse(t, h,
		&auth.Claims{UserID: "admin", Permissions: []string{string(auth.PermSettingsAdmin)}})

	if len(got) != 2 {
		t.Fatalf("items=%d want 2", len(got))
	}
	byName := map[string]projectSummaryItem{}
	for _, it := range got {
		if it.Project == nil {
			t.Fatal("item missing project")
		}
		byName[it.Project.Name] = it
	}
	p1, ok := byName["p1"]
	if !ok {
		t.Fatalf("p1 missing from summary: %+v", got)
	}
	if len(p1.Services) != 1 || len(p1.Environments) != 1 {
		t.Fatalf("p1 shape: services=%d envs=%d, want 1/1", len(p1.Services), len(p1.Environments))
	}
	// Env-var names ride along for the palette search; values never do.
	if vars := p1.Services[0].Spec.EnvVars; len(vars) != 1 || vars[0].Name != "API_KEY" {
		t.Errorf("service env var names = %+v, want [API_KEY]", vars)
	}
	// Metrics mirror projectMetricsResponse: project echoed, production
	// env-group counted even when metrics-server data is unavailable.
	if p1.Metrics.Project != "p1" || p1.Metrics.Envs != 1 {
		t.Errorf("metrics = %+v, want project=p1 envs=1", p1.Metrics)
	}
	if p1.Metrics.Pods != 0 || p1.Metrics.CPUm != 0 {
		t.Errorf("no kube wired: metrics should be zeros, got %+v", p1.Metrics)
	}
	if fake.enrichedSvcs == 0 {
		t.Error("managed-secret enrichment not invoked before serialization")
	}
}

// TestProjectsSummary_NoEnvValuesOnTheWire: the summary carries env-var
// names only, for every caller, so the batched endpoint can't leak what
// per-project Describe masks. Checked on the raw body, not the decoded
// DTO, so a re-added field would show up here.
func TestProjectsSummary_NoEnvValuesOnTheWire(t *testing.T) {
	t.Parallel()
	fake := newSummaryFake()
	h := &ProjectsHandler{Svc: fake, DB: nil, Logger: slog.Default(), Namespace: "kuso"}
	for _, claims := range []*auth.Claims{
		{UserID: "viewer", Permissions: []string{}},
		{UserID: "admin", Permissions: []string{string(auth.PermSettingsAdmin)}},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/projects/summary", nil)
		r = r.WithContext(auth.WithClaimsForTest(r.Context(), claims))
		rr := httptest.NewRecorder()
		h.Summary(rr, r)
		if body := rr.Body.String(); strings.Contains(body, "super-secret") || !strings.Contains(body, "API_KEY") {
			t.Errorf("%s: summary body must carry env names but no values: %s", claims.UserID, body)
		}
	}
}

// SCL-2: env status keeps what the cards read and drops the helm
// conditions and release record; metadata keeps only the promoted-at
// annotation.
func TestProjectsSummary_SlimEnv(t *testing.T) {
	t.Parallel()
	envs := []kube.KusoEnvironment{{
		ObjectMeta: metav1.ObjectMeta{Name: "e", Annotations: map[string]string{
			kube.AnnPromotedAt: "2026-11-14T10:00:00Z", "kubectl.kubernetes.io/last-applied-configuration": "{...}",
		}},
		Spec: kube.KusoEnvironmentSpec{
			Project: "p", Service: "p-web", Host: "web.example.com",
			EnvVars: []kube.KusoEnvVar{{Name: "K", Value: "v"}},
			Image:   &kube.KusoImage{Repository: "reg/p/web", Tag: "abc"},
		},
		Status: map[string]any{"state": "running", "conditions": []any{"x"}, "deployedRelease": map[string]any{"name": "r"}},
	}}
	got := toSummaryEnvironments(envs)[0]
	raw, _ := json.Marshal(got)
	for _, gone := range []string{"conditions", "deployedRelease", "last-applied", `"K"`, "reg/p/web"} {
		if strings.Contains(string(raw), gone) {
			t.Errorf("slim env still carries %s: %s", gone, raw)
		}
	}
	if got.Status["state"] != "running" || got.Metadata.Annotations[kube.AnnPromotedAt] == "" ||
		got.Spec.Host != "web.example.com" || got.Spec.Image == nil || got.Spec.Image.Tag != "abc" {
		t.Errorf("slim env dropped a field the cards read: %s", raw)
	}
}

// TestProjectsSummary_DegradesBrokenProject: one project's describe
// failing (kube blip, half-deleted project) must yield a name-only item
// for that card, not blank the whole dashboard or 500.
func TestProjectsSummary_DegradesBrokenProject(t *testing.T) {
	t.Parallel()
	fake := newSummaryFake()
	fake.failDescribe["p2"] = true
	h := &ProjectsHandler{Svc: fake, DB: nil, Logger: slog.Default(), Namespace: "kuso"}

	got := summaryResponse(t, h,
		&auth.Claims{UserID: "admin", Permissions: []string{string(auth.PermSettingsAdmin)}})

	if len(got) != 2 {
		t.Fatalf("items=%d want 2 (degraded card must still appear)", len(got))
	}
	for _, it := range got {
		if it.Project.Name == "p2" {
			if len(it.Services) != 0 || len(it.Environments) != 0 {
				t.Errorf("broken project should be name-only, got %+v", it)
			}
		}
		if it.Project.Name == "p1" && len(it.Services) != 1 {
			t.Errorf("healthy project degraded alongside the broken one: %+v", it)
		}
	}
}

// The degraded card used to serialize the raw CR, so a deploy token in
// spec.defaultRepo.url reached any viewer while Describe was failing.
func TestProjectsSummary_DegradedCardRedactsRepoCreds(t *testing.T) {
	t.Parallel()
	fake := newSummaryFake()
	fake.projects[1].Spec.DefaultRepo = &kube.KusoRepoRef{URL: "https://deploy:gldt-secret@gitlab.com/g/app.git"}
	fake.failDescribe["p2"] = true
	h := &ProjectsHandler{Svc: fake, DB: nil, Logger: slog.Default(), Namespace: "kuso"}

	got := summaryResponse(t, h,
		&auth.Claims{UserID: "admin", Permissions: []string{string(auth.PermSettingsAdmin)}})
	for _, it := range got {
		if it.Project.Name == "p2" && it.Project.Spec.DefaultRepo != nil &&
			strings.Contains(it.Project.Spec.DefaultRepo.URL, "gldt-secret") {
			t.Fatalf("degraded card leaked repo credentials: %s", it.Project.Spec.DefaultRepo.URL)
		}
	}
}

// TestProjectsSummary_TenancyFilter is the DB-backed authz test (skips
// without KUSO_TEST_PG_DSN): a non-admin with a grant on p1 only must
// receive p1 only — the batched endpoint enforces the same tenancy
// filter as GET /api/projects.
func TestProjectsSummary_TenancyFilter(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "u1", "p1", db.ProjectRoleViewer)

	fake := newSummaryFake()
	h := &ProjectsHandler{Svc: fake, DB: d, Logger: slog.Default(), Namespace: "kuso"}

	got := summaryResponse(t, h, &auth.Claims{UserID: "u1", Permissions: []string{}})

	if len(got) != 1 || got[0].Project.Name != "p1" {
		names := make([]string, len(got))
		for i := range got {
			names[i] = got[i].Project.Name
		}
		t.Fatalf("non-admin summary = %v, want exactly [p1]", names)
	}
}

type stubSummaryAddons struct {
	list []kube.KusoAddon
	err  error
}

func (s stubSummaryAddons) List(context.Context, string) ([]kube.KusoAddon, error) {
	return s.list, s.err
}
func (s stubSummaryAddons) WithLiveStatus(l []kube.KusoAddon) []kube.KusoAddon { return l }

// Each card carries its addons' state, so Home and Health need no request per
// project; a failed read is null, never "no addons".
func TestProjectsSummary_Addons(t *testing.T) {
	t.Parallel()
	pg := kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "p1-db"}}
	pg.Spec.Project, pg.Spec.Kind, pg.Spec.Version = "p1", "postgres", "hunter2"
	pg.Status = map[string]any{"state": "failing", "stateDetail": "No pods running", "conditions": []any{"x"}}
	raw := func(s SummaryAddons) string {
		h := &ProjectsHandler{Svc: newSummaryFake(), Logger: slog.Default(), Namespace: "kuso", Addons: s}
		r := httptest.NewRequest(http.MethodGet, "/api/projects/summary", nil)
		rr := httptest.NewRecorder()
		h.Summary(rr, r.WithContext(auth.WithClaimsForTest(r.Context(), adminClaims)))
		return rr.Body.String()
	}
	if b := raw(stubSummaryAddons{list: []kube.KusoAddon{pg}}); !strings.Contains(b, `"spec":{"project":"p1","kind":"postgres"},"status":{"state":"failing","stateDetail":"No pods running"}`) || strings.Contains(b, "hunter2") {
		t.Errorf("addon state missing or too much sent: %s", b)
	}
	if b := raw(stubSummaryAddons{}); !strings.Contains(b, `"addons":[]`) {
		t.Errorf("no addons should be []: %s", b)
	}
	if b := raw(stubSummaryAddons{err: errors.New("boom")}); !strings.Contains(b, `"addons":null`) {
		t.Errorf("failed read should be null: %s", b)
	}
}

// Home reads failed builds from the summary: only the newest build of the
// branch production deploys counts, and not while a newer one runs.
func TestProjectsSummary_FailedProductionBuild(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	h, fake, _ := newSummaryCacheRig(t)
	h.DB = d
	for _, p := range fake.projects {
		fake.describes[p.Name].Environments[0].Spec.Branch = "main"
	}
	save := func(name, project, branch, status, target string, ago time.Duration) {
		t.Helper()
		if err := d.SaveBuildRecord(t.Context(), db.BuildRecord{
			BuildName: name, Project: project, Service: "web", Branch: branch, Status: status, TargetEnv: target,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.ExecContext(t.Context(), `UPDATE "BuildRecord" SET "createdAt" = $2 WHERE "buildName" = $1`, name, time.Now().Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	save("p1-ok", "p1", "main", "succeeded", "", 3*time.Hour)
	save("p1-bad", "p1", "main", "failed", "", 2*time.Hour)
	save("p2-bad", "p2", "main", "failed", "", 2*time.Hour)
	save("p2-ok", "p2", "main", "succeeded", "", time.Hour)
	save("p2-staging", "p2", "staging", "failed", "staging", time.Minute)
	save("p2-feature", "p2", "feature", "failed", "", time.Minute)
	admin := &auth.Claims{UserID: "admin", Permissions: []string{string(auth.PermSettingsAdmin)}}
	failed := func() map[string]string {
		out := map[string]string{}
		h.summaries = summaryCache{}
		for _, it := range summaryResponse(t, h, admin) {
			if b := it.Services[0].FailedBuild; b != nil {
				out[it.Project.Name] = b.ID + " " + b.Status
			}
		}
		return out
	}
	if got := failed(); len(got) != 1 || got["p1"] != "p1-bad failed" {
		t.Fatalf("failed builds = %v, want only p1-bad", got)
	}
	retry := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": kube.GVRBuilds.GroupVersion().String(), "kind": "KusoBuild",
		"metadata": map[string]any{
			"name": "p1-retry", "namespace": "kuso-p1", "creationTimestamp": time.Now().UTC().Format(time.RFC3339),
			"labels": map[string]any{kube.LabelProject: "p1"},
		},
		"spec": map[string]any{"project": "p1", "service": "p1-web", "branch": "main"},
	}}
	if _, err := h.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace("kuso-p1").Create(t.Context(), retry, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(5 * time.Second); len(failed()) > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("a retry is running, still got %v", failed())
		}
	}
}
