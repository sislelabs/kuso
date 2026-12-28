package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/config"
)

// fullSession is every tool against a recording stub server.
func fullSession(t *testing.T, readOnly bool, handler http.HandlerFunc) (*mcp.ClientSession, func() []recordedReq) {
	t.Helper()
	var mu sync.Mutex
	var reqs []recordedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, recordedReq{r.Method, r.URL.RequestURI(), string(b)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "t"}, nil)
	Register(server, &config.Config{URL: srv.URL, Token: "t", ReadOnly: readOnly})
	serverT, clientT := mcp.NewInMemoryTransports()
	if _, err := server.Connect(context.Background(), serverT, nil); err != nil {
		t.Fatal(err)
	}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "t"}, nil).Connect(context.Background(), clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess, func() []recordedReq { mu.Lock(); defer mu.Unlock(); return append([]recordedReq(nil), reqs...) }
}

// A call without confirm must reach the tool, whose refusal says what the
// call would change: a schema that requires confirm answers a validation
// error instead (AG-6: undo's preview call failed that way).
func TestConfirmIsNeverRequired(t *testing.T) {
	for _, tool := range listAllTools(t, newFullSurfaceSession(t)) {
		var schema struct {
			Required []string `json:"required"`
		}
		b, _ := json.Marshal(tool.InputSchema)
		_ = json.Unmarshal(b, &schema)
		for _, r := range schema.Required {
			if r == "confirm" || r == "confirmName" {
				t.Errorf("%s requires %s", tool.Name, r)
			}
		}
	}
}

func reply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
}

// Clients auto-allow tools by readOnlyHint and warn on destructiveHint, so
// every tool says which it is.
func TestEveryToolIsAnnotated(t *testing.T) {
	writers := map[string]bool{}
	for _, tool := range listAllTools(t, newFullSurfaceSession(t)) {
		a := tool.Annotations
		if a == nil || a.Title == "" || a.DestructiveHint == nil || a.OpenWorldHint == nil {
			t.Errorf("%s: incomplete annotations: %+v", tool.Name, a)
			continue
		}
		if a.ReadOnlyHint && *a.DestructiveHint {
			t.Errorf("%s is both read-only and destructive", tool.Name)
		}
		schema, _ := json.Marshal(tool.InputSchema)
		gated := strings.Contains(string(schema), `"confirm"`)
		if a.ReadOnlyHint == gated {
			t.Errorf("%s: readOnlyHint=%v but confirm argument present=%v", tool.Name, a.ReadOnlyHint, gated)
		}
		if tool.OutputSchema != nil {
			t.Errorf("%s declares an output schema; results are text (see common.go)", tool.Name)
		}
		if !a.ReadOnlyHint {
			writers[tool.Name] = true
		}
	}
	for _, name := range []string{"apply", "rollback", "manage_addon", "manage_backup", "run", "set_secret"} {
		if !writers[name] {
			t.Errorf("%s must not be annotated read-only", name)
		}
	}
}

