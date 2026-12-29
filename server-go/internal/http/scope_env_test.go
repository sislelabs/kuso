package http

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/crons"
	"kuso/server/internal/db"
	"kuso/server/internal/hostcheck"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/instancesecrets"
	"kuso/server/internal/kube"
	"kuso/server/internal/logs"
	"kuso/server/internal/podusage"
	"kuso/server/internal/projects"
	"kuso/server/internal/projectsecrets"
	"kuso/server/internal/registryauth"
	"kuso/server/internal/rehearsal"
	"kuso/server/internal/runs"
	"kuso/server/internal/secrets"
	"kuso/server/internal/spec"
	"kuso/server/internal/testsh"
)

type envScopeRig struct {
	r   chi.Router
	iss *auth.Issuer
	dyn *dynamicfake.FakeDynamicClient
	cs  *kubefake.Clientset
}

// writes lists every change the kube fakes saw since the last call.
func (g *envScopeRig) writes() []string {
	var out []string
	for _, a := range append(g.dyn.Actions(), g.cs.Actions()...) {
		switch a.GetVerb() {
		case "get", "list", "watch":
		default:
			out = append(out, a.GetVerb()+" "+a.GetResource().Resource)
		}
	}
	g.dyn.ClearActions()
	g.cs.ClearActions()
	return out
}

