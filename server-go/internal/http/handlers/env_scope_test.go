package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/runs"
	"kuso/server/internal/secrets"
)

type envScopeFixture struct {
	r   http.Handler
	k   *kube.Client
	d   *db.DB
	svc *projects.Service
}

// newEnvScopeFixture: service web with production, qa (its own database),
// demo (production's database) and an unlabelled env. KEY is a shared key
// web subscribes to; web-qa2 is a service whose secret name collides with
// web's env "qa2".
func newEnvScopeFixture(t *testing.T) *envScopeFixture {
	t.Helper()
	d := dbtest.Open(t)
	seedInstanceAdmin(t, d, "root")
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList",
		kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList", kube.GVRBuilds: "KusoBuildList",
	})
	seed := func(gvr schema.GroupVersionResource, kind, name string, labels map[string]string, obj any) {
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
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	seed(kube.GVRProjects, "KusoProject", "p1", nil, &kube.KusoProject{})
	proj := map[string]string{kube.LabelProject: "p1"}
	seed(kube.GVRServices, "KusoService", "p1-web", proj, &kube.KusoService{Spec: kube.KusoServiceSpec{Project: "p1", SharedEnvKeys: []string{"KEY"}}})
	seed(kube.GVRServices, "KusoService", "p1-web-qa2", proj, &kube.KusoService{Spec: kube.KusoServiceSpec{Project: "p1"}})
	seed(kube.GVRAddons, "KusoAddon", "p1-db", proj, &kube.KusoAddon{Spec: kube.KusoAddonSpec{Project: "p1", Kind: "postgres"}})
	for name, conn := range map[string]string{"production": "p1-db-conn", "qa": "p1-db-qa-conn", "qa2": "p1-db-qa2-conn", "demo": "p1-db-conn"} {
		seed(kube.GVREnvironments, "KusoEnvironment", "p1-web-"+name,
			map[string]string{kube.LabelProject: "p1", kube.LabelService: "web", kube.LabelEnv: name},
			&kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "p1", Service: "p1-web", Kind: "custom", Branch: name,
				Image: &kube.KusoImage{Repository: "r", Tag: "t"}, EnvFromSecrets: []string{conn},
				EnvVars: []kube.KusoEnvVar{{Name: "SECRET", Value: "value-of-" + name}}}})
	}
	k := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	svc := projects.New(k, "kuso")
	ph := &ProjectsHandler{Svc: svc, Kube: k, DB: d, Logger: quietLogger(), Namespace: "kuso"}
	rh := &RunsHandler{Svc: runs.New(k, "kuso", quietLogger()), DB: d, Logger: quietLogger()}
	sh := &SecretsHandler{Svc: secrets.New(k, "kuso"), DB: d, Logger: quietLogger()}
	bh := &BuildsHandler{Svc: builds.New(k, "kuso"), DB: d, Logger: quietLogger()}
	r := chi.NewRouter()
	ph.Mount(r)
	rh.Mount(r)
	sh.Mount(r)
	bh.Mount(r)
	return &envScopeFixture{r: r, k: k, d: d, svc: svc}
}

// do runs a request as an instance admin's token, without the route
// middleware, so only the handlers' own checks stand in the way.
func (f *envScopeFixture) do(envs []string, method, path, body string) *httptest.ResponseRecorder {
	c := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)},
		Scope: &auth.TokenScope{Access: auth.AccessFull, Environments: envs}}
	req := httptest.NewRequest(method, "/api/projects/p1"+path, strings.NewReader(body))
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req.WithContext(auth.WithClaimsForTest(req.Context(), c)))
	return w
}

func (f *envScopeFixture) env(t *testing.T, name string) *kube.KusoEnvironment {
	t.Helper()
	e, err := f.k.GetKusoEnvironment(context.Background(), "kuso", "p1-web-"+name)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// ENVSCOPEMSG: a refused read of production's database names the
// environment's own copy, and a refused cron says which --env to add.
func TestEnvScopeRefusalNamesWhatToUse(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	ctx := context.Background()
	if _, err := f.k.CreateKusoAddon(ctx, "kuso", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "p1-db-qa", Labels: map[string]string{kube.LabelProject: "p1", kube.LabelEnv: "qa"}},
		Spec:       kube.KusoAddonSpec{Project: "p1", Kind: "postgres"},
	}); err != nil {
		t.Fatal(err)
	}
	c := &auth.Claims{UserID: "root", Scope: &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}}
	cctx := auth.WithClaimsForTest(ctx, c)
	err := checkEnvScope(cctx, c, "p1", addonEnvTargets(f.k, "kuso", "p1", "db"))
	if err == nil || !strings.Contains(err.Error(), "use db-qa instead") {
		t.Errorf("refusal = %v", err)
	}
	if err := checkEnvScope(cctx, c, "p1", addonEnvTargets(f.k, "kuso", "p1", "db-qa")); err != nil {
		t.Errorf("qa's own database refused: %v", err)
	}
	if got := envFlagInstead(f.k, "kuso", "p1")(cctx, c); got != "act on that environment's own copy with --env qa" {
		t.Errorf("cron hint = %q", got)
	}
}