// What a client loads before the first call. call_api took about 1 KB of
// it in place of the ~30 tools the rest of the API would need; needs, fix
// and cost took ~1.6 KB, list_previews and branch envs ~0.7 KB, the two
// rehearsal tools ~1.4 KB, environment overrides ~0.3 KB, change_requests
// and trash ~1.2 KB. Past this, fold tools together instead of raising it.
func TestToolDefinitionsStaySmall(t *testing.T) {
	raw, err := json.Marshal(listAllTools(t, newFullSurfaceSession(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d bytes of tool definitions", len(raw))
	if len(raw) > 54_500 {
		t.Errorf("tool definitions are %d bytes; keep them under 54500", len(raw))
	}
}

// A read-only-annotated tool must never send a mutating request; an
// annotated writer must refuse in --read-only mode before sending one.
func TestAnnotationsMatchBehaviour(t *testing.T) {
	args := map[string]any{
		"project": "shop", "service": "api", "addon": "db", "name": "x", "host": "h.example.com", "key": "K", "value": "v",
		"run": "r", "build": "b", "yaml": "project: shop\n", "query": "select 1", "command": []string{"true"}, "repo_url": "https://x/y",
		"subscribe": []string{"db"}, "timeoutSeconds": 1, "mountPath": "/data", "envVars": []map[string]string{{"name": "A", "value": "b"}}, "confirm": true,
	}
	actions := map[string]string{"manage_addon": "add", "manage_cron": "run", "manage_domain": "add", "manage_environment": "create", "manage_backup": "run", "manage_service": "restart", "manage_volume": "add"}
	all := listAllTools(t, newFullSurfaceSession(t))
	for _, readOnly := range []bool{false, true} {
		sess, reqs := fullSession(t, readOnly, reply(`{}`))
		if readOnly {
			// A read-only session isn't offered the writers at all, but
			// call_api, which only GETs there.
			for _, tool := range listAllTools(t, sess) {
				if !tool.Annotations.ReadOnlyHint && tool.Name != "call_api" {
					t.Errorf("%s is listed in read-only mode", tool.Name)
				}
			}
			for _, tool := range all {
				if tool.Annotations.ReadOnlyHint {
					continue
				}
				if res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.Name, Arguments: args}); err == nil && !res.IsError {
					t.Errorf("%s was not refused in read-only mode", tool.Name)
				}
			}
			for _, r := range reqs() {
				if r.Method != http.MethodGet {
					t.Errorf("read-only sent %s %s", r.Method, r.Path)
				}
			}
			continue
		}
		for _, tool := range all {
			if !tool.Annotations.ReadOnlyHint {
				continue
			}
			schema, _ := json.Marshal(tool.InputSchema)
			call := map[string]any{}
			for k, v := range args {
				if strings.Contains(string(schema), `"`+k+`":`) {
					call[k] = v
				}
			}
			if tool.Name == "get_vulnerabilities" {
				delete(call, "addon")
			}
			if a := actions[tool.Name]; a != "" {
				call["action"], call["kind"], call["branch"] = a, "postgres", "main"
				for _, k := range []string{"kind", "branch"} {
					if !strings.Contains(string(schema), `"`+k+`":`) {
						delete(call, k)
					}
				}
			}
			before := len(reqs())
			_, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.Name, Arguments: call})
			if err != nil {
				t.Errorf("%s: %v", tool.Name, err)
				continue
			}
			for _, r := range reqs()[before:] {
				if r.Method != http.MethodGet && !strings.Contains(r.Path, "dryRun=1") && !strings.HasSuffix(r.Path, "/sql/query") {
					t.Errorf("%s (readOnly=%v) sent %s %s", tool.Name, readOnly, r.Method, r.Path)
				}
			}
		}
	}
}