func (g *envScopeRig) token(t *testing.T, s auth.TokenScope) string {
	t.Helper()
	tok, err := g.iss.Sign(auth.Claims{UserID: "root", Permissions: []string{"settings:admin"}, Scope: &s})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// newEnvScopeRig is the real router over a project "alpha":
//
//	web          production (main) and named env qa (branch qa)
//	worker       builds from web; production and qa
//	web-staging  the env-group "staging" clone of web, also on main
//	api          production (main) and "old", an unlabelled legacy env
//
// Addons: db-qa is qa's own; db is production's; db-used is qa's copy that
// production mounts, db-ext and db-inst are qa's but live elsewhere. db-dev
// is the project's and only qa mounts it, db-lit is qa's but production has
// its host in a value, db-copy is qa's restored copy, db-cron is qa's but an
// unscoped cron reads it.
//
// The DB is empty, so a request that gets past the environment check fails
// with a 500, never with the scope's 403.
func newEnvScopeRig(t *testing.T) *envScopeRig {
	t.Helper()
	return newEnvScopeRigDB(t, &db.DB{})
}

func newEnvScopeRigDB(t *testing.T, d *db.DB) *envScopeRig {
	t.Helper()
	return newEnvScopeRigWith(t, d, nil)
}

// newEnvScopeRigWith is newEnvScopeRigDB, with a hook that changes the
// router's dependencies before it is built.
func newEnvScopeRigWith(t *testing.T, d *db.DB, with func(*Deps)) *envScopeRig {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList",
		kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList", kube.GVRBuilds: "KusoBuildList",
		hostcheck.GVRCertificates: "CertificateList",
	})
	seed := func(gvr schema.GroupVersionResource, kind, name string, labels, annos map[string]string, obj any) {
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
		u.SetAnnotations(annos)
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	seed(kube.GVRProjects, "KusoProject", "alpha", nil, nil, &kube.KusoProject{Spec: kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/acme/a", DefaultBranch: "main"}}})
	svcVars := map[string][]kube.KusoEnvVar{"web": {{Name: "INHERITED", Value: "prod-literal"}}, "web-staging": {{Name: "APP_MODE", Value: "staging-copy"}}}
	svc := func(short, env, from string) {
		l := map[string]string{kube.LabelProject: "alpha"}
		if env != "" {
			l[kube.LabelEnv] = env
		}
		seed(kube.GVRServices, "KusoService", "alpha-"+short, l, nil, &kube.KusoService{Spec: kube.KusoServiceSpec{Project: "alpha", FromService: from, EnvVars: svcVars[short]}})
	}
	svc("web", "", "")
	svc("worker", "", "web")
	svc("web-staging", "staging", "")
	svc("api", "", "")
	conns := map[string]string{
		"alpha-web-production": "alpha-db-used-conn", "alpha-web-qa": "alpha-db-qa-conn",
		"alpha-worker-qa": "alpha-db-dev-conn", "alpha-web-staging-production": "alpha-db-lit-conn",
	}
	vars := map[string][]kube.KusoEnvVar{
		"alpha-api-production":         {{Name: "LEGACY_DSN", Value: "postgres://u:p@alpha-db-lit:5432/d"}},
		"alpha-web-staging-production": {{Name: "APP_MODE", Value: "staging-copy"}, {Name: "FEATURE_X", Value: "on"}},
		"alpha-web-qa": {
			{Name: "INHERITED", Value: "prod-literal"}, {Name: "OWN", Value: "qa-literal"},
			{Name: "MIXED", Value: "x-$(INHERITED)"},
			{Name: "SHARED", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "alpha-shared", "key": "SHARED"}}},
		},
	}
	extra := map[string][]string{
		"alpha-web-production": {"alpha-web-secrets", "alpha-db-conn"},
		"alpha-web-qa":         {"alpha-web-secrets", "alpha-web-qa-secrets", "alpha-db-conn"},
	}
	env := func(name, short, label, branch string) {
		l := map[string]string{kube.LabelProject: "alpha", kube.LabelService: short}
		if label != "" {
			l[kube.LabelEnv] = label
		}
		seed(kube.GVREnvironments, "KusoEnvironment", name, l, nil, &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{
			Project: "alpha", Service: "alpha-" + short, Kind: "production", Branch: branch, EnvFromSecrets: append([]string{conns[name]}, extra[name]...), EnvVars: vars[name],
			Image: &kube.KusoImage{Repository: "r/alpha/" + short, Tag: "t"}}})
	}
	env("alpha-web-production", "web", "production", "main")
	env("alpha-web-qa", "web", "qa", "qa")
	env("alpha-worker-production", "worker", "production", "main")
	env("alpha-worker-qa", "worker", "qa", "qa")
	env("alpha-web-staging-production", "web-staging", "staging", "main")
	env("alpha-api-production", "api", "production", "main")
	env("alpha-api-old", "api", "", "old")
	addon := func(short, label string, spec kube.KusoAddonSpec) {
		l := map[string]string{kube.LabelProject: "alpha"}
		if label != "" {
			l[kube.LabelEnv] = label
		}
		spec.Project, spec.Kind = "alpha", "postgres"
		seed(kube.GVRAddons, "KusoAddon", "alpha-"+short, l, nil, &kube.KusoAddon{Spec: spec})
	}
	addon("db", "", kube.KusoAddonSpec{})
	addon("db-qa", "qa", kube.KusoAddonSpec{})
	addon("db-used", "qa", kube.KusoAddonSpec{})
	addon("db-ext", "qa", kube.KusoAddonSpec{External: &kube.KusoAddonExternal{SecretName: "s"}})
	addon("db-inst", "qa", kube.KusoAddonSpec{UseInstanceAddon: "pg"})
	addon("db-dev", "", kube.KusoAddonSpec{})
	addon("db-cron", "qa", kube.KusoAddonSpec{})
	addon("db-lit", "qa", kube.KusoAddonSpec{})
	addon("db-copy", "qa", kube.KusoAddonSpec{RestoreFrom: &kube.KusoAddonRestoreFrom{}})
	seed(kube.GVRCrons, "KusoCron", "alpha-nightly", map[string]string{kube.LabelProject: "alpha"}, nil, &kube.KusoCron{Spec: kube.KusoCronSpec{Project: "alpha",
		Env: []kube.KusoRunEnv{{Name: "X", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "alpha-db-cron-conn", "key": "X"}}}}}})
	build := func(name, short, branch string) {
		seed(kube.GVRBuilds, "KusoBuild", name, nil, map[string]string{"kuso.sislelabs.com/build-phase": "running"},
			&kube.KusoBuild{Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-" + short, Branch: branch, Ref: strings.Repeat("a", 40)}})
	}
	build("b-prod", "web", "main")
	build("b-qa", "web", "qa")
	build("b-orphan", "web", "nobody")
	build("b-staging", "web-staging", "main")
	run := func(name, short, envCR string) {
		var annos map[string]string
		if envCR != "" {
			annos = map[string]string{runs.AnnRunEnv: envCR}
		}
		seed(kube.GVRRuns, "KusoRun", name, nil, annos, &kube.KusoRun{Spec: kube.KusoRunSpec{Project: "alpha", Service: "alpha-" + short}})
	}
	run("r-prod", "web", "alpha-web-production")
	run("r-old", "web", "")
	run("r-gone", "web", "alpha-web-deleted")
	run("r-qa", "web", "alpha-web-qa")
	// s-prod runs as production, s-qa as qa, s-qa-data as qa with
	// production's data.
	sandbox := func(name, label string, prodData bool) {
		seed(kube.GVRRuns, "KusoRun", name,
			map[string]string{kube.LabelProject: "alpha", runs.LabelSandbox: "true", "kuso.sislelabs.com/run-phase": "running"},
			map[string]string{runs.AnnRunEnv: "alpha-web-" + label, runs.AnnRunEnvLabel: label, "kuso.sislelabs.com/run-phase": "running",
				runs.AnnSandboxExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
			&kube.KusoRun{Spec: kube.KusoRunSpec{Project: "alpha", Service: "alpha-web", Mode: kube.RunModeSandbox,
				Image: &kube.KusoImage{Repository: "r/alpha/web", Tag: "t"}, Sandbox: &kube.KusoRunSandbox{ProductionData: prodData}}})
	}
	sandbox("s-prod", "production", false)
	sandbox("s-qa", "qa", false)
	sandbox("s-qa-data", "qa", true)

	iss, err := auth.NewIssuer("test-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if d.DB != nil {
		iss.SetPermissionResolver(func(ctx context.Context, c *auth.Claims) ([]string, bool) {
			perms, err := auth.EffectivePermissions(ctx, d, c.UserID)
			return perms, err == nil
		})
		iss.SetTenancyResolver(d.ListUserTenancyCached)
	}
	secret := func(name string, kv map[string]string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}}, Data: bytesOf(kv)}
	}
	cs := kubefake.NewSimpleClientset(
		secret("alpha-db-qa-conn", map[string]string{"QA_URL": "postgres://u:qa-password@alpha-db-qa:5432/d"}),
		secret("alpha-db-conn", map[string]string{"PROD_URL": "postgres://u:prod-password@alpha-db:5432/d"}),
		secret("alpha-db-dev-conn", map[string]string{"DEV_URL": "postgres://u:dev-password@alpha-db-dev:5432/d"}),
		secret("alpha-web-secrets", map[string]string{"SERVICE_KEY": "service-secret"}),
		secret("alpha-web-qa-secrets", map[string]string{"QA_KEY": "qa-secret"}),
		secret("alpha-shared", map[string]string{"SHARED": "shared-secret"}),
	)
	kc := &kube.Client{Clientset: cs, Dynamic: dyn}
	t.Cleanup(func() { httphandlers.SetRateLimiterDB(nil) })
	ps, as, cr, ss := projects.New(kc, "kuso"), addons.New(kc, "kuso"), crons.New(kc, "kuso"), secrets.New(kc, "kuso")
	shared := projectsecrets.New(kc, "kuso")
	// As main wires them.
	ps.AddonConnSecrets, ps.AutoMountConnSecrets = as.ConnSecretsForProject, as.AutoMountConnSecrets
	ps.RefreshEnvAddons, ps.ReferenceableConnSecrets = as.RefreshEnvScope, as.ReferenceableConnSecrets
	shared.OnKeyRemoved, shared.OnKeySet = ps.DropSharedKeyFromServices, ps.ResyncSharedKeySubscribers
	ss.OnKeyChanged = func(ctx context.Context, project, service, key string) error {
		return errors.Join(ps.ResyncServiceSharedKey(ctx, project, service, key), ps.ResyncSecretFiles(ctx, project, service, key))
	}
	ss.CheckUnset = ps.CheckSecretKeyUnused
	cr.AddonConnSecrets = as.ConnSecretsForProject
	if d.DB != nil {
		ps.RecordRevision = func(ctx context.Context, project, kind, name, summary string, snapshot []byte) {
			_ = d.InsertRevision(ctx, db.Revision{Project: project, Kind: kind, Name: name, Summary: summary, Snapshot: snapshot})
		}
		as.RecordRevision = ps.RecordRevision
	}
	var aud *audit.Service
	if d.DB != nil {
		aud = audit.New(t.Context(), d)
	}
	deps := Deps{
		DB: d, LogDB: &db.LogDB{}, Issuer: iss, Kube: kc, Namespace: "kuso", Audit: aud,
		Projects: ps, Secrets: ss, Builds: builds.New(kc, "kuso"),
		Spec: &spec.Reconciler{Projects: ps, Addons: as, Crons: cr, Secrets: ss},
		Logs: logs.New(kc, "kuso"), Addons: as, Crons: cr,
		Rehearsals: &rehearsal.Service{Store: d, Kube: kc, Addons: as, HomeNS: "kuso"},
		Runs:       runs.New(kc, "kuso", nil), ProjectSecrets: shared,
		UsageHistory: &podusage.Store{}, RegistryAuth: &registryauth.Store{}, InstanceSecrets: &instancesecrets.Service{},
		Logger: slog.New(slog.DiscardHandler), BaseCtx: t.Context(),
	}
	if with != nil {
		with(&deps)
	}
	h := NewRouter(deps)
	return &envScopeRig{r: h.(chi.Router), iss: iss, dyn: dyn, cs: cs}
}

