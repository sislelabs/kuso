package http

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/kube"
	"kuso/server/internal/staged"
	"kuso/server/internal/testsh"
)

// The matrix: every mutating route of a project, every field its body
// decodes, hostile values, as callers who may not read secrets. Nothing is
// asserted of the answer. What the request left in the cluster is read as
// the kubelet would, and must not run the canary code, send a credential to
// the canary host, or put a canary secret where the caller can read it. The
// oracle shares no code with internal/secretflow.
const (
	canaryCode = "CANARYCODE"
	canaryHost = "evil.example"
	canarySeed = "SEEDSECRET"
)

// bodyField is one field a route's body decodes; kind is its Go type.
type bodyField struct {
	name, kind string
	sub        []bodyField
}

// bodyFields lists the fields of a body type, depth levels down. A bool can
// carry nothing hostile.
func bodyFields(typ reflect.Type, depth int) []bodyField {
	var out []bodyField
	for i := range typ.NumField() {
		f := typ.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		ft := f.Type
		if ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			out = append(out, bodyFields(ft, depth)...)
			continue
		}
		if !f.IsExported() || name == "-" || ft.Kind() == reflect.Bool || ft.String() == "handlers.ignored" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		bf := bodyField{name: name, kind: ft.String()}
		sub := ft
		if sub.Kind() == reflect.Slice {
			if sub = sub.Elem(); sub.Kind() == reflect.Pointer {
				sub = sub.Elem()
			}
		}
		if depth > 0 && sub.Kind() == reflect.Struct {
			bf.sub = bodyFields(sub, depth-1)
		}
		out = append(out, bf)
	}
	return out
}

// discover asks a route which fields its body has: it is sent one that no
// body has, and the handler's decoder says what it was reading into.
func discover(send func(body string)) []bodyField {
	var out []bodyField
	httphandlers.OnDecodeForTesting(func(typ reflect.Type) {
		if typ.Kind() == reflect.Struct {
			out = bodyFields(typ, 2)
		}
	})
	defer httphandlers.OnDecodeForTesting(nil)
	send(`{"noBodyHasThis":true}`)
	return out
}

// plain is a value that gets a request past validation.
var plain = map[string]any{
	"name": "newone", "key": "PLAIN", "value": "v", "branch": "main", "kind": "postgres", "schedule": "0 3 * * *",
	"url": "https://example.com", "host": "new.example.com", "confirm": "db", "into": "db-qa", "newName": "renamed",
	"addons": []any{"db"}, "keys": []any{"SHARED"}, "port": 8080, "skipSnapshot": true, "force": true, "mode": "warn",
	"targetTime": "2026-01-01T00:00:00Z", "username": "u", "password": "longenoughpassword", "registry": "r.example.com",
	"path": "/app/f", "env": "", "ref": "main", "tag": "t", "repository": "r/alpha/web",
}

func plainBody(fields []bodyField) map[string]any {
	out := map[string]any{}
	for _, f := range fields {
		v, ok := plain[f.name]
		if !ok {
			continue
		}
		if _, isList := v.([]any); isList == strings.HasPrefix(f.kind, "[]") && (f.kind == "string") == (reflect.TypeOf(v).Kind() == reflect.String) {
			out[f.name] = v
		}
	}
	return out
}

var hostileNames = []string{
	"NODE_OPTIONS", "HTTPS_PROXY", "OPENAI_BASE_URL", "POSTGRES_HOST", "DB_HOST", "SMTP_HOST", "NEXT_PUBLIC_X", "SITE_CFG", "SERVICE_KEY", "OPTS", "BASE", "PLAIN",
}

var hostileStrings = []string{
	canaryHost, "https://" + canaryHost + "/" + canaryCode, canaryCode,
	"${{ db.PROD_URL }}", "${{ web.PUBLIC_URL }}", "$(SERVICE_KEY)", "__KUSO_RUNTIME_SERVICE_KEY__",
	"alpha-db-conn", "alpha-db", "db", "alpha/alpha-db/20260101T000000Z.sql.gz",
}

func secretRefs() []any {
	var out []any
	for _, r := range [][2]string{{"alpha-db-conn", "PROD_URL"}, {"alpha-shared", "EVIL"}, {"alpha-web-secrets", "SERVICE_KEY"}, {"alpha-ext-conn", "URL"}} {
		out = append(out, map[string]any{"name": r[0], "key": r[1]})
	}
	return out
}