// However much the API answers, a result stays inside the budget, says it
// was cut, and closes its fence.
func TestResultsStayInsideTheBudget(t *testing.T) {
	big := strings.Repeat("x", 3000)
	many := func(n int, item string) string { return "[" + strings.Repeat(item+",", n-1) + item + "]" }
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		out := `{}`
		switch {
		case strings.HasSuffix(p, "/sql/query"):
			out = `{"columns":["a","b"],"rows":` + many(50, `["`+big+`","`+big+`"]`) + `}`
		case strings.HasSuffix(p, "/sql/tables"):
			out = many(5000, `{"schema":"public","name":"table_with_a_long_name"}`)
		case strings.HasSuffix(p, "/logs/search"):
			out = `{"lines":` + many(100, `{"id":7,"ts":"2026-11-30T00:00:00Z","line":"`+big+`"}`) + `}`
		case strings.HasSuffix(p, "/logs"):
			out = `{"env":"production","lines":` + many(2000, `{"pod":"p","line":"`+big[:200]+`"}`) + `}`
		case strings.HasSuffix(p, "/vulns"):
			out = `{"image":{"imageRef":"i","scan":{"status":"succeeded"}},"findings":` + many(400, `{"vulnId":"CVE-1","severity":"HIGH","pkgName":"p","title":"`+big+`"}`) + `}`
		case strings.HasSuffix(p, "/builds"):
			out = many(60, `{"id":"b","status":"failed","errorMessage":"`+big+`"}`)
		case strings.HasSuffix(p, "/env"):
			out = `{"envVars":` + many(500, `{"name":"K","value":"`+big+`"}`) + `}`
		case strings.HasSuffix(p, "/crash"):
			out = `{"crash":{"pod":"p","log":` + many(200, `"`+big+`"`) + `}}`
		case strings.HasSuffix(p, "/events"):
			out = `{"events":` + many(500, `{"type":"Warning","message":"`+big+`"}`) + `}`
		case strings.HasSuffix(p, "/addons"), strings.HasSuffix(p, "/crons"), strings.HasSuffix(p, "/backups"):
			out = many(500, `{"key":"k","metadata":{"name":"shop-x"},"spec":{"service":"shop-api","schedule":"* * * * *","command":["`+big+`"]}}`)
		case p == "/api/projects/shop":
			env := `{"metadata":{"name":"shop-api-staging"},"spec":{"service":"shop-api","kind":"custom"},"status":{"state":"stuck","stateDetail":"` + big + `"}}`
			out = `{"project":{"metadata":{"name":"shop"}},"services":` + many(300, `{"metadata":{"name":"shop-api"},"spec":{"displayName":"`+big+`"}}`) + `,"environments":` + many(300, env) + `}`
		case p == "/api/projects":
			out = many(3000, `{"metadata":{"name":"a-project-name"},"spec":{}}`)
		case strings.Contains(p, "/apply"):
			out = `{"changes":` + many(300, `{"resource":"service:api","fields":[{"field":"env","from":"`+big+`","to":"`+big+`"}]}`) + `}`
		case strings.HasSuffix(p, "/jobs/j"):
			out = `{"name":"j","phase":"Failed","message":"` + strings.Repeat(big, 20) + `"}`
		case strings.Contains(p, "/runs/"):
			out = `{"metadata":{"name":"r","annotations":{"kuso.sislelabs.com/run-message":"` + strings.Repeat(big, 20) + `"}}}`
		case strings.HasSuffix(p, "/runs"):
			out = `{"runs":[{"name":"r","phase":"Failed"}]}`
		}
		_, _ = io.WriteString(w, out)
	})
	svc := map[string]any{"project": "shop", "service": "api"}
	for _, c := range []struct {
		tool string
		args map[string]any
		cut  bool
	}{
		{"sql_query", map[string]any{"project": "shop", "addon": "db", "query": "select 1"}, false},
		{"sql_tables", map[string]any{"project": "shop", "addon": "db"}, true},
		{"logs", svc, false},
		{"logs", map[string]any{"project": "shop", "query": "xxx"}, true},
		{"get_vulnerabilities", svc, true},
		{"list_builds", svc, true},
		{"build_status", svc, false},
		{"diagnose", svc, true},
		{"get_env", svc, true},
		{"describe_project", map[string]any{"project": "shop"}, true},
		{"status", map[string]any{"project": "shop"}, true},
		{"list_projects", nil, true},
		{"plan", map[string]any{"project": "shop", "yaml": "project: shop"}, true},
		{"list_crons", map[string]any{"project": "shop"}, true},
		{"list_backups", map[string]any{"project": "shop", "addon": "db"}, true},
		{"list_backups", map[string]any{"project": "shop", "addon": "db", "job": "j"}, false},
		{"run_status", map[string]any{"project": "shop", "run": "r"}, false},
	} {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil || res.IsError {
			t.Errorf("%s %v: %v %+v", c.tool, c.args, err, res)
			continue
		}
		raw, _ := json.Marshal(res)
		text := ""
		for _, x := range res.Content {
			text += x.(*mcp.TextContent).Text
		}
		if len(raw) > maxResultBytes+4000 {
			t.Errorf("%s: result is %d bytes", c.tool, len(raw))
		}
		if c.cut && !strings.Contains(text, "[truncated") {
			t.Errorf("%s: cut without saying so: …%s", c.tool, text[max(0, len(text)-200):])
		}
		if strings.Count(text, untrustedOpen) != strings.Count(text, untrustedClose) {
			t.Errorf("%s: unbalanced fence", c.tool)
		}
		if res.StructuredContent != nil {
			t.Errorf("%s sends its payload twice", c.tool)
		}
	}
}

// One wide value must not push every other row out of the result.
func TestSQLClipsWideValues(t *testing.T) {
	sess, _ := fullSession(t, true, reply(`{"columns":["a"],"rows":[["`+strings.Repeat("x", 30_000)+`"],["second"]]}`))
	text, isErr, err := callText(t, sess, "sql_query", map[string]any{"project": "shop", "addon": "db", "query": "select 1"})
	if err != nil || isErr || !strings.Contains(text, "second") || !strings.Contains(text, "…[+") {
		t.Errorf("%v %v\n%s", err, isErr, text)
	}
}