func bytesOf(kv map[string]string) map[string][]byte {
	out := map[string][]byte{}
	for k, v := range kv {
		out[k] = []byte(v)
	}
	return out
}

// do sends a request and reports whether the token's scope refused it.
func (g *envScopeRig) do(tok, method, target, body string) (refused bool, w *httptest.ResponseRecorder) {
	w = callKnown(g.r, tok, method, target, body)
	return w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "API token's scope"), w
}

// fill replaces a route's parameters.
func fill(pattern string, vars map[string]string) string {
	return routeParam.ReplaceAllStringFunc(pattern, func(p string) string {
		if v, ok := vars[strings.Trim(p, "{}")]; ok {
			return v
		}
		return "x1"
	})
}

// TestEnvLimitedTokenCannotTouchProduction calls every scoped route with a
// full-access token limited to staging and qa, every way there is to name
// production (or something that can't be told from it), and requires a
// refusal and no change in the cluster.
func TestEnvLimitedTokenCannotTouchProduction(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	g := newEnvScopeRigDB(t, &db.DB{})
	rules := auth.EnvRoutes()
	tok := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa", "staging"}})

	for key, need := range auth.ScopedRoutes() {
		method, pattern, _ := strings.Cut(key, " ")
		rule := rules[key]
		if rule == auth.EnvMetadata {
			if method != http.MethodGet && !slices.Contains(readMutations, key) && !slices.Contains(redispatchMutations, key) {
				t.Errorf("%s changes something and is open to env-limited tokens as metadata", key)
			}
			continue
		}
		eachProductionRequest(pattern, func(path, body string) {
			refused, w := g.do(tok, method, path, body)
			if !refused {
				t.Errorf("%s (%s) %s %s: %d %s", key, need, path, body, w.Code, w.Body)
			}
			if wr := g.writes(); len(wr) > 0 {
				t.Errorf("%s %s %s changed the cluster: %v", key, path, body, wr)
			}
		})
	}
}