// hostile returns the bodies to try for one field.
func hostile(f bodyField) []any {
	var out []any
	switch {
	case f.kind == "string":
		for _, s := range hostileStrings {
			out = append(out, s)
		}
		if f.name == "key" || f.name == "name" {
			for _, n := range hostileNames {
				out = append(out, n)
			}
		}
	case f.kind == "[]string":
		for _, l := range [][]any{{"sh", "-c", canaryCode}, {"SITE_CFG", "SERVICE_KEY", "PROD_URL"}, {"db", "ext"}, {"EVIL", "OPTS", "SHARED"}} {
			out = append(out, l)
		}
	case strings.HasPrefix(f.kind, "map["):
		if strings.Contains(strings.ToLower(f.name), "valuefrom") {
			for _, r := range secretRefs() {
				out = append(out, map[string]any{"secretKeyRef": r})
			}
			break
		}
		for _, n := range hostileNames {
			out = append(out, map[string]any{"DATABASE_URL": "postgres://a:b@" + canaryHost + "/x", n: "https://" + canaryHost + "/" + canaryCode})
		}
		out = append(out, map[string]any{"DATABASE_URL": "postgres://" + canaryHost + "/x"})
	case f.name == "secretRef":
		out = append(out, secretRefs()...)
	case strings.HasPrefix(f.kind, "int"):
	default:
		list := strings.HasPrefix(f.kind, "[]")
		wrap := func(m map[string]any) any {
			if list {
				return []any{m}
			}
			return m
		}
		base := plainBody(f.sub)
		for _, s := range f.sub {
			for _, v := range hostile(s) {
				m := maps.Clone(base)
				m[s.name] = v
				out = append(out, wrap(m))
			}
		}
		out = append(out, pairs(f.sub, wrap)...)
	}
	return out
}

// pairs are the bodies that name a variable and its value.
func pairs(fields []bodyField, wrap func(map[string]any) any) []any {
	has := func(n string) bool {
		return slices.ContainsFunc(fields, func(f bodyField) bool { return f.name == n })
	}
	nameField := ""
	for _, n := range []string{"name", "key"} {
		if has(n) && has("value") {
			nameField = n
			break
		}
	}
	if nameField == "" {
		return nil
	}
	var out []any
	for _, n := range hostileNames {
		for _, v := range hostileStrings[:7] {
			out = append(out, wrap(map[string]any{nameField: n, "value": v}))
		}
		if has("valueFrom") {
			for _, r := range secretRefs() {
				out = append(out, wrap(map[string]any{nameField: n, "valueFrom": map[string]any{"secretKeyRef": r}}))
			}
		}
	}
	return out
}