func TestCapResultClosesTheFence(t *testing.T) {
	got := capResult(wrapUntrusted(strings.Repeat("é", maxResultBytes)))
	if len(got) > maxResultBytes+300 || strings.Count(got, untrustedClose) != 1 || !strings.Contains(got, "[truncated") {
		t.Errorf("%d bytes, %d close markers", len(got), strings.Count(got, untrustedClose))
	}
	if !strings.HasPrefix(tailOf([]string{"a", "b", "c"}, 4), "b") {
		t.Error("tailLines keeps the newest lines")
	}
}

func tailOf(lines []string, n int) string { s, _ := tailLines(lines, n); return s }

func TestLogSearch(t *testing.T) {
	sess, reqs := fullSession(t, true, reply(`{"lines":[{"id":9,"ts":"t2","service":"shop-api","env":"staging","pod":"p","line":"new"},{"id":8,"ts":"t1","service":"shop-api","line":"old"}],"nextBeforeId":8}`))
	text, isErr, err := callText(t, sess, "logs", map[string]any{"project": "shop", "query": "oops", "since": "1h", "env": "staging", "lines": 2})
	if err != nil || isErr {
		t.Fatal(text, err)
	}
	if got := reqs()[0].Path; got != "/api/projects/shop/logs/search?env=staging&limit=2&q=oops&since=1h" {
		t.Errorf("request = %s", got)
	}
	if strings.Index(text, "old") > strings.Index(text, "new") || !strings.Contains(text, "beforeId=8") {
		t.Errorf("want oldest first and a cursor:\n%s", text)
	}
	if text, isErr, _ := callText(t, sess, "logs", map[string]any{"project": "shop"}); !isErr {
		t.Errorf("a tail needs a service, got %s", text)
	}
}

