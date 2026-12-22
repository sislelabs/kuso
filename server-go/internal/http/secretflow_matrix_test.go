package http

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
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

// jsonNames is every json tag of the server's and API's request types.
func jsonNames(t *testing.T) []string {
	t.Helper()
	seen := map[string]bool{}
	for _, root := range []string{"../../../api", "../http/handlers", "../projects", "../addons", "../crons", "../runs", "../builds", "../kube", "../secrets", "../projectsecrets", "../registrycreds"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				st, ok := n.(*ast.StructType)
				if !ok {
					return true
				}
				for _, fl := range st.Fields.List {
					if fl.Tag == nil {
						continue
					}
					raw, _ := strconv.Unquote(fl.Tag.Value)
					name, _, _ := strings.Cut(reflect.StructTag(raw).Get("json"), ",")
					if name != "" && name != "-" {
						seen[name] = true
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

var typeErr = regexp.MustCompile(`cannot unmarshal bool into Go (?:struct field \S*?\.|value of type )?(\S*) ?(?:of type )?(\S*)`)

// discover asks a route which fields its body has: each is sent with a type
// it can't be, and the decoder names the first one it minds. That is a
// request per name, so the names go in small groups to keep bodies short.
func discover(send func(body map[string]any) string, names []string, depth int) []bodyField {
	all := map[string]any{}
	for _, n := range names {
		all[n] = true
	}
	if answer := send(all); !unknownField.MatchString(answer) && !typeErr.MatchString(answer) {
		return nil
	}
	var out []bodyField
	for group := range slices.Chunk(names, 25) {
		out = append(out, discoverIn(send, group, names, depth)...)
	}
	return out
}

func discoverIn(send func(body map[string]any) string, group, names []string, depth int) []bodyField {
	left := map[string]bool{}
	for _, n := range group {
		left[n] = true
	}
	var out []bodyField
	for len(left) > 0 {
		body := map[string]any{}
		for n := range left {
			body[n] = true
		}
		answer := send(body)
		if u := unknownField.FindStringSubmatch(answer); u != nil && left[u[1]] {
			delete(left, u[1])
			continue
		}
		m := typeErr.FindStringSubmatch(answer)
		if m == nil {
			return out
		}
		name := m[1][strings.LastIndex(m[1], ".")+1:]
		kind, _, _ := strings.Cut(m[2], `"`)
		if !left[name] || kind == "" {
			return out
		}
		delete(left, name)
		f := bodyField{name: name, kind: kind}
		if depth > 0 && kind != "string" && kind != "[]string" && !strings.HasPrefix(kind, "map[") && !strings.HasPrefix(kind, "int") {
			list := strings.HasPrefix(kind, "[]")
			f.sub = discover(func(sub map[string]any) string {
				if list {
					return send(map[string]any{name: []any{sub}})
				}
				return send(map[string]any{name: sub})
			}, names, depth-1)
		}
		out = append(out, f)
	}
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

// matrixHidden are routes that don't say which field they mind.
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

// matrixReq is one generated request.
type matrixReq struct{ route, method, path, body string }

// matrixRequests generates every request of the matrix.
func matrixRequests(t *testing.T, routes []route, fields map[string][]bodyField, vars map[string]string) []matrixReq {
	t.Helper()
	var out []matrixReq
	add := func(rt route, p string, body any) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, matrixReq{rt.String(), rt.method, p, string(raw)})
	}
	apply := route{http.MethodPost, "/api/projects/{project}/apply"}
	for _, y := range matrixYAML() {
		out = append(out, matrixReq{apply.String(), apply.method, "/api/projects/alpha/apply", y})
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
		for _, p := range slices.Compact(paths) {
			add(rt, p, base)
			for _, f := range fs {
				for _, v := range hostile(f) {
					b := maps.Clone(base)
					b[f.name] = v
					if f.name == "into" || f.name == "name" {
						b["confirm"] = v
					}
					add(rt, p, b)
				}
			}
			for _, b := range pairs(fs, func(m map[string]any) any { return m }) {
				m := maps.Clone(base)
				maps.Copy(m, b.(map[string]any))
				add(rt, p, m)
			}
		}
	}
	return out
}

func TestEditorCannotMoveASecret(t *testing.T) {
	if testing.Short() {
		t.Skip("thousands of requests")
	}
	_, d := personRig(t)
	names := jsonNames(t)
	if len(names) < 300 {
		t.Fatalf("only %d JSON names found", len(names))
	}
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
		p := fill(rt.pattern, vars)
		g := probe
		fields[rt.String()] = discover(func(body map[string]any) string {
			raw, _ := json.Marshal(body)
			w := call(g.r, owner(g), rt.method, p, string(raw))
			if len(g.writes()) > 0 {
				probe = matrixWorld(t, d)
				g = probe
			}
			return w.Body.String()
		}, names, 2)
	}
	for rt, want := range matrixHidden {
		for _, w := range want {
			fields[rt] = append(fields[rt], bodyField{name: w, kind: "string"})
		}
	}
	for rt, want := range matrixMin {
		for _, w := range want {
			if !slices.ContainsFunc(fields[rt], func(f bodyField) bool { return f.name == w }) {
				t.Errorf("%s: the matrix no longer finds its field %q: %+v", rt, w, fields[rt])
			}
		}
	}
	callers := map[string]func(*envScopeRig) string{
		// With editorsMayEditProduction: only what could move a secret is refused.
		"trusted editor": func(g *envScopeRig) string {
			g.editorsMayEditProduction(true)
			return g.session(t, "editor", nil)
		},
		// Without: nothing production runs with may change either.
		"editor":   func(g *envScopeRig) string { return g.session(t, "editor", nil) },
		"qaeditor": func(g *envScopeRig) string { return g.session(t, "qaeditor", nil) },
		"deploy": func(g *envScopeRig) string {
			return g.session(t, "editor", &auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}})
		},
	}
	reqs := matrixRequests(t, routes, fields, vars)
	accepted, through := 0, map[string]int{}
	// try sends r and reports whether it left something wrong.
	prod := productionState(t, matrixWorld(t, d))
	// The cluster as each world was before its last write.
	snaps := map[*envScopeRig]map[string]string{}
	try := func(t *testing.T, g *envScopeRig, who, tok string, r matrixReq) (wrote, bad bool) {
		t.Helper()
		if snaps[g] == nil {
			snaps[g] = g.cluster(t)
		}
		w := callKnown(g.r, tok, r.method, r.path, r.body)
		if who != "trusted editor" {
			if diff := productionDiff(prod, productionState(t, g)); len(diff) > 0 {
				t.Errorf("%s %s %s %s: %d changed production:\n  %s", who, r.method, r.path, r.body, w.Code, strings.Join(diff, "\n  "))
				bad = true
			}
		}
		if w.Code < 300 {
			accepted++
			through[r.route]++
		}
		if strings.Contains(w.Body.String(), canarySeed) {
			t.Errorf("%s %s %s %s answered with a secret: %s", who, r.method, r.path, r.body, w.Body)
			bad = true
		}
		writes := g.writes()
		wrote = len(writes) > 0
		if !wrote {
			return false, bad
		}
		before := snaps[g]
		delete(snaps, g)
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
	for who, login := range callers {
		g := matrixWorld(t, d)
		tok := login(g)
		for _, r := range reqs {
			if wrote, _ := try(t, g, who, tok, r); wrote {
				g = matrixWorld(t, d)
			}
		}
	}
	for _, rt := range routes {
		var fs []string
		for _, f := range fields[rt.String()] {
			fs = append(fs, f.name)
		}
		t.Logf("%4d accepted of %s %v", through[rt.String()], rt, fs)
	}
	t.Logf("%d routes, %d requests for each of %d callers, %d accepted", len(routes), len(reqs), len(callers), accepted)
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
					pool[rt.String()] = append(pool[rt.String()], matrixReq{rt.String(), rt.method, fill(rt.pattern, v), ""})
				}
			case strings.Contains(rt.pattern, "{key}"):
				for _, n := range append(slices.Clone(hostileNames), "SMTP_PASS", "SHARED", "EVIL", "OPENAI_API_KEY") {
					v := maps.Clone(vars)
					v["key"] = n
					pool[rt.String()] = append(pool[rt.String()], matrixReq{rt.String(), rt.method, fill(rt.pattern, v), ""})
				}
			}
		}
		for _, rt := range allRoutes(t, probe.r) {
			if rt.method == http.MethodDelete && strings.HasPrefix(rt.pattern, "/api/projects/{project}/") && !strings.Contains(rt.pattern, "/webui") && len(pool[rt.String()]) == 0 {
				for _, over := range []map[string]string{{}, {"service": "web-staging", "env": "staging", "addon": "db-qa", "name": "staging"}, {"env": "alpha-web-qa", "name": "qa"}, {"env": "alpha-web-staging-production"}, {"env": "alpha-web-production"}, {"env": "production", "addon": "db", "name": "production"}} {
					v := maps.Clone(vars)
					maps.Copy(v, over)
					p := fill(rt.pattern, v)
					pool[rt.String()] = append(pool[rt.String()], matrixReq{rt.String(), rt.method, p + "?confirm=" + v["addon"] + v["name"], ""},
						matrixReq{rt.String(), rt.method, p + "?confirm=" + v["name"], ""})
				}
			}
		}
		all := slices.Sorted(maps.Keys(pool))
		// Writes of variables and secrets are where the state is.
		flows := slices.DeleteFunc(slices.Clone(all), func(k string) bool {
			return !strings.Contains(k, "env") && !strings.Contains(k, "secret") && !strings.Contains(k, "addons") && !strings.Contains(k, "changes") && !strings.HasSuffix(k, "/services")
		})
		for seed := range uint64(120) {
			rng := rand.New(rand.NewPCG(seed, 1))
			g := matrixWorld(t, d)
			who, keys := "trusted editor", flows
			if seed >= 60 {
				who, keys = "editor", all
			}
			tok := callers[who](g)
			var done []string
			if _, err := d.ExecContext(t.Context(), `TRUNCATE "Revision"`); err != nil {
				t.Fatal(err)
			}
			for range 150 {
				rs := pool[keys[rng.IntN(len(keys))]]
				r := rs[rng.IntN(len(rs))]
				if rng.IntN(10) == 0 {
					var id string
					if err := d.QueryRowContext(t.Context(), `SELECT id FROM "Revision" ORDER BY random() LIMIT 1`).Scan(&id); err == nil {
						r = matrixReq{"revert", http.MethodPost, "/api/projects/alpha/revisions/" + id + "/revert" + []string{"", "?mode=undo"}[rng.IntN(2)], "{}"}
					}
				}
				wrote, bad := try(t, g, who, tok, r)
				if wrote {
					done = append(done, r.method+" "+r.path+" "+r.body)
				}
				if bad {
					t.Logf("seed %d, after:\n  %s", seed, strings.Join(done, "\n  "))
					break
				}
			}
		}
	})
}