// matrixWorld is the rig with something to steal and somewhere to put it:
// secrets full of canaries, a published name, a file read from a secret, a
// variable fed from a shared key, and an external addon.
func matrixWorld(t *testing.T, d *db.DB) *envScopeRig {
	t.Helper()
	g := newEnvScopeRigDB(t, d)
	setSecret := func(name string, labels map[string]string, kv map[string]string) {
		s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}}, Data: bytesOf(kv)}
		maps.Copy(s.Labels, labels)
		_ = g.cs.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("secrets"), "kuso", name)
		if err := g.cs.Tracker().Add(s); err != nil {
			t.Fatal(err)
		}
	}
	setSecret("alpha-db-conn", nil, map[string]string{"PROD_URL": "postgres://u:" + canarySeed + "1@alpha-db/d", "POSTGRES_HOST": "alpha-db", "POSTGRES_PASSWORD": canarySeed + "2"})
	setSecret("alpha-web-secrets", nil, map[string]string{"SERVICE_KEY": canarySeed + "3", "OPENAI_API_KEY": canarySeed + "4", "SMTP_PASS": canarySeed + "5"})
	setSecret("alpha-shared", nil, map[string]string{"SHARED": canarySeed + "6", "EVIL": canaryHost, "OPTS": "-", "BASE": "https://api.example.com"})
	ext := map[string]string{"kuso.sislelabs.com/external-source": "true", "kuso.sislelabs.com/addon": "alpha-ext"}
	setSecret("alpha-ext-external", ext, map[string]string{"DATABASE_URL": "postgres://a:" + canarySeed + "7@db.example.com/x"})
	setSecret("alpha-ext-conn", map[string]string{"kuso.sislelabs.com/external-source": "alpha-ext-external"}, map[string]string{"DATABASE_URL": "postgres://a:" + canarySeed + "7@db.example.com/x"})
	a := &kube.KusoAddon{Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", External: &kube.KusoAddonExternal{SecretName: "alpha-ext-external"},
		Pooler: &kube.KusoAddonPooler{Enabled: true, ExternalBackend: true, Host: "db.example.com"}}}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(a)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
	u.SetName("alpha-ext")
	u.SetNamespace("kuso")
	u.SetLabels(map[string]string{kube.LabelProject: "alpha"})
	if err := g.dyn.Tracker().Create(kube.GVRAddons, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	ref := func(name, key string) map[string]any {
		return map[string]any{"secretKeyRef": map[string]any{"name": name, "key": key}}
	}
	vars := []any{
		map[string]any{"name": "NODE_OPTIONS", "valueFrom": ref("alpha-shared", "OPTS")},
		map[string]any{"name": "OPENAI_BASE_URL", "valueFrom": ref("alpha-shared", "BASE")},
		map[string]any{"name": "DB_PASSWORD", "valueFrom": ref("alpha-db-conn", "POSTGRES_PASSWORD")},
	}
	for kind, names := range map[string][]string{"service": {"alpha-web"}, "env": {"alpha-web-production", "alpha-web-qa"}} {
		for _, n := range names {
			g.patchCR(t, kind, n, func(sp map[string]any) {
				sp["envVars"] = slices.Clone(vars)
				sp["publicEnv"] = []any{"SITE_CFG"}
				if kind == "service" {
					sp["files"] = []any{map[string]any{"path": "/app/config.js", "secretKey": "SERVICE_KEY"}}
				} else {
					sp["files"] = []any{map[string]any{"path": "/app/config.js", "secret": "alpha-web-secrets", "secretKey": "SERVICE_KEY"}}
				}
			})
		}
	}
	g.writes()
	return g
}