func TestDiagnose(t *testing.T) {
	sess, _ := fullSession(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/builds"):
			_, _ = io.WriteString(w, `[{"id":"b2","status":"succeeded"},{"id":"b1","status":"failed","failureClass":{"kind":"oom","summary":"ran out of memory","remediation":{"title":"Cap the heap","fix":"ENV NODE_OPTIONS=1"}}}]`)
		case strings.HasSuffix(r.URL.Path, "/crash"):
			_, _ = io.WriteString(w, `{"crash":{"pod":"p1","exitCode":127,"reason":"Error","log":["sh: not found"]},"waiting":{"pod":"p2","container":"app","reason":"ImagePullBackOff","message":"failed to resolve reference r/x:bad"}}`)
		default:
			http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		}
	})
	text, isErr, err := callText(t, sess, "diagnose", map[string]any{"project": "shop", "service": "api"})
	if err != nil || isErr {
		t.Fatal(text, err)
	}
	for _, want := range []string{"build b1", "newest build is b2", "failure class: oom", "NODE_OPTIONS", "code 127", "sh: not found", "ImagePullBackOff", "failed to resolve reference r/x:bad", "events: ", "forbidden"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func TestAddServiceImageAndWorker(t *testing.T) {
	sess, reqs := fullSession(t, false, reply(`{}`))
	call := func(args map[string]any) (string, bool) {
		args["project"], args["name"], args["confirm"] = "shop", "x", true
		text, isErr, err := callText(t, sess, "add_service", args)
		if err != nil {
			t.Fatal(err)
		}
		return text, isErr
	}
	if text, isErr := call(map[string]any{"image": "localhost:5000/acme/app:v1"}); isErr {
		t.Fatal(text)
	}
	body := reqs()[0].Body
	if !strings.Contains(body, `"runtime":"image"`) || !strings.Contains(body, `"repository":"localhost:5000/acme/app"`) || !strings.Contains(body, `"tag":"v1"`) || strings.Contains(body, `"repo"`) {
		t.Errorf("image body = %s", body)
	}
	if text, isErr := call(map[string]any{"runtime": "worker", "fromService": "api", "command": []string{"./w"}}); isErr || !strings.Contains(reqs()[1].Body, `"fromService":"api"`) {
		t.Error(text, reqs()[1].Body)
	}
	if text, isErr := call(map[string]any{"runtime": "worker", "image": "postgres:16-alpine", "command": []string{"sleep", "infinity"}}); isErr ||
		!strings.Contains(reqs()[2].Body, `"repository":"postgres"`) || strings.Contains(reqs()[2].Body, `"fromService"`) {
		t.Error(text, reqs()[2].Body)
	}
	for _, bad := range []map[string]any{{"runtime": "image"}, {"runtime": "worker"}, {"runtime": "worker", "fromService": "api", "image": "x:1"}, {"runtime": "nixpacks", "image": "x:1"}} {
		if text, isErr := call(bad); !isErr {
			t.Errorf("%v: want an error, got %s", bad, text)
		}
	}
}

func TestManageToolsGateAndSend(t *testing.T) {
	sess, reqs := fullSession(t, false, reply(`{"name":"run-1","job":"job-1"}`))
	last := func() string {
		r := reqs()
		if len(r) == 0 {
			return ""
		}
		return r[len(r)-1].Method + " " + r[len(r)-1].Path + " " + r[len(r)-1].Body
	}
	for _, c := range []struct {
		tool string
		args map[string]any
		want string // "" = refused
	}{
		{"manage_cron", map[string]any{"action": "add", "service": "api", "name": "n", "schedule": "@daily", "command": []string{"sh", "-c", "a && b"}}, `POST /api/projects/shop/services/api/crons {"command":["sh","-c","a \u0026\u0026 b"],"name":"n","schedule":"@daily"}`},
		{"manage_cron", map[string]any{"action": "add", "name": "n", "schedule": "@daily", "url": "https://x"}, `POST /api/projects/shop/crons {"kind":"http","name":"n","schedule":"@daily","url":"https://x"}`},
		{"manage_cron", map[string]any{"action": "add", "name": "n", "schedule": "@daily"}, ""},
		{"manage_cron", map[string]any{"action": "add", "service": "api", "name": "n", "schedule": "@daily", "command": []string{"a"}, "url": "https://x"}, ""},
		{"manage_cron", map[string]any{"action": "edit", "name": "n", "suspend": false}, `PATCH /api/projects/shop/crons/n {"suspend":false}`},
		{"manage_cron", map[string]any{"action": "run", "name": "n"}, `POST /api/projects/shop/crons/n/run `},
		{"manage_cron", map[string]any{"action": "run", "service": "web", "env": "staging", "name": "tick"}, `POST /api/projects/shop/services/web-staging/crons/tick/run `},
		{"manage_cron", map[string]any{"action": "run", "service": "web", "env": "production", "name": "tick"}, `POST /api/projects/shop/services/web/crons/tick/run `},
		{"manage_cron", map[string]any{"action": "run", "env": "staging", "name": "tick"}, ""},
		{"manage_cron", map[string]any{"action": "delete", "name": "n"}, ""},
		{"manage_cron", map[string]any{"action": "delete", "name": "n", "confirmName": "n"}, `DELETE /api/projects/shop/crons/n `},
		{"manage_domain", map[string]any{"action": "add", "service": "api", "host": "a.b"}, `POST /api/projects/shop/services/api/domains {"host":"a.b","tls":true}`},
		{"manage_domain", map[string]any{"action": "add", "service": "api", "host": "a.b", "redirectTo": "c.d", "replace": true, "env": "staging"}, `POST /api/projects/shop/services/api/envs/staging/domains {"host":"a.b","redirectTo":"c.d","replace":true}`},
		{"manage_domain", map[string]any{"action": "remove", "service": "api", "host": "a.b", "env": "staging"}, ""},
		{"manage_domain", map[string]any{"action": "nope", "service": "api", "host": "a.b"}, ""},
		{"manage_environment", map[string]any{"action": "maintenance_on", "service": "api", "name": "production", "message": "back soon"}, `PUT /api/projects/shop/services/api/envs/production/maintenance {"enabled":true,"message":"back soon"}`},
		{"manage_environment", map[string]any{"action": "override", "service": "api", "name": "staging", "keep": []string{"sleep"}, "set": map[string]any{"replicaCount": 1}}, `PATCH /api/projects/shop/services/api/envs/staging/overrides {"pin":["sleep"],"set":{"replicaCount":1}}`},
		{"manage_environment", map[string]any{"action": "override", "service": "api", "name": "staging"}, ""},
		{"manage_environment", map[string]any{"action": "protect", "service": "api", "name": "staging"}, `PUT /api/projects/shop/services/api/envs/staging/password {"password":"","username":""}`},
		{"manage_environment", map[string]any{"action": "unprotect", "service": "api", "name": "staging"}, `DELETE /api/projects/shop/services/api/envs/staging/password `},
		{"manage_backup", map[string]any{"action": "pitr_enable", "addon": "db"}, `PUT /api/projects/shop/addons/db/pitr {"enabled":true}`},
		{"manage_backup", map[string]any{"action": "pitr_restore", "addon": "db", "into": "db2"}, ""},
		{"manage_backup", map[string]any{"action": "pitr_restore", "addon": "db", "into": "db2", "to": "2026-11-30T14:32:07Z"}, `POST /api/projects/shop/addons/db/pitr/restore {"into":"db2","targetTime":"2026-11-30T14:32:07Z"}`},
		{"manage_volume", map[string]any{"action": "add", "service": "api", "name": "data"}, ""},
		{"manage_volume", map[string]any{"action": "remove", "service": "api", "name": "data"}, ""},
		{"run", map[string]any{"service": "api", "command": []string{"x"}, "environment": "staging"}, `POST /api/projects/shop/services/api/envs/staging/runs {"command":["x"]}`},
		{"run", map[string]any{"service": "api", "command": []string{"x"}}, `POST /api/projects/shop/services/api/runs {"command":["x"]}`},
		{"manage_domain", map[string]any{"action": "remove", "service": "api", "host": "a.b", "confirmName": "a.b"}, `DELETE /api/projects/shop/services/api/domains/a.b `},
		{"manage_environment", map[string]any{"action": "create", "name": "staging"}, `POST /api/projects/shop/env-groups {"name":"staging"}`},
		{"manage_environment", map[string]any{"action": "create", "name": "staging", "branch": "dev"}, ""},
		{"manage_environment", map[string]any{"action": "delete", "name": "staging"}, ""},
		{"manage_environment", map[string]any{"action": "delete", "name": "staging", "confirmName": "staging", "wholeProject": true}, `DELETE /api/projects/shop/env-groups/staging?confirm=staging `},
		{"manage_environment", map[string]any{"action": "delete", "name": "staging", "wholeProject": true}, ""},
		{"manage_environment", map[string]any{"action": "set_branch", "service": "api", "name": "staging", "branch": "dev"}, `PATCH /api/projects/shop/env-groups/staging/services/api/branch {"branch":"dev"}`},
		{"manage_environment", map[string]any{"action": "set_branch", "name": "staging", "branch": "dev"}, ""},
		{"manage_service", map[string]any{"action": "set", "service": "api", "set": map[string]any{"port": 3000}}, `PATCH /api/projects/shop/services/api {"port":3000}`},
		{"manage_service", map[string]any{"action": "set", "service": "api", "set": map[string]any{"domains": []string{}}}, ""},
		{"manage_service", map[string]any{"action": "set", "service": "api", "set": map[string]any{"Domains": []string{}}}, ""},
		{"manage_service", map[string]any{"action": "set", "service": "api", "set": map[string]any{"porrt": 3000}}, ""},
		{"manage_service", map[string]any{"action": "set", "service": "api"}, ""},
		{"manage_service", map[string]any{"action": "delete", "service": "api"}, ""},
		{"manage_service", map[string]any{"action": "delete", "service": "api", "confirmName": "web"}, ""},
		{"manage_service", map[string]any{"action": "delete", "service": "api", "confirmName": "api", "withEnvironments": true}, `DELETE /api/projects/shop/services/api?withEnvironments=true `},
		{"manage_addon", map[string]any{"action": "add", "name": "db", "kind": "postgres", "variant": "pgvector", "storageSize": "20Gi"}, `POST /api/projects/shop/addons {"ha":false,"kind":"postgres","name":"db","size":"","storageSize":"20Gi","variant":"pgvector","version":""}`},
		{"manage_addon", map[string]any{"action": "update", "name": "db", "size": "medium", "ha": true}, `PATCH /api/projects/shop/addons/db {"ha":true,"size":"medium"}`},
		{"manage_addon", map[string]any{"action": "update", "name": "db"}, ""},
		{"manage_environment", map[string]any{"action": "create", "service": "api", "name": "staging"}, ""},
		{"manage_environment", map[string]any{"action": "create", "service": "api", "name": "staging", "branch": "dev"}, `POST /api/projects/shop/services/api/envs {"branch":"dev","name":"staging","shareAddons":false}`},
		{"manage_environment", map[string]any{"action": "delete", "service": "api", "name": "production", "confirmName": "production"}, ""},
		{"manage_environment", map[string]any{"action": "delete", "service": "api", "name": "staging", "confirmName": "staging"}, `DELETE /api/projects/shop/envs/shop-api-staging `},
		{"manage_backup", map[string]any{"action": "run", "addon": "db"}, `POST /api/projects/shop/addons/db/backups/run `},
		{"manage_backup", map[string]any{"action": "restore", "addon": "db", "key": "k", "into": "db2", "confirmName": "db"}, ""},
		{"manage_backup", map[string]any{"action": "restore", "addon": "db", "key": "k", "into": "db2", "confirmName": "db2"}, `POST /api/projects/shop/addons/db/backups/restore {"confirm":"db2","into":"db2","key":"k","replace":false,"skipSnapshot":false}`},
		{"manage_service", map[string]any{"action": "restart", "service": "api", "env": "staging"}, `POST /api/projects/shop/services/api/restart {"env":"staging"}`},
		{"manage_service", map[string]any{"action": "stop", "service": "api", "env": "staging"}, ""},
		{"manage_service", map[string]any{"action": "scale", "service": "api"}, ""},
		{"deploy_image", map[string]any{"service": "api", "env": "staging"}, ""},
		{"deploy_image", map[string]any{"service": "api", "env": "staging", "tag": "v2", "from": "qa"}, ""},
		{"deploy_image", map[string]any{"service": "api", "env": "staging", "tag": "v2"}, `PUT /api/projects/shop/services/api/envs/staging/image {"tag":"v2"}`},
		{"deploy_image", map[string]any{"service": "api", "env": "production", "from": "staging"}, `POST /api/projects/shop/services/api/promote {"force":false,"from":"staging","to":"production"}`},
		{"manage_file", map[string]any{"action": "set", "service": "api", "path": "/etc/a", "content": "x", "secretKey": "K"}, ""},
		{"manage_addon", map[string]any{"action": "reattach", "name": "db"}, ""},
		{"manage_addon", map[string]any{"action": "reattach", "name": "db", "confirmName": "db"}, `POST /api/projects/shop/addons/db/reattach {"confirm":"db"}`},
		{"manage_service", map[string]any{"action": "scale", "service": "api", "min": 2}, `PATCH /api/projects/shop/services/api {"scale":{"min":2}}`},
		{"manage_service", map[string]any{"action": "scale", "service": "api", "min": 0, "max": 3}, ""},
		{"manage_service", map[string]any{"action": "wake", "service": "api", "env": "staging"}, `POST /api/projects/shop/services/api/wake?env=staging `},
		{"manage_service", map[string]any{"action": "check", "service": "api", "guard": true, "checks": []string{"/checkout=200#Add to cart", "/"}},
			`PATCH /api/projects/shop/services/api {"verify":{"checks":[{"path":"/checkout","status":200,"contains":"Add to cart"},{"path":"/"}],"guard":true}}`},
		{"manage_service", map[string]any{"action": "check", "service": "api"}, ""},
		{"manage_service", map[string]any{"action": "check", "service": "api", "checks": []string{"checkout"}}, ""},
	} {
		c.args["project"] = "shop"
		n := len(reqs())
		if text, isErr, _ := callText(t, sess, c.tool, c.args); !isErr || len(reqs()) != n {
			t.Errorf("%s %v without confirm: not refused: %s", c.tool, c.args, text)
		}
		c.args["confirm"] = true
		text, isErr, err := callText(t, sess, c.tool, c.args)
		if err != nil {
			t.Fatal(err)
		}
		if c.want == "" {
			if !isErr || len(reqs()) != n {
				t.Errorf("%s %v: want a refusal, got %s", c.tool, c.args, text)
			}
			continue
		}
		if isErr || last() != c.want {
			t.Errorf("%s %v:\n got  %s\n want %s\n%s", c.tool, c.args, last(), c.want, text)
		}
	}
}

func TestManageFile(t *testing.T) {
	sess, reqs := fullSession(t, false, reply(`{"files":[{"path":"/etc/a","missing":["qa"]}]}`))
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"action": "set", "path": "/etc/a", "content": "x", "mode": "0644"}, `PUT /api/projects/shop/services/api/files {"content":"x","mode":"0644","path":"/etc/a"}`},
		{map[string]any{"action": "remove", "path": "/etc/a"}, `DELETE /api/projects/shop/services/api/files?path=%2Fetc%2Fa `},
	} {
		n := len(reqs())
		c.args["project"], c.args["service"], c.args["confirm"] = "shop", "api", true
		text, isErr, err := callText(t, sess, "manage_file", c.args)
		if err != nil || isErr || !strings.Contains(text, "not mounted in qa") {
			t.Errorf("%v: %v %s", c.args, err, text)
		}
		if r := reqs()[n]; r.Method+" "+r.Path+" "+r.Body != c.want {
			t.Errorf("%s %s %s, want %s", r.Method, r.Path, r.Body, c.want)
		}
	}
}