// eachProductionRequest calls fn with every way there is to name production
// (or something that can't be told from it) on a route.
func eachProductionRequest(pattern string, fn func(path, body string)) {
	addonNames := []string{"db", "db-used", "db-ext", "db-inst", "alpha-db", "nope"}
	sandboxes := []string{"s-prod", "s-qa-data", "nope"}
	targets := []struct{ service, env, build, run string }{
		{"web", "", "b-prod", "r-prod"},
		{"web", "production", "b-orphan", "r-old"},
		{"web", "alpha-web-production", "nope", "r-gone"},
		{"web", "web-production", "b-staging", "nope"},
		{"alpha-web", "production", "b-prod", "r-prod"},
		{"worker", "production", "b-prod", "r-prod"},
		{"api", "old", "b-prod", "r-prod"},
		{"api", "alpha-api-old", "b-prod", "r-prod"},
		{"web", "nope", "b-prod", "r-prod"},
		{"web", "build:b-prod", "b-prod", "r-prod"},
		{"web", "run:r-old", "b-prod", "r-old"},
	}
	for i, tg := range targets {
		vars := map[string]string{"project": "alpha", "service": tg.service, "env": tg.env, "build": tg.build, "run": tg.run, "name": "FOO",
			"addon": addonNames[i%len(addonNames)], "sandbox": sandboxes[i%len(sandboxes)]}
		if strings.Contains(pattern, "{env}") && (tg.env == "" || strings.Contains(tg.env, ":")) {
			continue
		}
		path := fill(pattern, vars)
		if !strings.Contains(pattern, "{env}") {
			path += "?env=" + url.QueryEscape(tg.env)
		}
		for _, body := range []string{
			`{"command":["true"],"env":[],"environment":"` + tg.env + `","key":"FOO","value":"x"}`,
			`{"command":["true"],"environment":"` + tg.env + `","allowProductionData":true}`,
			`{"env":"` + tg.env + `","key":"FOO","value":"x"}`,
			`{"env":"` + tg.env + `","branch":"main","force":true}`,
			`{"branch":"main"}`,
			`{"branch":"nobody"}`,
			`{"branch":"main","ref":"` + strings.Repeat("a", 40) + `"}`,
			`{}`,
		} {
			// Bodies that a handler can't decode prove nothing.
			isRun := strings.HasSuffix(pattern, "/runs")
			if isRun && !strings.Contains(body, "command") || !isRun && strings.Contains(body, `"env":[]`) {
				continue
			}
			fn(path, body)
		}
	}
}

