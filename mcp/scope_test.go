package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sislelabs/kuso/mcp/internal/config"
)

// stdio kuso-mcp listed all 39 tools to a read or deploy token; the server's
// /mcp lists what the token may use. It now asks the server the same.
func TestApplyTokenScope(t *testing.T) {
	for body, want := range map[string]config.Config{
		`{"scope":{"access":"read"}}`:   {ReadOnly: true, ReadOnlyReason: "this API token's scope is read-only"},
		`{"scope":{"access":"deploy"}}`: {DeployOnly: true},
		`{"scope":{"access":"full"}}`:   {},
		`{"username":"me"}`:             {},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/auth/session" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(body))
		}))
		cfg := &config.Config{URL: srv.URL, Token: "t"}
		applyTokenScope(context.Background(), cfg)
		srv.Close()
		if cfg.ReadOnly != want.ReadOnly || cfg.ReadOnlyReason != want.ReadOnlyReason || cfg.DeployOnly != want.DeployOnly {
			t.Errorf("%s: got %+v", body, cfg)
		}
	}
}