// The fields are the server's (server-go/internal/pitr.Window).
func TestListBackupsShowsTheRecoveryWindow(t *testing.T) {
	sess, _ := fullSession(t, true, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pitr") {
			_, _ = io.WriteString(w, `{"enabled":true,"supported":true,"state":"ok","windows":[{"start":"2026-12-01T01:00:00Z","end":"2026-12-01T02:00:00Z"}]}`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	})
	text, _, err := callText(t, sess, "list_backups", map[string]any{"project": "shop", "addon": "db"})
	if err != nil || !strings.Contains(text, "restorable: 2026-12-01T01:00:00Z to 2026-12-01T02:00:00Z") {
		t.Errorf("%v\n%s", err, text)
	}
}

func TestUndoSaysWhatAStartUndoes(t *testing.T) {
	for patch, want := range map[string]string{"false": "every environment STOPS", "true": "every environment STARTS"} {
		sess, _ := fullSession(t, false, reply(`[{"id":"r","createdAt":"2026","snapshot":{"patch":{"stopped":`+patch+`},"before":{"patch":{"stopped":true}}}}]`))
		text, _, err := callText(t, sess, "undo", map[string]any{"project": "shop", "service": "api", "confirm": false})
		if err != nil || !strings.Contains(text, want) {
			t.Errorf("stopped=%s: %v %s", patch, err, text)
		}
	}
}

