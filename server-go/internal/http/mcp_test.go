package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	httphandlers "kuso/server/internal/http/handlers"
)

type mcpAnswer struct {
	Result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (a mcpAnswer) text() string {
	if a.Error != nil {
		return a.Error.Message
	}
	if len(a.Result.Content) == 0 {
		return ""
	}
	return a.Result.Content[0].Text
}

func mcpPost(h http.Handler, path, tok, body string, mod func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if mod != nil {
		mod(req)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func mcpCall(t *testing.T, h http.Handler, path, tok, tool, args string) mcpAnswer {
	t.Helper()
	w := mcpPost(h, path, tok, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`, nil)
	var a mcpAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != 200 {
		t.Fatalf("%s: %d %s", tool, w.Code, w.Body)
	}
	return a
}

const mcpList = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

func TestMCPAdmission(t *testing.T) {
	g := newEnvScopeRig(t)
	httphandlers.SetRateLimiterDB(nil)
	t.Setenv("KUSO_DOMAIN", "kuso.example.org")
	tok := g.token(t, auth.TokenScope{Access: auth.AccessRead})
	host := func(h string) func(*http.Request) { return func(r *http.Request) { r.Host = h } }
	for _, c := range []struct {
		name, tok string
		mod       func(*http.Request)
		want      int
	}{
		{"no token", "", host("kuso.example.org"), 401},
		{"a session cookie", "", func(r *http.Request) {
			r.Host = "kuso.example.org"
			r.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
		}, 401},
		{"a bad token", "nope", host("kuso.example.org"), 401},
		{"good", tok, host("kuso.example.org"), 200},
		{"port and case", tok, host("Kuso.Example.org:443"), 200},
		{"inside the cluster", tok, host("kuso-server.kuso.svc.cluster.local"), 200},
		{"rebound host", tok, host("evil.example.net"), 403},
		{"look-alike host", tok, host("kuso-server.evil.net"), 403},
		{"own origin", tok, func(r *http.Request) { r.Host = "kuso.example.org"; r.Header.Set("Origin", "https://kuso.example.org") }, 200},
		{"other origin", tok, func(r *http.Request) { r.Host = "kuso.example.org"; r.Header.Set("Origin", "https://evil.example.net") }, 403},
		{"opaque origin", tok, func(r *http.Request) { r.Host = "kuso.example.org"; r.Header.Set("Origin", "null") }, 403},
	} {
		w := mcpPost(g.r, "/mcp", c.tok, mcpList, c.mod)
		if w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.want)
		}
		if c.want == 401 && c.name == "no token" && w.Header().Get("WWW-Authenticate") == "" {
			t.Error("401 without WWW-Authenticate")
		}
	}
	for _, m := range []string{"GET", "DELETE", "PUT"} {
		if w := call(g.r, tok, m, "/mcp", ""); w.Code != http.StatusMethodNotAllowed || strings.Contains(w.Body.String(), "<html") {
			t.Errorf("%s /mcp: %d", m, w.Code)
		}
	}
	if w := mcpPost(g.r, "/mcp", tok, " ["+mcpList+","+mcpList+"]", host("kuso.example.org")); w.Code != 400 {
		t.Errorf("batch: %d %s", w.Code, w.Body)
	}
	t.Setenv("KUSO_MCP_HTTP", "off")
	if w := mcpPost(newEnvScopeRig(t).r, "/mcp", tok, mcpList, nil); w.Code != 404 {
		t.Errorf("switched off: %d", w.Code)
	}
}

// What a tool may change follows the token, and every API call it makes is
// judged by the same scope.
func TestMCPFollowsTheToken(t *testing.T) {
	g := newEnvScopeRig(t)
	httphandlers.SetRateLimiterDB(nil)
	full, _ := g.iss.Sign(auth.Claims{UserID: "root", Permissions: []string{"settings:admin"}})
	fullToken, _ := g.iss.Sign(auth.Claims{UserID: "root", Permissions: []string{"settings:admin"}, Strategy: "token"})
	read := g.token(t, auth.TokenScope{Access: auth.AccessRead})
	deploy := g.token(t, auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}})
	qa := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}})
	for _, c := range []struct {
		name, path, tok string
		readOnly        bool
		// why: the refusal says what makes the token read-only.
		why string
	}{
		{"login", "/mcp", full, true, "a login session only reads"},
		{"full token, no project", "/mcp", fullToken, true, "token create --project"},
		{"read", "/mcp", read, true, "scope is read-only"},
		{"deploy", "/mcp", deploy, false, ""},
		{"environment", "/mcp", qa, false, ""},
		{"deploy, asked for read-only", "/mcp?readonly=1", deploy, true, "?readonly=1"},
	} {
		var list mcpAnswer
		if err := json.Unmarshal(mcpPost(g.r, c.path, c.tok, mcpList, nil).Body.Bytes(), &list); err != nil || (len(list.Result.Tools) < 30) != (c.readOnly || c.name == "deploy") || len(list.Result.Tools) < 15 {
			t.Errorf("%s: %d tools, %v", c.name, len(list.Result.Tools), err)
		}
		a := mcpCall(t, g.r, c.path, c.tok, "build", `{"project":"alpha","service":"web","confirm":true}`)
		if got := c.why != "" && strings.Contains(a.text(), c.why); got != c.readOnly || !a.Result.IsError {
			t.Errorf("%s: build: %+v", c.name, a)
		}
	}
	for _, c := range []struct{ name, tok, tool, args, want string }{
		{"another project", deploy, "describe_project", `{"project":"beta"}`, `this needs a token that includes project`},
		{"beyond deploy", deploy, "set_secret", `{"project":"alpha","service":"web","key":"A","value":"b","confirm":true}`, "this needs full access"},
		{"production", qa, "build", `{"project":"alpha","service":"web","env":"production","confirm":true}`, "API token's scope"},
		{"production rows", qa, "logs", `{"project":"alpha","service":"web","query":"error","env":"production"}`, "API token's scope"},
		{"production's database", qa, "sql_query", `{"project":"alpha","addon":"db","query":"SELECT 1"}`, "API token's scope"},
		{"exec into production", qa, "exec", `{"project":"alpha","service":"web","command":["ls"],"confirm":true}`, "API token's scope"},
	} {
		if a := mcpCall(t, g.r, "/mcp", c.tok, c.tool, c.args); !a.Result.IsError || !strings.Contains(a.text(), c.want) {
			t.Errorf("%s: %q, want %q", c.name, a.text(), c.want)
		}
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("refused calls changed the cluster: %v", wr)
	}
}

// The inner request is the caller's own: its address, not the server's, and
// nothing of the MCP request's route.
func TestMCPInnerRequest(t *testing.T) {
	var got *http.Request
	from := httptest.NewRequest("POST", "http://kuso.example.org/mcp", nil)
	from.RemoteAddr = "10.1.2.3:999"
	from.Header.Set("X-Forwarded-For", "203.0.113.9")
	from.Header.Set("Cookie", "kuso.JWT_TOKEN=x")
	tr := &apiTransport{from: from, api: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		switch r.URL.Path {
		case "/api/abort":
			panic(http.ErrAbortHandler)
		case "/api/huge":
			for range 20 {
				_, _ = w.Write(make([]byte, 1<<20))
			}
		}
		w.WriteHeader(204)
	})}
	do := func(path string) (*http.Response, error) {
		ctx := context.WithValue(t.Context(), mcpCtxProbe{}, "outer")
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://kuso-server"+path, nil)
		return tr.RoundTrip(req)
	}
	resp, err := do("/api/x?a=1")
	if err != nil || resp.StatusCode != 204 {
		t.Fatal(resp, err)
	}
	if got.RemoteAddr != from.RemoteAddr || got.Header.Get("X-Forwarded-For") != "203.0.113.9" || got.Header.Get("Cookie") != "" ||
		got.RequestURI != "/api/x?a=1" || got.Context().Value(mcpCtxProbe{}) != nil {
		t.Errorf("inner request: %+v", got)
	}
	for _, path := range []string{"/api/abort", "/api/huge", "/mcp", "/metrics", "/ws/x"} {
		if _, err := do(path); err == nil {
			t.Errorf("%s answered", path)
		}
	}
}

type mcpCtxProbe struct{}
