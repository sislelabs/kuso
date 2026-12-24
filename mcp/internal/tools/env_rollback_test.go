package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sislelabs/kuso/mcp/internal/config"
	"github.com/sislelabs/kuso/mcp/internal/kusoclient"
)

type recordedReq struct {
	Method, Path, Body string
}

// newRecordingSession wires the real tools to an httptest server that
// records every request and answers with handler.
func newRecordingSession(t *testing.T, handler func(r *http.Request) (int, string)) (*mcp.ClientSession, func() []recordedReq) {
	t.Helper()
	var mu sync.Mutex
	var reqs []recordedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, recordedReq{r.Method, r.URL.Path, string(b)})
		mu.Unlock()
		code, body := handler(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)

	client := kusoclient.New(&config.Config{URL: srv.URL, Token: "test"})
	server := mcp.NewServer(&mcp.Implementation{Name: "kuso-mcp-test", Version: "test"}, nil)
	registerSetEnv(server, client)
	registerGetEnv(server, client)
	registerRollback(server, client)
	registerSubscribeAddon(server, client)
	registerLogs(server, client)
	registerBuild(server, client)
	registerDB(server, client)
	registerStatus(server, client)
	registerVulns(server, client)
	registerPlan(server, client)
	registerApply(server, client)
	registerAddService(server, client)
	registerRun(server, client)
	registerDiagnose(server, client)
	serverT, clientT := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, serverT, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "test"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess, func() []recordedReq {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedReq(nil), reqs...)
	}
}

// set_env must touch only the keys it names. The old whole-list POST to
// /env wiped every omitted key, including addon secretKeyRef entries the
// tool couldn't even represent. Service-level writes go in one /changes
// batch so the pods roll once, not once per key.
func TestSetEnv_PerKeyNeverReplacesWholeList(t *testing.T) {
	sess, reqs := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `{"results":[{"kind":"env-set","name":"LOG_LEVEL","ok":true},{"kind":"env-unset","name":"OLD_FLAG","ok":true}],"rolledOut":true}`
	})
	text, isErr, err := callText(t, sess, "set_env", map[string]any{
		"project": "shop", "service": "api", "confirm": true,
		"envVars": []map[string]string{{"name": "LOG_LEVEL", "value": "debug"}},
		"unset":   []string{"OLD_FLAG"},
	})
	if err != nil || isErr {
		t.Fatalf("set_env failed: err=%v text=%s", err, text)
	}
	got := reqs()
	if len(got) != 1 || got[0].Method != http.MethodPost || got[0].Path != "/api/projects/shop/services/api/changes" {
		t.Fatalf("want one /changes batch, got %+v", got)
	}
	var body struct {
		EnvSet   []map[string]string `json:"envSet"`
		EnvUnset []string            `json:"envUnset"`
	}
	if err := json.Unmarshal([]byte(got[0].Body), &body); err != nil {
		t.Fatalf("bad body %q: %v", got[0].Body, err)
	}
	if len(body.EnvSet) != 1 || body.EnvSet[0]["name"] != "LOG_LEVEL" || body.EnvSet[0]["value"] != "debug" ||
		len(body.EnvUnset) != 1 || body.EnvUnset[0] != "OLD_FLAG" {
		t.Fatalf("batch must carry only the named keys, got %q", got[0].Body)
	}
	if !strings.Contains(text, "set 1 and removed 1") {
		t.Fatalf("summary %q", text)
	}
}

func TestSetEnv_CountsOnlyWhatWasRemoved(t *testing.T) {
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `{"results":[{"kind":"env-unset","name":"NOPE","ok":true,"notFound":true}]}`
	})
	text, _, err := callText(t, sess, "set_env", map[string]any{"project": "shop", "service": "api", "confirm": true, "unset": []string{"NOPE"}})
	if err != nil || !strings.Contains(text, "removed 0") || !strings.Contains(text, "nothing to remove: NOPE") {
		t.Fatalf("%v: %q", err, text)
	}
}