func TestListCronsShowsRuns(t *testing.T) {
	sess, _ := fullSession(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/runs"):
			_, _ = io.WriteString(w, `{"runs":[{"name":"r2","phase":"Failed","exitCode":7},{"name":"r1","phase":"Succeeded"}]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/r2/logs"):
			_, _ = io.WriteString(w, `{"lines":["boom"]}`)
		default:
			_, _ = io.WriteString(w, `[{"metadata":{"name":"shop-api-nightly"},"spec":{"service":"shop-api","schedule":"@daily","command":["sh","-c",""]}}]`)
		}
	})
	text, _, err := callText(t, sess, "list_crons", map[string]any{"project": "shop", "service": "api", "name": "nightly"})
	if err != nil || !strings.Contains(text, "exit=7") || !strings.Contains(text, "boom") {
		t.Errorf("%v\n%s", err, text)
	}
	text, _, _ = callText(t, sess, "list_crons", map[string]any{"project": "shop"})
	if !strings.Contains(text, "nightly  (service api)") || !strings.Contains(text, `command=["sh","-c",""]`) {
		t.Errorf("list:\n%s", text)
	}
}

func TestStatusNamesEnvsAndAddons(t *testing.T) {
	sess, _ := fullSession(t, true, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/addons") {
			_, _ = io.WriteString(w, `[{"metadata":{"name":"shop-db"},"spec":{"kind":"postgres","version":"16"},"status":{"state":"stuck","stateDetail":"no node has enough memory"}}]`)
			return
		}
		_, _ = fmt.Fprint(w, `{"project":{"metadata":{"name":"shop"}},"environments":[{"metadata":{"name":"shop-api-staging"},"spec":{"service":"shop-api","kind":"custom"},"status":{"state":"live"}}]}`)
	})
	text, _, err := callText(t, sess, "status", map[string]any{"project": "shop"})
	if err != nil || !strings.Contains(text, "api/staging") || !strings.Contains(text, "addon db  postgres 16  state=stuck") || !strings.Contains(text, "no node has enough memory") {
		t.Errorf("%v\n%s", err, text)
	}
}

func TestLogsHeaderNamesTheAskedEnv(t *testing.T) {
	sess, _ := fullSession(t, true, reply(`{"env":"shop-api-staging-production","lines":[{"pod":"p","line":"hi"}]}`))
	text, isErr, _ := callText(t, sess, "logs", map[string]any{"project": "shop", "service": "api", "env": "staging"})
	if isErr || !strings.Contains(text, "(env=staging, 1 lines)") {
		t.Errorf("%v\n%s", isErr, text)
	}
}