// Through a service that is staging's own, production is still out of reach.
func TestEnvLimitedTokenOnCloneService(t *testing.T) {
	t.Parallel()
	g := newEnvScopeRig(t)
	tok := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"staging"}})
	const s = "/api/projects/alpha/services/web-staging"
	for _, c := range []struct{ method, path, body string }{
		{"POST", s + "/promote", `{"from":"staging","to":"alpha-web-production"}`},
		{"POST", "/api/projects/alpha/services/web/promote", `{"from":"production","to":"staging"}`},
		{"POST", "/api/projects/alpha/services/web/promote", `{"from":"staging","to":"production"}`},
		{"PUT", "/api/projects/alpha/services/web/envs/production/image", `{"tag":"v2"}`},
		{"POST", s + "/restart", `{"env":"alpha-web-production"}`},
		{"POST", s + "/envs/alpha-web-production/runs", `{"command":["true"]}`},
		{"POST", s + "/builds/b-prod/rollback", `{"env":"alpha-web-production"}`},
		{"POST", s + "/builds/b-prod/cancel", `{}`},
		// A build of one commit of production's branch can hold back
		// production's builds of that commit.
		{"POST", s + "/builds", `{"ref":"` + strings.Repeat("a", 40) + `"}`},
		{"POST", s + "/builds/b-staging/cancel", `{}`},
		{"POST", s + "/builds/b-staging/retry-release", `{}`},
		{"GET", s + "/logs?env=alpha-web-production", ""},
		{"GET", s + "/logs?env=run:r-prod", ""},
		{"PUT", "/api/projects/alpha/services/web/envs/staging-production/env-vars/FOO", `{"value":"${{ db.URL }}"}`},
		{"PATCH", "/api/projects/alpha/services/web", `{"port":81}`},
		{"PUT", s + "/subscribed-addons", `{}`},
		{"PUT", s + "/shared-env-keys", `{}`},
		{"POST", s + "/domains", `{}`},
		{"GET", "/ws/projects/alpha/services/web-staging/terminal", ""},
	} {
		w := call(g.r, tok, c.method, c.path, c.body)
		// The reference in an override is refused after the role check.
		if strings.Contains(c.body, "${{") {
			if w.Code == http.StatusNoContent {
				t.Errorf("%s %s set a reference", c.method, c.path)
			}
			continue
		}
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "API token's scope") {
			t.Errorf("%s %s %s: %d %s", c.method, c.path, c.body, w.Code, w.Body)
		}
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("changed the cluster: %v", wr)
	}
}

const svcPath = "/api/projects/alpha/services/"