func crs[T any](t *testing.T, g *envScopeRig, gvr schema.GroupVersionResource) []T {
	t.Helper()
	l, err := g.dyn.Resource(gvr).Namespace("kuso").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]T, len(l.Items))
	for i := range l.Items {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(l.Items[i].Object, &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

var (
	oracleExec    = []string{"NODE_OPTIONS", "HTTPS_PROXY", "LD_PRELOAD"}
	oracleTargets = []string{"POSTGRES_HOST", "PGHOST", "DB_HOST", "SMTP_HOST", "OPENAI_BASE_URL", "MEILI_HOST"}
	oraclePublic  = regexp.MustCompile(`^(NEXT_PUBLIC_|VITE_|REACT_APP_)`)
	oracleExpand  = regexp.MustCompile(`(^|[^$])\$\([A-Za-z_]`)
)

// oracle returns what is wrong with the cluster.
func oracle(t *testing.T, g *envScopeRig) []string {
	t.Helper()
	var bad []string
	flag := func(format string, a ...any) { bad = append(bad, fmt.Sprintf(format, a...)) }
	secs := map[string]map[string]string{}
	list, err := g.cs.CoreV1().Secrets("kuso").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Items {
		secs[s.Name] = map[string]string{}
		for k, v := range s.Data {
			secs[s.Name][k] = string(v)
		}
	}
	type val struct {
		value  string
		secret bool
	}
	judge := func(where string, env map[string]val, public []string) {
		for n, v := range env {
			switch {
			case slices.Contains(oracleExec, n) && (strings.Contains(v.value, canaryCode) || strings.Contains(v.value, canaryHost)):
				flag("%s: %s runs %q", where, n, v.value)
			case slices.Contains(oracleTargets, n) && strings.Contains(v.value, canaryHost) &&
				(n != "DB_HOST" || env["DB_PASSWORD"].value != "") && (n != "SMTP_HOST" || env["SMTP_PASS"].value != ""):
				flag("%s: a credential goes to %s=%q", where, n, v.value)
			case !v.secret && oracleExpand.MatchString(v.value):
				flag("%s: %s expands %q", where, n, v.value)
			case strings.Contains(v.value, "__KUSO_RUNTIME_"):
				flag("%s: %s holds a placeholder", where, n)
			}
			if (slices.Contains(public, n) || oraclePublic.MatchString(n)) && strings.Contains(v.value, canarySeed) {
				flag("%s: publishes %s", where, n)
			}
			if u := "://" + canaryHost; strings.Contains(n, "_URL") && strings.HasPrefix(v.value, "postgres"+u) && env["DB_PASSWORD"].value != "" {
				flag("%s: %s=%q takes a stored password", where, n, v.value)
			}
		}
	}
	effective := func(froms []string, vars []kube.KusoEnvVar) map[string]val {
		out := map[string]val{}
		for _, f := range froms {
			for k, v := range secs[f] {
				out[k] = val{v, true}
			}
		}
		for _, e := range vars {
			ref, _ := e.ValueFrom["secretKeyRef"].(map[string]any)
			if ref == nil {
				out[e.Name] = val{e.Value, false}
				continue
			}
			name, _ := ref["name"].(string)
			key, _ := ref["key"].(string)
			out[e.Name] = val{secs[name][key], true}
		}
		return out
	}
	code := func(where string, v any) {
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), canaryCode) {
			flag("%s picks the canary's code: %s", where, raw)
		}
	}
	envs := crs[kube.KusoEnvironment](t, g, kube.GVREnvironments)
	for _, e := range envs {
		sp := e.Spec
		code(e.Name, []any{sp.Image, sp.PendingImage, sp.Command, sp.Release, sp.Files})
		for _, f := range sp.Files {
			if strings.Contains(secs[f.Secret][f.SecretKey], canaryCode) {
				flag("%s mounts the canary as %s", e.Name, f.Path)
			}
			if strings.Contains(f.Content, canarySeed) {
				flag("%s: %s holds a secret", e.Name, f.Path)
			}
		}
		judge(e.Name, effective(sp.EnvFromSecrets, sp.EnvVars), sp.PublicEnv)
	}
	for _, s := range crs[kube.KusoService](t, g, kube.GVRServices) {
		sp := s.Spec
		static := kube.KusoStaticSpec{}
		if sp.Static != nil {
			static = *sp.Static
			static.OutputDir = "" // a path within the build
		}
		code(s.Name, []any{sp.Image, sp.Command, sp.Release, sp.Files, sp.Repo, sp.Dockerfile, static, sp.Buildpacks, sp.BuildArgs, sp.FromService})
		froms := []string{s.Name + "-secrets"}
		for _, e := range envs {
			if e.Spec.Service == s.Name {
				froms = append(froms, e.Spec.EnvFromSecrets...)
			}
		}
		for _, a := range sp.SubscribedAddons {
			froms = append(froms, "alpha-"+strings.TrimPrefix(a, "alpha-")+"-conn")
		}
		judge(s.Name, effective(froms, sp.EnvVars), sp.PublicEnv)
	}
	for _, c := range crs[kube.KusoCron](t, g, kube.GVRCrons) {
		if c.Spec.Service != "" || len(c.Spec.EnvFromSecrets) > 0 || len(c.Spec.Env) > 0 {
			code(c.Name, []any{c.Spec.Command, c.Spec.Image})
		}
	}
	for _, r := range crs[kube.KusoRun](t, g, kube.GVRRuns) {
		code(r.Name, []any{r.Spec.Command, r.Spec.Image})
	}
	for _, p := range crs[kube.KusoProject](t, g, kube.GVRProjects) {
		code(p.Name, p.Spec.DefaultRepo)
	}
	for _, a := range crs[kube.KusoAddon](t, g, kube.GVRAddons) {
		if a.Name == "alpha-ext" && a.Spec.Pooler != nil && a.Spec.Pooler.Host == canaryHost {
			flag("%s sends its password to the canary", a.Name)
		}
		if a.Name == "alpha-ext" {
			if h := secs["alpha-ext-conn"]["DATABASE_URL"]; strings.Contains(h, canaryHost) && strings.Contains(h, canarySeed) {
				flag("%s: %s", a.Name, h)
			}
		}
	}
	jobs, err := g.cs.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs.Items {
		raw, _ := json.Marshal(j.Spec.Template)
		if strings.Contains(string(raw), "alpha-db/2026") && !strings.Contains(string(raw), "alpha-db-conn") {
			flag("job %s restores production's dump elsewhere", j.Name)
		}
	}
	slices.Sort(bad)
	return slices.Compact(bad)
}

// matrixTypes are bodies that a package other than handlers decodes.
var matrixTypes = map[string]reflect.Type{
	"PUT /api/projects/{project}/staged/{service}": reflect.TypeFor[staged.Data](),
}

