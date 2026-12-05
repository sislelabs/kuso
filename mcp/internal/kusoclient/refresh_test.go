package kusoclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sislelabs/kuso/mcp/internal/config"
)

// kuso mcp --agent started this process with a token another process has
// since renewed; the server now refuses it.
func TestRetryAfter401PicksUpRenewedAgentToken(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization")+" "+string(body))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer renewed" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	home := t.TempDir()
	t.Setenv("HOME", home)
	writeAgent := func(token string) {
		dir := filepath.Join(home, ".kuso", "agents")
		_ = os.MkdirAll(dir, 0o700)
		rec, _ := json.Marshal(map[string]string{"name": "claude-code-shop", "url": srv.URL, "token": token})
		if err := os.WriteFile(filepath.Join(dir, "claude-code-shop.json"), rec, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("KUSO_URL", srv.URL)
	t.Setenv("KUSO_TOKEN", "started-with")
	t.Setenv("KUSO_AGENT", "claude-code-shop")
	cfg, err := config.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	c := New(cfg)

	writeAgent("started-with")
	var apiErr *APIError
	if err := c.PostJSON(context.Background(), "/api/x", map[string]int{"n": 1}, nil); !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("token not renewed yet: %v, want the 401", err)
	}

	writeAgent("renewed")
	seen = nil
	var out map[string]int
	if err := c.PostJSON(context.Background(), "/api/x", map[string]int{"n": 2}, &out); err != nil || out["n"] != 2 {
		t.Fatalf("after renewal: %v %v, want the retried call to land with its body", err, out)
	}
	if err := c.GetJSON(context.Background(), "/api/y", nil); err != nil {
		t.Fatal(err)
	}
	want := []string{`Bearer started-with {"n":2}`, `Bearer renewed {"n":2}`, `Bearer renewed `}
	if len(seen) != len(want) {
		t.Fatalf("requests %q, want %q", seen, want)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Errorf("request %d = %q, want %q", i, seen[i], want[i])
		}
	}
}

// An agent can't log in: a refused agent token names the command a person
// runs to mint it a new one, with the agent's scope.
func TestRevokedAgentTokenNamesSetupAgent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ok" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized: token is no longer accepted"}`))
	}))
	t.Cleanup(srv.Close)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".kuso", "agents")
	_ = os.MkdirAll(dir, 0o700)
	rec, _ := json.Marshal(map[string]any{"url": srv.URL, "token": "t", "client": "claude-code", "project": "shop", "environments": []string{"staging"}, "access": "deploy"})
	if err := os.WriteFile(filepath.Join(dir, "claude-code-shop.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUSO_URL", srv.URL)
	t.Setenv("KUSO_TOKEN", "t")
	t.Setenv("KUSO_AGENT", "claude-code-shop")
	cfg, err := config.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	c := New(cfg)
	err = c.GetJSON(context.Background(), "/api/x", nil)
	want := "`kuso setup agent --project shop --client claude-code --env staging --access deploy`"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("401 as the agent: %v, want %s", err, want)
	}
	if err := c.GetJSON(context.Background(), "/api/ok", nil); err == nil || strings.Contains(err.Error(), "setup agent") {
		t.Errorf("404 carries the re-mint hint: %v", err)
	}
}