// The server refuses a value that replaces a key from env share unless
// forced; set_env passes force through and omits it otherwise.
func TestSetEnv_ForcePassesThrough(t *testing.T) {
	sess, reqs := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `{"results":[{"kind":"env-set","name":"JWT","ok":true}],"rolledOut":true}`
	})
	for _, force := range []bool{false, true} {
		if _, isErr, err := callText(t, sess, "set_env", map[string]any{"project": "shop", "service": "api", "confirm": true, "force": force,
			"envVars": []map[string]string{{"name": "JWT", "value": "x"}}}); err != nil || isErr {
			t.Fatal(err)
		}
		got := reqs()
		if body := got[len(got)-1].Body; strings.Contains(body, `"force":true`) != force {
			t.Errorf("force=%v sent %s", force, body)
		}
	}
}

// A failed item in the batch must not read as success.
func TestSetEnv_BatchItemFailureIsError(t *testing.T) {
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `{"results":[{"kind":"env-set","name":"BASH_ENV","ok":false,"error":"forbidden"}]}`
	})
	text, isErr, _ := callText(t, sess, "set_env", map[string]any{
		"project": "shop", "service": "api", "confirm": true,
		"envVars": []map[string]string{{"name": "BASH_ENV", "value": "x"}},
	})
	if !isErr || !strings.Contains(text, "forbidden") {
		t.Fatalf("want an error result naming the failure, got isErr=%v text=%s", isErr, text)
	}
}

// get_env reads one env's overrides with env=staging; set_env without an
// env scope wrote service-level vars that hit production too.
func TestSetEnv_EnvScopeUsesOverrideRoutes(t *testing.T) {
	sess, reqs := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusNoContent, ""
	})
	text, isErr, err := callText(t, sess, "set_env", map[string]any{
		"project": "shop", "service": "api", "confirm": true, "env": "staging",
		"envVars": []map[string]string{{"name": "LOG_LEVEL", "value": "debug"}},
		"unset":   []string{"OLD_FLAG"},
	})
	if err != nil || isErr {
		t.Fatalf("set_env failed: err=%v text=%s", err, text)
	}
	got := reqs()
	if len(got) != 2 ||
		got[0].Method != http.MethodPut || got[0].Path != "/api/projects/shop/services/api/envs/staging/env-vars/LOG_LEVEL" ||
		got[1].Method != http.MethodDelete || got[1].Path != "/api/projects/shop/services/api/envs/staging/env-vars/OLD_FLAG" {
		t.Fatalf("want env-scoped PUT + DELETE, got %+v", got)
	}
}

// subscribe_addon is a read-modify-write of the whole list: the PUT must keep
// existing subscriptions, add the new one, and drop the unsubscribed one.
func TestSubscribeAddon_MergesIntoCurrentList(t *testing.T) {
	sess, reqs := newRecordingSession(t, func(r *http.Request) (int, string) {
		if r.Method == http.MethodGet {
			return http.StatusOK, `{"subscribed":["cache","queue"],"available":["cache","queue","db"]}`
		}
		return http.StatusOK, "{}"
	})
	text, isErr, err := callText(t, sess, "subscribe_addon", map[string]any{
		"project": "shop", "service": "api", "confirm": true,
		"subscribe": []string{"db"}, "unsubscribe": []string{"queue"},
	})
	if err != nil || isErr {
		t.Fatalf("subscribe_addon failed: err=%v text=%s", err, text)
	}
	got := reqs()
	if len(got) != 2 || got[1].Method != http.MethodPut || got[1].Path != "/api/projects/shop/services/api/subscribed-addons" {
		t.Fatalf("want GET then PUT subscribed-addons, got %+v", got)
	}
	var body struct {
		Addons   []string `json:"addons"`
		Expected []string `json:"expected"`
	}
	if err := json.Unmarshal([]byte(got[1].Body), &body); err != nil {
		t.Fatalf("bad PUT body %q: %v", got[1].Body, err)
	}
	if strings.Join(body.Addons, ",") != "cache,db" {
		t.Fatalf("want addons [cache db], got %v", body.Addons)
	}
	// Without expected the PUT is a blind overwrite of a concurrent change.
	if strings.Join(body.Expected, ",") != "cache,queue" {
		t.Fatalf("want expected [cache queue] (the list read), got %q", got[1].Body)
	}

	text, isErr, _ = callText(t, sess, "subscribe_addon", map[string]any{
		"project": "shop", "service": "api", "confirm": true, "subscribe": []string{"typo"},
	})
	if !isErr || !strings.Contains(text, "not in project") {
		t.Fatalf("unknown addon should be refused, got isErr=%v text=%s", isErr, text)
	}
}