func TestEnvLimitedTokenActsOnItsEnv(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	qa := []string{"qa"}
	for _, c := range []struct {
		name, method, path, body string
		want                     int
	}{
		{"set an override", "PUT", "/services/web/envs/qa/env-vars/FOO", `{"value":"x"}`, 204},
		{"override from a reference", "PUT", "/services/web/envs/qa/env-vars/FOO", `{"value":"${{ db.DATABASE_URL }}"}`, 403},
		{"override from a Secret", "PUT", "/services/web/envs/qa/env-vars/FOO", `{"secretRef":{"name":"p1-db-conn","key":"DATABASE_URL"}}`, 403},
		{"override on production", "PUT", "/services/web/envs/production/env-vars/FOO", `{"value":"x"}`, 403},
		{"override on another service's env by name", "PUT", "/services/web/envs/demo/env-vars/FOO", `{"value":"x"}`, 403},
		{"service-wide var", "PUT", "/services/web/env-vars/FOO", `{"value":"x"}`, 403},
		{"patch the service", "PATCH", "/services/web", `{"port":1}`, 403},
		{"delete the service", "DELETE", "/services/web", ``, 403},
		{"env secret", "POST", "/services/web/secrets", `{"key":"TOKEN","value":"x","env":"qa"}`, 200},
		{"service-wide secret", "POST", "/services/web/secrets", `{"key":"TOKEN","value":"x"}`, 403},
		{"shared key of a service production uses", "POST", "/services/web/secrets", `{"key":"KEY","value":"x","env":"qa","force":true}`, 403},
		{"production secret", "POST", "/services/web/secrets", `{"key":"TOKEN","value":"x","env":"production"}`, 403},
		{"remove a secret", "DELETE", "/services/web/secrets/TOKEN?env=qa", ``, 403},
		{"run in qa", "POST", "/services/web/envs/qa/runs", `{"command":["true"]}`, 200},
		{"run in production", "POST", "/services/web/runs", `{"command":["true"],"environment":"qa"}`, 403},
		{"run in production by name", "POST", "/services/web/envs/production/runs", `{"command":["true"]}`, 403},
		{"list runs in qa", "GET", "/services/web/envs/qa/runs", ``, 200},
		{"list all runs", "GET", "/services/web/runs", ``, 403},
		{"forced rollback", "POST", "/services/web/builds/b/rollback", `{"env":"qa","force":true}`, 403},
		{"rollback of production", "POST", "/services/web/builds/b/rollback", `{}`, 403},
		{"qa env vars", "GET", "/services/web/env?env=qa", ``, 200},
		{"qa list with shared values", "GET", "/services/web/env?env=qa&view=effective&reveal=true", ``, 200},
		{"production env vars", "GET", "/services/web/env?env=production", ``, 403},
		{"service env vars", "GET", "/services/web/env", ``, 403},
	} {
		if w := f.do(qa, c.method, c.path, c.body); w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.want)
		} else if strings.Contains(c.path, "view=effective") && !strings.Contains(w.Body.String(), `"masked":true,"revealed":false`) {
			t.Errorf("%s: values shown: %s", c.name, w.Body)
		}
	}
	if e := f.env(t, "production"); len(e.Spec.EnvVars) != 1 || len(e.Spec.EnvFromSecrets) != 1 {
		t.Errorf("production changed: %+v", e.Spec)
	}
	if e := f.env(t, "qa"); len(e.Spec.EnvVars) != 2 {
		t.Errorf("qa override missing: %+v", e.Spec.EnvVars)
	}
}

// The run takes qa's settings, and its env values are readable; another
// env's are not.
func TestEnvLimitedTokenSeesOnlyItsValues(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	w := f.do([]string{"qa"}, "POST", "/services/web/envs/qa/runs", `{"command":["env"]}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "value-of-qa") || strings.Contains(w.Body.String(), "value-of-production") {
		t.Errorf("run: %d %s", w.Code, w.Body)
	}
	// A run in an env that uses production's database is refused, also when
	// the body asks for it; the body can't say it isn't isolated.
	if w = f.do([]string{"demo"}, "POST", "/services/web/envs/demo/runs", `{"command":["env"],"isolated":false}`); w.Code != http.StatusBadRequest {
		t.Errorf("isolated in the body: %d %s", w.Code, w.Body)
	}
	w = f.do([]string{"demo"}, "POST", "/services/web/envs/demo/runs", `{"command":["env"],"allowProductionData":true}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "p1-db") {
		t.Errorf("run on production's database: %d %s", w.Code, w.Body)
	}
	// web's env qa2 keeps its secrets in web-qa2's own Secret.
	if w = f.do([]string{"qa2"}, "POST", "/services/web/secrets", `{"key":"TOKEN","value":"x","env":"qa2"}`); w.Code != http.StatusForbidden {
		t.Errorf("secret that another service mounts: %d %s", w.Code, w.Body)
	}
	// Without the route table's metadata mark even a list is closed.
	if w = f.do([]string{"qa"}, "GET", "/envs", ""); w.Code != http.StatusForbidden {
		t.Errorf("env list outside its route: %d", w.Code)
	}
}