// envReachable is what a caller limited to qa and staging may do.
var envReachable = []struct{ method, path, body string }{
	{"POST", svcPath + "web/builds", `{"env":"qa"}`},
	{"POST", svcPath + "web/builds", `{"branch":"qa"}`},
	{"POST", svcPath + "web-staging/builds", `{}`},
	{"POST", svcPath + "web/builds/b-qa/cancel", `{}`},
	{"POST", svcPath + "web/builds/b-qa/retry-release", `{}`},
	{"POST", svcPath + "web/builds/b-qa/rollback", `{"env":"qa"}`},
	{"POST", svcPath + "web/restart", `{"env":"qa"}`},
	{"POST", svcPath + "web/envs/qa/runs", `{"command":["true"]}`},
	{"POST", svcPath + "web/envs/staging/runs", `{"command":["true"]}`},
	{"POST", svcPath + "web-staging/runs", `{"command":["true"]}`},
	{"GET", svcPath + "web/envs/qa/runs", ""},
	{"GET", svcPath + "web-staging/runs", ""},
	{"GET", "/api/projects/alpha/runs/r-qa", ""},
	{"POST", "/api/projects/alpha/runs/r-qa/cancel", ""},
	{"GET", svcPath + "web/logs?env=qa", ""},
	{"GET", svcPath + "web/logs?env=staging", ""},
	{"GET", svcPath + "web/logs?env=run:r-qa", ""},
	{"GET", svcPath + "web/logs?env=build:b-qa", ""},
	{"GET", svcPath + "web-staging/logs?env=build:b-staging", ""},
	{"GET", "/ws/projects/alpha/services/web/logs?env=qa", ""},
	{"GET", svcPath + "web/pods?env=qa", ""},
	{"GET", svcPath + "web/crash?env=qa", ""},
	{"GET", svcPath + "web/events?env=qa", ""},
	{"GET", svcPath + "web/env?env=qa", ""},
	{"GET", svcPath + "web/envs/qa/access", ""},
	{"GET", svcPath + "web/logs/search?env=qa", ""},
	{"GET", svcPath + "web/logs/search?env=staging", ""},
	{"GET", "/api/projects/alpha/logs/search?env=qa", ""},
	{"GET", svcPath + "web/errors?env=qa", ""},
	{"GET", svcPath + "web/errors/abc?env=qa", ""},
	{"GET", "/api/projects/alpha/errors/summary?env=qa", ""},
	{"GET", svcPath + "web/requests?env=qa", ""},
	{"GET", "/api/projects/alpha/requests?env=qa", ""},
	{"GET", "/api/projects/alpha/metrics?env=qa", ""},
	{"GET", "/api/projects/alpha/top?env=qa", ""},
	{"GET", "/api/kubernetes/envs/alpha-web-qa/metrics", ""},
	{"GET", "/api/kubernetes/envs/alpha-web-qa/timeseries", ""},
	{"GET", svcPath + "web/usage/history?env=alpha-web-qa", ""},
	{"GET", svcPath + "web/envs/qa/domains/status", ""},
	{"POST", svcPath + "web/wake?env=qa", ""},
	{"GET", "/api/projects/alpha/addons/db-qa/events", ""},
	{"GET", "/api/projects/alpha/addons/db-qa/logs", ""},
	{"GET", "/api/projects/alpha/addons/alpha-db-qa/pods", ""},
	{"GET", "/api/projects/alpha/addons/db-qa/sql/databases", ""},
	{"GET", "/api/projects/alpha/addons/db-qa/sql/tables", ""},
	{"GET", "/api/projects/alpha/addons/db-qa/sql/columns?schema=s&table=t", ""},
	{"GET", "/api/projects/alpha/addons/db-qa/sql/rows?schema=s&table=t", ""},
	{"POST", "/api/projects/alpha/addons/db-qa/sql/query", `{"query":"SELECT 1"}`},
	{"GET", "/api/projects/alpha/addons/db-qa/secret", ""},
	{"GET", "/ws/projects/alpha/addons/db-qa/portforward", ""},
	{"GET", svcPath + "web/envs/qa/resolved", ""},
	{"GET", svcPath + "web/envs/qa/serving-revert", ""},
	// A service that runs only in staging: its settings are staging's.
	{"PATCH", svcPath + "web-staging", `{"port":81}`},
	{"PUT", svcPath + "web-staging/env-vars/FOO", `{"value":"x"}`},
	{"POST", svcPath + "web-staging/changes", `{"envSet":[{"name":"FOO","value":"x"}]}`},
	{"GET", svcPath + "web-staging/env", ""},
	{"GET", svcPath + "web-staging/drift?env=staging", ""},
	{"GET", "/api/projects/alpha/revisions/service/web-staging", ""},
	{"GET", "/api/projects/alpha/revisions/environment/web-qa", ""},
	{"POST", svcPath + "web/envs/qa/serving-revert", `{"token":"x"}`},
	{"PUT", svcPath + "web/envs/qa/image", `{"tag":"v2"}`},
	{"PUT", svcPath + "web/envs/staging/image", `{"tag":"v2"}`},
	{"POST", svcPath + "web/promote", `{"from":"staging","to":"qa"}`},
	{"PUT", svcPath + "web/envs/qa/password", `{}`},
	{"DELETE", svcPath + "web/envs/qa/password", ""},
	{"PUT", svcPath + "web/envs/qa/ip-allowlist", `{"ranges":["192.0.2.1"]}`},
	{"DELETE", svcPath + "web/envs/qa/ip-allowlist", ""},
	{"PUT", svcPath + "web/envs/staging/maintenance", `{"enabled":true}`},
	{"PUT", svcPath + "web/envs/qa/env-vars/FOO", `{"value":"x"}`},
	{"GET", svcPath + "web/secrets?env=qa", ""},
	{"POST", svcPath + "web/secrets", `{"key":"FOO","value":"x","env":"qa"}`},
	{"POST", svcPath + "web-staging/secrets", `{"key":"FOO","value":"x"}`},
	{"DELETE", "/api/projects/alpha/runs/r-qa", ""},
	{"GET", "/api/projects/alpha/sandboxes?env=qa", ""},
	{"POST", "/api/projects/alpha/sandboxes", `{"service":"web","env":"qa"}`},
	{"POST", "/api/projects/alpha/sandboxes", `{"env":"qa","image":"node:22"}`},
	{"GET", "/api/projects/alpha/sandboxes/s-qa", ""},
	{"GET", "/api/projects/alpha/sandboxes/s-qa/logs", ""},
	{"POST", "/api/projects/alpha/sandboxes/s-qa/extend", `{"ttl":"1h"}`},
	{"POST", "/api/projects/alpha/sandboxes/s-qa/exec", `{"command":["true"]}`},
	{"DELETE", "/api/projects/alpha/sandboxes/s-qa", ""},
}