// A crash-looping env reads phase=deploying replicas=0/1 forever; only the
// server's state/stateDetail say it's crashing.
func TestStatus_SurfacesStateAndDetail(t *testing.T) {
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `{"project":{"metadata":{"name":"shop"}},"environments":[{"spec":{"service":"shop-api","kind":"production"},` +
			`"status":{"phase":"deploying","replicas":{"ready":0,"desired":1},"state":"crashlooping","stateDetail":"container \"api\" in CrashLoopBackOff (7 restarts)"}}]}`
	})
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{"project": "shop"}})
	if err != nil || res.IsError {
		t.Fatalf("status failed: err=%v res=%+v", err, res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "state=crashlooping") || !strings.Contains(text, "CrashLoopBackOff (7 restarts)") {
		t.Fatalf("status text lost state/stateDetail:\n%s", text)
	}
}

// The rollback endpoint returns the re-pointed KusoEnvironment CR, not a
// build summary; decoding it as a build left the output empty.
func TestRollback_DecodesEnvironmentResponse(t *testing.T) {
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `{"metadata":{"name":"shop-api-production"},"spec":{"image":{"repository":"registry/shop-api","tag":"abc123"}}}`
	})
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "rollback", Arguments: map[string]any{
		"project": "shop", "service": "api", "build": "shop-api-1", "confirm": true,
	}})
	if err != nil || res.IsError {
		t.Fatalf("rollback failed: err=%v res=%+v", err, res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "abc123") || !strings.Contains(text, "shop-api-production") {
		t.Fatalf("rollback output lost the env/image: %s", text)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if !strings.Contains(string(raw), `"imageTag":"abc123"`) {
		t.Fatalf("structured output missing imageTag: %s", raw)
	}
}

// A cross-branch rollback got a 400 the agent couldn't get past: the
// tool had no force arg.
func TestRollback_ForwardsForce(t *testing.T) {
	var gotQuery string
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		gotQuery = r.URL.RawQuery
		return http.StatusOK, `{"metadata":{"name":"shop-api-staging"}}`
	})
	_, isErr, err := callText(t, sess, "rollback", map[string]any{
		"project": "shop", "service": "api", "build": "b1", "env": "staging", "force": true, "confirm": true,
	})
	if err != nil || isErr {
		t.Fatalf("rollback failed: err=%v", err)
	}
	if gotQuery != "env=staging&force=true" {
		t.Fatalf("query %q", gotQuery)
	}
}

// list_builds used to cut the server's list to `limit` without saying so,
// so an agent hunting for a rollback target couldn't tell older ones existed.
func TestListBuilds_SaysWhenOlderBuildsExist(t *testing.T) {
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `[{"id":"b3","status":"succeeded"},{"id":"b2","status":"succeeded"},{"id":"b1","status":"failed"}]`
	})
	text, isErr, err := callText(t, sess, "list_builds", map[string]any{"project": "shop", "service": "api", "limit": 2})
	if err != nil || isErr {
		t.Fatalf("list_builds failed: err=%v text=%s", err, text)
	}
	if !strings.Contains(text, "older builds exist") {
		t.Fatalf("want an older-builds note, got:\n%s", text)
	}
	text, _, _ = callText(t, sess, "list_builds", map[string]any{"project": "shop", "service": "api", "limit": 5})
	if strings.Contains(text, "older builds exist") {
		t.Fatalf("no note expected when everything fits, got:\n%s", text)
	}
}