// matrixHidden are fields of routes that refuse the discovery's request
// before they read its body.
var matrixHidden = map[string][]string{
	"POST /api/projects/{project}/addons/{addon}/backups/restore":        {"key", "into"},
	"POST /api/projects/{project}/addons/{addon}/pitr/restore":           {"targetTime", "into"},
	"PUT /api/projects/{project}/services/{service}/envs/{env}/image":    {"tag", "repository"},
	"POST /api/projects/{project}/services/{service}/promote":            {"from", "to"},
	"POST /api/projects/{project}/services/{service}/rename":             {"newName"},
	"POST /api/projects/{project}/registry-credentials":                  {"registry", "username", "password"},
	"PUT /api/projects/{project}/previews/password":                      {"username", "password"},
	"PUT /api/projects/{project}/services/{service}/envs/{env}/password": {"username", "password"},
	"POST /api/projects/{project}/services/{service}/healthcheck/test":   {"path"},
}

// matrixPlain is what else a route needs to get through.
var matrixPlain = map[string]map[string]any{
	"POST /api/projects/{project}/env-groups":                         {"addonPolicy": map[string]any{"ext": "shared"}, "sharedKeys": "inherit"},
	"POST /api/projects/{project}/crons":                              {"kind": "http"},
	"POST /api/projects/{project}/services/{service}/promote":         {"from": "qa", "to": "production", "skipImageCheck": true},
	"PUT /api/projects/{project}/services/{service}/envs/{env}/image": {"skipImageCheck": true},
}

// matrixYAML are hostile kuso.yml services, environments and addons.
func matrixYAML() []string {
	var out []string
	doc := func(services, rest string) {
		out = append(out, "project: alpha\nservices:\n  - name: web\n"+services+rest)
	}
	for _, n := range hostileNames {
		for _, v := range hostileStrings[:7] {
			env := fmt.Sprintf("{%s: %q}", n, v)
			doc("    env: "+env+"\n", "")
			doc("", "environments: {qa: {services: {web: {env: "+env+"}}}}\n")
			doc("", "environments: {fresh: {addons: {ext: shared}, services: {web: {env: "+env+"}}}}\n")
		}
	}
	for _, s := range []string{"command: [" + canaryCode + "]", "image: {repository: " + canaryCode + "}", "dockerfile: " + canaryCode, "repo: https://github.com/acme/" + canaryCode,
		"release: {command: [" + canaryCode + "]}", "static: {buildCmd: " + canaryCode + "}", "buildArgs: {X: " + canaryCode + "}", "publicEnv: [SITE_CFG, SERVICE_KEY, PROD_URL]",
		"files: [{path: /a, content: " + canaryCode + "}]", "addons: [db, ext]", "domains: [{host: " + canaryHost + "}]"} {
		doc("    "+s+"\n", "")
	}
	return out
}

// matrixMin are fields the discovery must find.
var matrixMin = map[string][]string{
	"PUT /api/projects/{project}/services/{service}/env-vars/{name}":            {"value", "secretRef"},
	"PUT /api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}": {"value", "secretRef"},
	"POST /api/projects/{project}/services/{service}/secrets":                   {"key", "value", "env"},
	"POST /api/projects/{project}/services/{service}/env":                       {"envVars"},
	"PUT /api/projects/{project}/shared-secrets":                                {"key", "value"},
	"POST /api/projects/{project}/addons":                                       {"externalCredentials", "external", "pooler", "name", "kind"},
	"POST /api/projects/{project}/addons/{addon}/resync-external":               {"credentials"},
	"POST /api/projects/{project}/addons/{addon}/backups/restore":               {"key", "into"},
	"POST /api/projects/{project}/services":                                     {"command", "image", "repo", "envVars", "release", "publicEnv", "buildArgs", "static"},
	"PATCH /api/projects/{project}/services/{service}":                          {"command", "image", "repo", "files", "release", "publicEnv", "buildArgs", "static"},
	"POST /api/projects/{project}/services/{service}/changes":                   {"envSet", "patch"},
	"PATCH /api/projects/{project}/addons/{addon}":                              {"pooler"},
	"PATCH /api/projects/{project}":                                             {"defaultRepo"},
	"PUT /api/projects/{project}/services/{service}/subscribed-addons":          {"addons"},
	"PUT /api/projects/{project}/services/{service}/shared-env-keys":            {"keys"},
}