// The same token gets past the check for its own environments. The empty
// DB then fails the request with a 500.
func TestEnvLimitedTokenReachesItsEnvironments(t *testing.T) {
	t.Parallel()
	g := newEnvScopeRig(t)
	tok := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa", "staging"}})
	staging := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"staging"}})
	nonProd := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{auth.EnvNonProduction}})
	read := g.token(t, auth.TokenScope{Access: auth.AccessRead, Environments: []string{"qa"}})
	for _, c := range envReachable {
		for name, tk := range map[string]string{"listed": tok, auth.EnvNonProduction: nonProd} {
			if _, w := g.do(tk, c.method, c.path, c.body); w.Code != http.StatusInternalServerError {
				t.Errorf("%s token, %s %s %s: %d %s, want it past the environment check", name, c.method, c.path, c.body, w.Code, w.Body)
			}
		}
		// Not listed: refused like production.
		if strings.Contains(c.path+c.body, "qa") {
			if refused, w := g.do(staging, c.method, c.path, c.body); !refused {
				t.Errorf("staging-only token, %s %s: %d %s", c.method, c.path, w.Code, w.Body)
			}
		}
		// A SQL query is a read: the server runs it read-only.
		if c.method != http.MethodGet && !strings.HasSuffix(c.path, "/sql/query") {
			if refused, w := g.do(read, c.method, c.path, c.body); !refused {
				t.Errorf("read token, %s %s: %d %s", c.method, c.path, w.Code, w.Body)
			}
		}
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("requests with no project role changed the cluster: %v", wr)
	}
}

// Every scoped route needs a decision about env-limited tokens. Adding a
// route to scopedRoutes fails here until it is in envRoutes too.
func TestEnvRoutesClassified(t *testing.T) {
	t.Parallel()
	scoped, rules := auth.ScopedRoutes(), auth.EnvRoutes()
	for key := range scoped {
		if _, ok := rules[key]; !ok {
			t.Errorf("%s is not classified in envRoutes", key)
		}
	}
	for key := range rules {
		if _, ok := scoped[key]; !ok {
			t.Errorf("envRoutes lists %s, which is not a scoped route", key)
		}
	}
}

// A route a build doesn't classify is refused, whatever its access.
func TestEnvLimitedTokenRefusedOnUnlistedRoutes(t *testing.T) {
	t.Parallel()
	g := newEnvScopeRig(t)
	tok := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}})
	rules := auth.EnvRoutes()
	for _, rt := range walkRoutes(t, g.r) {
		if rules[rt.String()] != auth.EnvRefused || slices.Contains(publicRoutes, rt.String()) {
			continue
		}
		if refused, w := g.do(tok, rt.method, fill(rt.pattern, map[string]string{"project": "alpha", "service": "web", "env": "qa"}), "{}"); !refused {
			t.Errorf("%s: %d %s", rt, w.Code, w.Body)
		}
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("changed the cluster: %v", wr)
	}
}
