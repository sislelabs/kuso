package embed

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

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A real MCP client against the embedded handler: the API is only reached
// through the caller's transport, with the caller's token.
func TestEmbeddedSession(t *testing.T) {
	var mu sync.Mutex
	var api []string
	var calls []Call
	h := Handler("v1", "https://k.example", func(r *http.Request) *Caller {
		tok := r.Header.Get("X-Token")
		if tok == "" {
			return nil
		}
		return &Caller{Token: tok, ReadOnly: tok == "ro", OnCall: func(c Call) { mu.Lock(); calls = append(calls, c); mu.Unlock() },
			Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
				mu.Lock()
				api = append(api, req.Header.Get("Authorization")+" "+req.Method+" "+req.URL.Path)
				mu.Unlock()
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`[]`)), Request: req}, nil
			})}
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	connect := func(tok string) (*mcp.ClientSession, error) {
		tr := &mcp.StreamableClientTransport{Endpoint: srv.URL, DisableStandaloneSSE: true, HTTPClient: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.Header.Set("X-Token", tok)
			return http.DefaultTransport.RoundTrip(r)
		})}}
		return mcp.NewClient(&mcp.Implementation{Name: "t", Version: "t"}, nil).Connect(context.Background(), tr, nil)
	}
	if _, err := connect(""); err == nil {
		t.Error("a refused caller got a session")
	}
	for _, tok := range []string{"rw", "ro"} {
		s, err := connect(tok)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_projects"}); err != nil {
			t.Error(err)
		}
		if _, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "manage_service", Arguments: map[string]any{"project": "p", "service": "s", "action": "restart", "confirm": true}}); err != nil {
			t.Error(err)
		}
		if _, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "manage_service", Arguments: map[string]any{"project": "p", "service": "s", "action": "restart"}}); err != nil {
			t.Error(err)
		}
		_ = s.Close()
	}
	got := strings.Join(api, "\n")
	if strings.Count(got, "Bearer rw GET /api/projects") != 1 || strings.Count(got, "Bearer ro GET /api/projects") != 1 ||
		!strings.Contains(got, "Bearer rw POST") || strings.Contains(got, "Bearer ro POST") {
		t.Errorf("API requests:\n%s", got)
	}
	for i, want := range []Call{{}, {Writes: true}, {Writes: true, Failed: true, Code: "confirm_required"},
		{}, {Writes: true, Failed: true, Code: "read_only"}, {Writes: true, Failed: true, Code: "read_only"}} {
		if len(calls) != 6 || calls[i].Writes != want.Writes || calls[i].Failed != want.Failed || calls[i].Code != want.Code {
			t.Fatalf("call %d: %+v", i, calls)
		}
	}
	if n := len(readers()); n < 15 {
		t.Errorf("%d read-only tools found", n)
	}
}

// call_api is audited as a write only when it can write.
func TestCallAPIWrites(t *testing.T) {
	for args, want := range map[string]bool{`{"method":"GET"}`: false, `{"method":"get"}`: false, `{"method":"POST"}`: true, `{}`: true, `nope`: true} {
		if got := writes("call_api", []byte(args)); got != want {
			t.Errorf("%s: writes=%v", args, got)
		}
	}
	if writes("list_projects", nil) || !writes("manage_service", nil) {
		t.Error("annotated tools")
	}
}