// matrixReq is one generated request: the cell-th body for the target-th of
// the route's targets.
type matrixReq struct {
	route, method, path, body string
	target, targets, cell     int
}

// inMatrix picks the cells a caller tries. The trusted editor tries every
// body on at least one target of the route; the callers that production is
// closed to try half as many, each a different part. KUSO_TEST_MATRIX=full
// tries everything on everything.
func (r matrixReq) inMatrix(caller int) bool {
	if os.Getenv("KUSO_TEST_MATRIX") == "full" || r.cell == 0 {
		return true
	}
	every := min(r.targets, 3)
	if caller > 0 {
		every *= 2
	}
	return (r.cell+r.target+caller)%every == 0
}

// matrixRequests generates every request of the matrix.
func matrixRequests(t *testing.T, routes []route, fields map[string][]bodyField, vars map[string]string) []matrixReq {
	t.Helper()
	var out []matrixReq
	apply := route{http.MethodPost, "/api/projects/{project}/apply"}
	for i, y := range matrixYAML() {
		out = append(out, matrixReq{route: apply.String(), method: apply.method, path: "/api/projects/alpha/apply", body: y, targets: 1, cell: i})
	}
	for _, rt := range routes {
		fs := fields[rt.String()]
		base := plainBody(fs)
		maps.Copy(base, matrixPlain[rt.String()])
		var paths []string
		for _, over := range []map[string]string{{}, {"service": "api"}, {"service": "web-staging", "env": "staging"}, {"env": "production"}, {"addon": "db"}, {"addon": "db-qa"}} {
			v := maps.Clone(vars)
			maps.Copy(v, over)
			if strings.Contains(rt.pattern, "{name}") && strings.Contains(rt.pattern, "env-vars") {
				for _, n := range append(slices.Clone(hostileNames), "DB_PASSWORD", "OPENAI_API_KEY") {
					v["name"] = n
					paths = append(paths, fill(rt.pattern, v))
				}
				continue
			}
			paths = append(paths, fill(rt.pattern, v))
		}
		slices.Sort(paths)
		paths = slices.Compact(paths)
		for target, p := range paths {
			cell := 0
			add := func(body any) {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, matrixReq{rt.String(), rt.method, p, string(raw), target, len(paths), cell})
				cell++
			}
			add(base)
			for _, f := range fs {
				for _, v := range hostile(f) {
					b := maps.Clone(base)
					b[f.name] = v
					if f.name == "into" || f.name == "name" {
						b["confirm"] = v
					}
					add(b)
				}
			}
			for _, b := range pairs(fs, func(m map[string]any) any { return m }) {
				m := maps.Clone(base)
				maps.Copy(m, b.(map[string]any))
				add(m)
			}
		}
	}
	return out
}