// Metadata routes answer an admin's env-limited token as a viewer: names
// but no values, its own environment's included.
func TestEnvLimitedMetadataIsMasked(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	iss, _ := auth.NewIssuer("test-secret", 0)
	tok, _ := iss.Sign(auth.Claims{UserID: "root", Scope: &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}})
	r := chi.NewRouter()
	r.Group(func(g chi.Router) {
		g.Use(iss.Middleware())
		g.Get("/api/projects/{project}/envs", f.r.ServeHTTP)
		g.Get("/api/projects/{project}", f.r.ServeHTTP)
		g.Get("/api/projects/{project}/services/{service}", f.r.ServeHTTP)
	})
	for _, path := range []string{"/api/projects/p1/envs", "/api/projects/p1", "/api/projects/p1/services/web"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 200 || strings.Contains(w.Body.String(), "value-of-") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

// Stored rows are read with the checked env's own label and service, not
// the caller's words for it.
func TestEnvLimitedTokenReadsOnlyItsRows(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	d := dbtest.Open(t)
	seedInstanceAdmin(t, d, "root")
	ldb := d.AsLogDB()
	ctx := t.Context()
	if _, err := d.ExecContext(ctx, `TRUNCATE "HttpRequest"`); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var lines []db.LogLine
	for _, env := range []string{"production", "qa", "demo", "", "p1-web-production"} {
		lines = append(lines, db.LogLine{Ts: now, Pod: "pod", Project: "p1", Service: "p1-web", Env: env, Line: "line of <" + env + ">"})
		if err := ldb.InsertHTTPRequests(ctx, []db.HTTPRequest{{Ts: now, Project: "p1", Service: "p1-web", Env: env, Host: "h", Method: "GET", Path: "/of <" + env + ">", Status: 500, Pod: "tr"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.ExecContext(ctx, `INSERT INTO "ErrorEvent" (ts, project, service, env, pod, fingerprint, message, "rawLine") VALUES ($1,'p1','p1-web',$2,'pod',$3,$4,'raw')`,
			now, env, "fp", "err of <"+env+">"); err != nil {
			t.Fatal(err)
		}
	}
	if err := ldb.InsertLogLines(ctx, lines); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	(&LogSearchHandler{DB: d, LogDB: ldb, Logger: quietLogger(), Kube: f.k, Namespace: "kuso"}).Mount(r)
	(&RequestsHandler{DB: d, LogDB: ldb, Logger: quietLogger(), Kube: f.k, Namespace: "kuso"}).Mount(r)
	(&ErrorsHandler{DB: d, Logger: quietLogger(), Kube: f.k, Namespace: "kuso"}).Mount(r)
	get := func(envs []string, path string) *httptest.ResponseRecorder {
		c := &auth.Claims{UserID: "root", Scope: &auth.TokenScope{Access: auth.AccessRead, Environments: envs}}
		req := httptest.NewRequest("GET", "/api/projects/p1"+path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(auth.WithClaimsForTest(req.Context(), c)))
		return w
	}
	for _, path := range []string{
		"/logs/search", "/services/web/logs/search", "/requests", "/services/web/requests",
		"/services/web/errors", "/services/web/errors/fp",
	} {
		for _, env := range []string{"qa", "p1-web-qa"} {
			if env != "qa" && !strings.Contains(path, "services") {
				continue
			}
			w := get([]string{"qa"}, path+"?env="+env)
			body := strings.ReplaceAll(strings.ReplaceAll(w.Body.String(), `\u003c`, "<"), `\u003e`, ">")
			if w.Code != 200 || !strings.Contains(body, "<qa>") && !strings.Contains(path, "errors/fp") || strings.Count(body, "<") > strings.Count(body, "<qa>") {
				t.Errorf("%s?env=%s: %d %s", path, env, w.Code, body)
			}
			if strings.Contains(path, "errors/fp") && strings.Count(body, `"rawLine"`) != 1 {
				t.Errorf("%s: %s", path, body)
			}
		}
		for _, env := range []string{"", "production", "p1-web-production", "demo", "nope"} {
			if w := get([]string{"qa"}, path+"?env="+env); w.Code != 403 {
				t.Errorf("%s?env=%s: %d %s", path, env, w.Code, w.Body)
			}
		}
		// Rows tagged with production's CR name are production's.
		if w := get([]string{auth.EnvNonProduction}, path+"?env=p1-web-production"); w.Code != 403 {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := get([]string{"qa"}, "/errors/summary?env=qa"); w.Code != 200 || !strings.Contains(w.Body.String(), `"occurrences":1`) {
		t.Errorf("summary: %d %s", w.Code, w.Body)
	}
}
