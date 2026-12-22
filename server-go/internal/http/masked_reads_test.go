package http

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// Every field that can hold a credential carries a marker, and every GET
// route is called without secrets:read: none may answer with a marker. What
// an editor reads back masked and sends again must keep the stored value.
func TestReadsWithoutSecretsReadShowNoCredential(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.Exec(`TRUNCATE "User", "ProjectGrant" CASCADE`); err != nil {
		t.Fatal(err)
	}
	d.EvictAllTenancy()
	g := newEnvScopeRigDB(t, d)
	get := func(gvr schema.GroupVersionResource, name string) *unstructured.Unstructured {
		t.Helper()
		o, err := g.dyn.Resource(gvr).Namespace("kuso").Get(t.Context(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(name, err)
		}
		return o
	}
	set := func(gvr schema.GroupVersionResource, name string, v map[string]any) {
		t.Helper()
		o := get(gvr, name)
		for k, x := range v {
			if err := unstructured.SetNestedField(o.Object, x, strings.Split(k, ".")...); err != nil {
				t.Fatal(k, err)
			}
		}
		if _, err := g.dyn.Resource(gvr).Namespace("kuso").Update(t.Context(), o, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	named := func(v string) []any { return []any{map[string]any{"name": "API_KEY", "value": v}} }
	file := func(v string) []any { return []any{map[string]any{"path": "/a", "content": v}} }
	set(kube.GVRProjects, "alpha", map[string]any{"spec.defaultRepo.url": "https://x:CANARY-projrepo@github.com/acme/a"})
	set(kube.GVRServices, "alpha-web", map[string]any{
		"spec.repo":      map[string]any{"url": "https://x:CANARY-svcrepo@github.com/acme/a"},
		"spec.buildArgs": map[string]any{"NPM_TOKEN": "CANARY-svcbuildargs"},
		"spec.envVars":   named("CANARY-svcenv"),
		"spec.files":     file("CANARY-svcfile"),
		"spec.command":   []any{"sh", "-c", "TOKEN=CANARY-svccmd run"},
		"spec.release":   map[string]any{"command": []any{"migrate", "--password", "CANARY-svcrelease"}, "timeoutSeconds": int64(60)},
		"spec.static":    map[string]any{"buildCmd": "TOKEN=CANARY-svcbuildcmd make", "outputDir": "dist"},
	})
	set(kube.GVRServices, "alpha-worker", map[string]any{"spec.runtime": "worker"})
	for _, e := range []string{"production", "qa"} {
		set(kube.GVREnvironments, "alpha-web-"+e, map[string]any{
			"spec.envVars":             named("CANARY-envenv"),
			"spec.overrides.buildArgs": map[string]any{"NPM_TOKEN": "CANARY-envbuildargs"},
			"spec.files":               file("CANARY-envfile"),
			"spec.command":             []any{"sh", "-c", "TOKEN=CANARY-envcmd run"},
			"spec.release":             map[string]any{"command": []any{"migrate", "--password", "CANARY-envrelease"}, "timeoutSeconds": int64(60)},
		})
	}
	set(kube.GVRBuilds, "b-prod", map[string]any{
		"spec.repo":      map[string]any{"url": "https://x:CANARY-buildrepo@github.com/acme/a"},
		"spec.buildArgs": map[string]any{"NPM_TOKEN": "CANARY-buildbuildargs"},
		"spec.buildEnv":  map[string]any{"NPM_TOKEN": "CANARY-buildenv"},
		"spec.static":    map[string]any{"buildCmd": "TOKEN=CANARY-buildbuildcmd make"},
	})
	const cronURL = "https://u:CANARY-cronuser@hooks.example.com/run?token=CANARY-cronurl"
	set(kube.GVRCrons, "alpha-nightly", map[string]any{
		"spec.kind": "http", "spec.url": cronURL, "spec.schedule": "0 3 * * *",
		"spec.command":              []any{"curl", "--token", "CANARY-croncmd"},
		"spec.onFailure.webhookURL": "https://hooks.example.com/CANARY-cronwebhook",
		"spec.env":                  named("CANARY-cronenv"),
	})
	set(kube.GVRRuns, "r-prod", map[string]any{
		"spec.command": []any{"sh", "-c", "PGPASSWORD=CANARY-runcmd psql -h db"},
		"spec.env":     named("CANARY-runenv"),
	})

	toks := map[string]string{}
	for who, role := range map[string]db.ProjectRole{"viewer": db.ProjectRoleViewer, "editor": db.ProjectRoleEditor, "admin": db.ProjectRoleAdmin} {
		if _, err := d.Exec(`INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
			VALUES ($1, $1, $1, 'h', true, 'local', NOW(), NOW())`, who); err != nil {
			t.Fatal(err)
		}
		if _, err := d.AddProjectGrant(t.Context(), "alpha", who, "", role); err != nil {
			t.Fatal(err)
		}
		if toks[who], err = g.iss.Sign(auth.Claims{UserID: who, Username: who}); err != nil {
			t.Fatal(err)
		}
	}
	marker := regexp.MustCompile(`CANARY-[a-z]+`)
	for _, r := range allRoutes(t, g.r) {
		// The rig has no cluster for the summary's metrics.
		if r.method != http.MethodGet || r.pattern == "/api/projects/summary" {
			continue
		}
		for _, who := range []string{"viewer", "editor"} {
			for _, env := range []string{"production", "qa", "alpha-web-qa"} {
				v := map[string]string{"project": "alpha", "service": "web", "env": env, "addon": "db", "build": "b-prod", "run": "r-prod", "name": "nightly", "kind": "service", "id": "1"}
				w := call(g.r, toks[who], r.method, fill(r.pattern, v), "")
				if m := marker.FindAllString(w.Body.String(), -1); len(m) > 0 {
					t.Errorf("%s %s (env %s) shows %v", who, r, env, m)
				}
			}
		}
	}

	const runs = "/api/projects/alpha/services/web/runs"
	if w := call(g.r, toks["admin"], "GET", runs, ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "CANARY-runcmd") {
		t.Errorf("admin's run list: %d %s", w.Code, w.Body)
	}

	// What was read masked goes back; only an admin may change production.
	const overrides = "/api/projects/alpha/services/web/envs/qa/overrides"
	mask := "••••••••"
	const svcPath, changes = "/api/projects/alpha/services/web", "/api/projects/alpha/services/web/changes"
	cmds := `"command":["sh","-c","TOKEN=` + mask + ` run"],"release":{"command":["migrate","--password","` + mask + `"],"timeoutSeconds":90}`
	svcCmds := cmds + `,"static":{"buildCmd":"TOKEN=` + mask + ` make","outputDir":"out"}`
	for _, c := range []struct{ who, path, body string }{
		{"editor", overrides, `{"set":{` + cmds + `}}`},
		{"admin", svcPath, `{` + svcCmds + `}`},
		{"editor", overrides, `{"buildArgs":{"NPM_TOKEN":"` + mask + `"}}`},
		{"admin", "/api/projects/alpha/services/web", `{"buildArgs":{"NPM_TOKEN":"` + mask + `"}}`},
	} {
		w := call(g.r, toks[c.who], "PATCH", c.path, c.body)
		if w.Code != http.StatusOK || c.who == "editor" && strings.Contains(w.Body.String(), "CANARY") {
			t.Errorf("PATCH %s: %d %s", c.path, w.Code, w.Body)
		}
	}
	if w := call(g.r, toks["admin"], "POST", changes+"?dryRun=1", `{"patch":{`+svcCmds+`}}`); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "CANARY") {
		t.Errorf("preview: %d %s", w.Code, w.Body)
	}
	if w := call(g.r, toks["admin"], "POST", changes, `{"patch":{`+svcCmds+`}}`); w.Code != http.StatusOK {
		t.Errorf("staged deploy: %d %s", w.Code, w.Body)
	}
	for path, body := range map[string]string{
		svcPath:   `{"command":["sh","-c","TOKEN=` + mask + ` env"]}`,
		overrides: `{"set":{"command":["sh","-c","TOKEN=` + mask + ` env"]}}`,
	} {
		if w := call(g.r, toks["admin"], "PATCH", path, body); w.Code != http.StatusBadRequest {
			t.Errorf("a mask in another command, PATCH %s: %d %s", path, w.Code, w.Body)
		}
	}
	for name, want := range map[string]string{"alpha-web": "svc", "alpha-web-qa": "env"} {
		gvr := kube.GVRServices
		if want == "env" {
			gvr = kube.GVREnvironments
		}
		o := get(gvr, name).Object
		cmd, _, _ := unstructured.NestedStringSlice(o, "spec", "command")
		rel, _, _ := unstructured.NestedStringSlice(o, "spec", "release", "command")
		secs, _, _ := unstructured.NestedInt64(o, "spec", "release", "timeoutSeconds")
		if fmt.Sprint(cmd, rel, secs) != "[sh -c TOKEN=CANARY-"+want+"cmd run] [migrate --password CANARY-"+want+"release] 90" {
			t.Errorf("stored commands of %s: %v %v %d", name, cmd, rel, secs)
		}
	}
	if st, _, _ := unstructured.NestedStringMap(get(kube.GVRServices, "alpha-web").Object, "spec", "static"); st["buildCmd"] != "TOKEN=CANARY-svcbuildcmd make" || st["outputDir"] != "out" {
		t.Errorf("stored static block: %v", st)
	}
	w := call(g.r, toks["editor"], "GET", "/api/projects/alpha/crons", "")
	var crons []struct {
		Metadata struct{ Name string }
		Spec     struct {
			URL     string
			Command []string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &crons); err != nil {
		t.Fatal(err)
	}
	for _, c := range crons {
		if c.Metadata.Name != "alpha-nightly" {
			continue
		}
		body, _ := json.Marshal(map[string]any{"schedule": "0 4 * * *", "url": c.Spec.URL, "command": c.Spec.Command})
		if w := call(g.r, toks["admin"], "PATCH", "/api/projects/alpha/crons/nightly", string(body)); w.Code != http.StatusOK {
			t.Errorf("cron patch: %d %s", w.Code, w.Body)
		}
	}
	if w := call(g.r, toks["admin"], "PATCH", "/api/projects/alpha/crons/nightly", `{"url":"https://other.example.com/?token=`+mask+`"}`); w.Code != http.StatusBadRequest {
		t.Errorf("a mask on another URL: %d %s", w.Code, w.Body)
	}
	cron := get(kube.GVRCrons, "alpha-nightly")
	url, _, _ := unstructured.NestedString(cron.Object, "spec", "url")
	cmd, _, _ := unstructured.NestedStringSlice(cron.Object, "spec", "command")
	sched, _, _ := unstructured.NestedString(cron.Object, "spec", "schedule")
	if url != cronURL || cmd[2] != "CANARY-croncmd" || sched != "0 4 * * *" {
		t.Errorf("stored cron: %s %v %s", url, cmd, sched)
	}
	svcArgs, _, _ := unstructured.NestedStringMap(get(kube.GVRServices, "alpha-web").Object, "spec", "buildArgs")
	envArgs, _, _ := unstructured.NestedStringMap(get(kube.GVREnvironments, "alpha-web-qa").Object, "spec", "overrides", "buildArgs")
	if got := fmt.Sprint(svcArgs["NPM_TOKEN"], " ", envArgs["NPM_TOKEN"]); got != "CANARY-svcbuildargs CANARY-envbuildargs" {
		t.Errorf("stored build args: %s", got)
	}

	// The masked spec applied again changes nothing that was masked, and a
	// plan of other values names no stored one.
	const apply = "/api/projects/alpha/apply?dryRun=1"
	doc := call(g.r, toks["editor"], "GET", "/api/projects/alpha/spec", "").Body.String()
	if !strings.Contains(doc, mask) {
		t.Fatalf("spec holds no mask:\n%s", doc)
	}
	plan := call(g.r, toks["admin"], "POST", apply, doc)
	for _, field := range []string{`"buildArgs"`, `"url"`, `"command"`, `"static"`, `"onFailure"`} {
		if plan.Code != http.StatusOK || strings.Contains(plan.Body.String(), field) {
			t.Errorf("plan of the masked spec changes %s: %d %s", field, plan.Code, plan.Body)
		}
	}
	plan = call(g.r, toks["admin"], "POST", apply, strings.ReplaceAll(doc, mask, "typed"))
	if !strings.Contains(plan.Body.String(), `"buildArgs"`) || strings.Contains(plan.Body.String(), "CANARY") {
		t.Errorf("plan of new values: %s", plan.Body)
	}
}