// NULL and ” both rendered as an empty cell.
func TestSQLQuery_RendersNull(t *testing.T) {
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `{"columns":["a","b"],"rows":[["","x"]],"nulls":[[true,false]]}`
	})
	text, isErr, err := callText(t, sess, "sql_query", map[string]any{"project": "p", "addon": "db", "query": "select 1"})
	if err != nil || isErr {
		t.Fatalf("sql_query failed: err=%v text=%s", err, text)
	}
	if !strings.Contains(text, "NULL | x") {
		t.Fatalf("text %s", text)
	}
}

// An env group's copy of web runs as service web-staging with a production
// env CR; status must call it staging of web, not a second production.
func TestStatus_LabelsEnvGroupCopyByGroup(t *testing.T) {
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		if strings.HasSuffix(r.URL.Path, "/addons") {
			return http.StatusOK, `[]`
		}
		return http.StatusOK, `{"project":{"metadata":{"name":"shop"}},"environments":[` +
			`{"metadata":{"name":"shop-web-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"shop-web","kind":"production"},"status":{"phase":"active"}},` +
			`{"metadata":{"name":"shop-web-staging-production","labels":{"kuso.sislelabs.com/env":"staging"},"annotations":{"kuso.sislelabs.com/env-group-source-service":"shop-web"}},"spec":{"service":"shop-web-staging","kind":"production"},"status":{"phase":"active"}}]}`
	})
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "status", Arguments: map[string]any{"project": "shop"}})
	if err != nil || res.IsError {
		t.Fatalf("status failed: err=%v res=%+v", err, res)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "web/staging") || strings.Contains(text, "web-staging/") || strings.Count(text, "/production") != 1 {
		t.Fatalf("status mislabels the staging copy:\n%s", text)
	}
}

// An env that runs as its own copy of the service lists everything it runs
// with; the header must not claim these are only its overrides.
func TestGetEnv_EnvGroupCopy(t *testing.T) {
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `{"envService":"web-staging","envVars":[{"name":"APP_MODE","value":"copy"},{"name":"FEATURE_X","value":"on","envOnly":true}]}`
	})
	text, isErr, err := callText(t, sess, "get_env", map[string]any{"project": "shop", "service": "web", "env": "staging"})
	if err != nil || isErr {
		t.Fatalf("get_env failed: err=%v text=%s", err, text)
	}
	if !strings.Contains(text, "runs as service web-staging") || strings.Contains(text, "APP_MODE=copy  (env only)") ||
		!strings.Contains(text, "FEATURE_X=on  (env only)") || strings.Contains(text, "it also gets the service-level vars") {
		t.Fatalf("got:\n%s", text)
	}
}

// A masked secret must not read as empty, and a value set as plain says
// plain, as kuso env list does.
func TestGetEnv_MaskedSecretAndPlain(t *testing.T) {
	sess, _ := newRecordingSession(t, func(r *http.Request) (int, string) {
		return http.StatusOK, `{"masked":true,"envVars":[{"name":"JWT_SECRET","source":"managed-secret"},{"name":"LOG_LEVEL","value":"debug","source":"managed-secret","plain":true}]}`
	})
	text, isErr, err := callText(t, sess, "get_env", map[string]any{"project": "shop", "service": "web"})
	if err != nil || isErr {
		t.Fatalf("get_env failed: err=%v text=%s", err, text)
	}
	if !strings.Contains(text, "JWT_SECRET  <secret, masked>") || !strings.Contains(text, "LOG_LEVEL=debug  (plain)") {
		t.Fatalf("got:\n%s", text)
	}
}