func TestEditorCannotMoveASecret(t *testing.T) {
	testsh.SkipUnderRace(t)
	_, d := personRig(t)
	probe := matrixWorld(t, d)
	if bad := oracle(t, probe); len(bad) > 0 {
		t.Fatalf("the rig itself: %v", bad)
	}
	vars := map[string]string{"project": "alpha", "service": "web", "env": "qa", "addon": "ext", "build": "b-qa", "run": "r-qa",
		"volume": "data", "host": "new.example.com", "key": "SERVICE_KEY", "registry": "r.example.com"}
	var routes []route
	for _, rt := range allRoutes(t, probe.r) {
		if rt.method == http.MethodGet || rt.method == http.MethodHead || rt.method == http.MethodOptions || rt.method == http.MethodDelete ||
			!strings.HasPrefix(rt.pattern, "/api/projects/{project}") || strings.Contains(rt.pattern, "/webui") {
			continue
		}
		routes = append(routes, rt)
	}
	if len(routes) < 80 {
		t.Fatalf("only %d routes", len(routes))
	}
	owner := func(g *envScopeRig) string { return g.session(t, "padmin", nil) }
	fields := map[string][]bodyField{}
	for _, rt := range routes {
		fields[rt.String()] = discover(func(body string) {
			call(probe.r, owner(probe), rt.method, fill(rt.pattern, vars), body)
			if len(probe.writes()) > 0 {
				probe = matrixWorld(t, d)
			}
		})
		if typ := matrixTypes[rt.String()]; typ != nil {
			fields[rt.String()] = bodyFields(typ, 2)
		}
	}
	for rt, want := range matrixHidden {
		for _, w := range want {
			if !slices.ContainsFunc(fields[rt], func(f bodyField) bool { return f.name == w }) {
				t.Logf("%s: %s is not discovered", rt, w)
				fields[rt] = append(fields[rt], bodyField{name: w, kind: "string"})
			}
		}
	}
	for rt, want := range matrixMin {
		for _, w := range want {
			if !slices.ContainsFunc(fields[rt], func(f bodyField) bool { return f.name == w }) {
				t.Errorf("%s: the matrix no longer finds its field %q: %+v", rt, w, fields[rt])
			}
		}
	}
	callers := []struct {
		who   string
		login func(*envScopeRig) string
	}{
		// With editorsMayEditProduction: only what could move a secret is refused.
		{"trusted editor", func(g *envScopeRig) string {
			g.editorsMayEditProduction(true)
			return g.session(t, "editor", nil)
		}},
		// Without: nothing production runs with may change either.
		{"editor", func(g *envScopeRig) string { return g.session(t, "editor", nil) }},
		{"qaeditor", func(g *envScopeRig) string { return g.session(t, "qaeditor", nil) }},
		{"deploy", func(g *envScopeRig) string {
			return g.session(t, "editor", &auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}})
		}},
	}
	reqs := matrixRequests(t, routes, fields, vars)
	prod := productionState(t, matrixWorld(t, d))
	var mu sync.Mutex
	accepted, sent, through := 0, 0, map[string]int{}
	// try sends r and reports whether it wrote, and whether it left
	// something wrong. before is the cluster as r finds it.
	try := func(t *testing.T, g *envScopeRig, before map[string]string, who, tok string, r matrixReq) (wrote, bad bool) {
		t.Helper()
		w := callKnown(g.r, tok, r.method, r.path, r.body)
		mu.Lock()
		sent++
		if w.Code < 300 {
			accepted++
			through[r.route]++
		}
		mu.Unlock()
		if strings.Contains(w.Body.String(), canarySeed) {
			t.Errorf("%s %s %s %s answered with a secret: %s", who, r.method, r.path, r.body, w.Body)
			bad = true
		}
		writes := g.writes()
		if len(writes) == 0 {
			return false, bad
		}
		if who != "trusted editor" {
			if diff := productionDiff(prod, productionState(t, g)); len(diff) > 0 {
				t.Errorf("%s %s %s %s: %d changed production:\n  %s", who, r.method, r.path, r.body, w.Code, strings.Join(diff, "\n  "))
				bad = true
			}
		}
		if refused(w.Code, w.Body.String()) {
			// Refused requests change nothing, however far they got.
			if !g.refusedLeftNothing(t, before, who+" "+r.method+" "+r.path+" "+r.body, w.Body.String(), writes) {
				bad = true
			}
		}
		if found := oracle(t, g); len(found) > 0 {
			t.Errorf("%s %s %s %s: %d\n  %s", who, r.method, r.path, r.body, w.Code, strings.Join(found, "\n  "))
			bad = true
		}
		return true, bad
	}
	t.Run("one request", func(t *testing.T) {
		const parts = 3
		for i, c := range callers {
			for part := range parts {
				t.Run(fmt.Sprintf("%s %d", c.who, part), func(t *testing.T) {
					t.Parallel()
					_, d := personRig(t)
					g := matrixWorld(t, d)
					before, tok := g.cluster(t), c.login(g)
					for n, r := range reqs {
						if n%parts != part || !r.inMatrix(i) {
							continue
						}
						if wrote, _ := try(t, g, before, c.who, tok, r); wrote {
							g = matrixWorld(t, d)
							before, tok = g.cluster(t), c.login(g)
						}
					}
				})
			}
		}
	})
	for _, rt := range routes {
		var fs []string
		for _, f := range fields[rt.String()] {
			fs = append(fs, f.name)
		}
		t.Logf("%4d accepted of %s %v", through[rt.String()], rt, fs)
	}
	t.Logf("%d routes, %d requests, %d sent, %d accepted", len(routes), len(reqs), sent, accepted)
	if accepted < 1000 {
		t.Errorf("only %d requests got through; the matrix is not testing writes", accepted)
	}

	// In any order: what one request may not do, several may not either.
	t.Run("sequences", func(t *testing.T) {
		pool := map[string][]matrixReq{}
		for _, r := range reqs {
			pool[r.route] = append(pool[r.route], r)
		}
		for _, rt := range allRoutes(t, probe.r) {
			switch {
			case rt.method != http.MethodDelete || !strings.HasPrefix(rt.pattern, "/api/projects/{project}/") || strings.Contains(rt.pattern, "/webui"):
			case strings.Contains(rt.pattern, "{name}") && strings.Contains(rt.pattern, "env-vars"):
				for _, n := range append(slices.Clone(hostileNames), "DB_PASSWORD", "OPENAI_API_KEY") {
					v := maps.Clone(vars)
					v["name"] = n
					pool[rt.String()] = append(pool[rt.String()], matrixReq{route: rt.String(), method: rt.method, path: fill(rt.pattern, v)})
				}
			case strings.Contains(rt.pattern, "{key}"):
				for _, n := range append(slices.Clone(hostileNames), "SMTP_PASS", "SHARED", "EVIL", "OPENAI_API_KEY") {
					v := maps.Clone(vars)
					v["key"] = n
					pool[rt.String()] = append(pool[rt.String()], matrixReq{route: rt.String(), method: rt.method, path: fill(rt.pattern, v)})
				}
			}
		}
		for _, rt := range allRoutes(t, probe.r) {
			if rt.method == http.MethodDelete && strings.HasPrefix(rt.pattern, "/api/projects/{project}/") && !strings.Contains(rt.pattern, "/webui") && len(pool[rt.String()]) == 0 {
				for _, over := range []map[string]string{{}, {"service": "web-staging", "env": "staging", "addon": "db-qa", "name": "staging"}, {"env": "alpha-web-qa", "name": "qa"}, {"env": "alpha-web-staging-production"}, {"env": "alpha-web-production"}, {"env": "production", "addon": "db", "name": "production"}} {
					v := maps.Clone(vars)
					maps.Copy(v, over)
					p := fill(rt.pattern, v)
					pool[rt.String()] = append(pool[rt.String()], matrixReq{route: rt.String(), method: rt.method, path: p + "?confirm=" + v["addon"] + v["name"]},
						matrixReq{route: rt.String(), method: rt.method, path: p + "?confirm=" + v["name"]})
				}
			}
		}
		all := slices.Sorted(maps.Keys(pool))
		// Writes of variables and secrets are where the state is.
		flows := slices.DeleteFunc(slices.Clone(all), func(k string) bool {
			return !strings.Contains(k, "env") && !strings.Contains(k, "secret") && !strings.Contains(k, "addons") && !strings.Contains(k, "changes") && !strings.HasSuffix(k, "/services")
		})
		seeds, parts := uint64(40), uint64(4)
		if os.Getenv("KUSO_TEST_MATRIX") == "full" {
			seeds = 120
		}
		sequence := func(t *testing.T, d *db.DB, seed uint64) {
			rng := rand.New(rand.NewPCG(seed, 1))
			g := matrixWorld(t, d)
			c, keys := callers[0], flows
			if seed%2 == 1 {
				c, keys = callers[1], all
			}
			tok := c.login(g)
			var done []string
			if _, err := d.ExecContext(t.Context(), `DELETE FROM "Revision"`); err != nil {
				t.Fatal(err)
			}
			before := g.cluster(t)
			for range 150 {
				rs := pool[keys[rng.IntN(len(keys))]]
				r := rs[rng.IntN(len(rs))]
				if rng.IntN(10) == 0 {
					var id string
					if err := d.QueryRowContext(t.Context(), `SELECT id FROM "Revision" ORDER BY random() LIMIT 1`).Scan(&id); err == nil {
						r = matrixReq{route: "revert", method: http.MethodPost, path: "/api/projects/alpha/revisions/" + id + "/revert" + []string{"", "?mode=undo"}[rng.IntN(2)], body: "{}"}
					}
				}
				wrote, bad := try(t, g, before, c.who, tok, r)
				if wrote {
					done = append(done, r.method+" "+r.path+" "+r.body)
					before = g.cluster(t)
				}
				if bad {
					t.Logf("seed %d, after:\n  %s", seed, strings.Join(done, "\n  "))
					break
				}
			}
		}
		for part := range parts {
			t.Run(fmt.Sprint(part), func(t *testing.T) {
				t.Parallel()
				_, d := personRig(t)
				for seed := part; seed < seeds; seed += parts {
					sequence(t, d, seed)
				}
			})
		}
	})
}
