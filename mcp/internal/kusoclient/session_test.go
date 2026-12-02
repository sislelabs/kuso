package kusoclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sislelabs/kuso/mcp/internal/config"
)

// Every API call of a run carries the run's agent session.
func TestRequestsCarryTheSession(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-Kuso-Session"))
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	c := New(&config.Config{URL: srv.URL, Token: "tok", Session: "claude-code:abc"})
	if err := c.GetJSON(context.Background(), "/api/x", nil); err != nil {
		t.Fatal(err)
	}
	if err := c.PostJSON(context.Background(), "/api/y", map[string]string{}, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "claude-code:abc,claude-code:abc" {
		t.Fatalf("sessions sent = %v", got)
	}
	t.Setenv("KUSO_SESSION", "")
	if s := config.SessionFromEnv(); !strings.HasPrefix(s, "mcp:") || len(s) != len("mcp:")+12 {
		t.Fatalf("fresh session = %q", s)
	}
	t.Setenv("KUSO_SESSION", "cursor:x")
	if s := config.SessionFromEnv(); s != "cursor:x" {
		t.Fatalf("env session = %q", s)
	}
}
