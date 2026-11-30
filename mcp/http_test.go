package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerTransport string

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// fakeKuso accepts the tokens alice and bob and records who asked for what.
func fakeKuso(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token != "alice" && token != "bob" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/api/auth/session" {
			mu.Lock()
			seen = append(seen, token+" "+r.Method+" "+r.URL.Path)
			mu.Unlock()
		}
		_, _ = io.WriteString(w, map[bool]string{true: `[{"metadata":{"name":"` + token + `-project"}}]`, false: `{}`}[r.URL.Path == "/api/projects"])
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), seen...) }
}

func connectHTTP(t *testing.T, url, token string) (*mcp.ClientSession, error) {
	t.Helper()
	tr := &mcp.StreamableClientTransport{Endpoint: url + "/mcp", HTTPClient: &http.Client{Transport: bearerTransport(token)}, DisableStandaloneSSE: true}
	return mcp.NewClient(&mcp.Implementation{Name: "t", Version: "t"}, nil).Connect(context.Background(), tr, nil)
}

func callHTTP(t *testing.T, s *mcp.ClientSession, tool string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

// Over HTTP every call uses the caller's own kuso token, also when two
// callers talk to one process.
func TestHTTPUsesTheCallersToken(t *testing.T) {
	t.Setenv("KUSO_TOKEN", "process-token")
	kuso, seen := fakeKuso(t)
	srv := httptest.NewServer(httpHandler(kuso.URL, false))
	t.Cleanup(srv.Close)

	alice, err := connectHTTP(t, srv.URL, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := connectHTTP(t, srv.URL, "bob")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if text, _ := callHTTP(t, alice, "list_projects", nil); !strings.Contains(text, "alice-project") {
			t.Errorf("alice got %s", text)
		}
		if text, _ := callHTTP(t, bob, "list_projects", nil); !strings.Contains(text, "bob-project") {
			t.Errorf("bob got %s", text)
		}
	}
	if tools, err := alice.ListTools(context.Background(), nil); err != nil || len(tools.Tools) < 24 {
		t.Errorf("list tools: %v", err)
	}
	if got := strings.Join(seen(), "\n"); strings.Contains(got, "process-token") || strings.Count(got, "alice GET /api/projects") != 2 {
		t.Errorf("requests:\n%s", got)
	}
}

func TestHTTPRefusesBadTokens(t *testing.T) {
	kuso, _ := fakeKuso(t)
	srv := httptest.NewServer(httpHandler(kuso.URL, false))
	t.Cleanup(srv.Close)
	if _, err := connectHTTP(t, srv.URL, "mallory"); err == nil {
		t.Error("an invalid token must not get a session")
	}
	for _, header := range []string{"", "Basic YWxpY2U6eA==", "Bearer ", "alice", "Bearer mallory"} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") == "" {
			t.Errorf("Authorization %q: status %d", header, resp.StatusCode)
		}
	}
	kuso.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("kuso down: status %d, want 502", resp.StatusCode)
	}
}

func TestHTTPReadOnly(t *testing.T) {
	kuso, seen := fakeKuso(t)
	srv := httptest.NewServer(httpHandler(kuso.URL, true))
	t.Cleanup(srv.Close)
	s, err := connectHTTP(t, srv.URL, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if text, isErr := callHTTP(t, s, "bootstrap_project", map[string]any{"name": "x", "repo_url": "https://x/y", "confirm": true}); !isErr {
		t.Errorf("read-only server created a project: %s", text)
	}
	if len(seen()) != 0 {
		t.Errorf("requests reached kuso: %v", seen())
	}
}
