package http

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kuso/server/internal/actor"
	"kuso/server/internal/auth"
)

// Every API call a hosted tool makes carries an agent session: the
// client's own when it sends a valid one, else one per token and day.
func TestMCPSession(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	claims := &auth.Claims{}
	claims.ID = "abcdef0123456789"
	r := httptest.NewRequest("POST", "/mcp", nil)
	if got := mcpSession(r, claims, now); got != "mcp:20261202-abcdef012345" {
		t.Errorf("derived session = %q", got)
	}
	r.Header.Set(actor.SessionHeader, "claude-code:s1")
	if got := mcpSession(r, claims, now); got != "claude-code:s1" {
		t.Errorf("client session = %q", got)
	}
	r.Header.Set(actor.SessionHeader, "Not Valid")
	if got := mcpSession(r, claims, now); got != "mcp:20261202-abcdef012345" {
		t.Errorf("invalid client session kept: %q", got)
	}
	var sent string
	tr := &apiTransport{from: r, session: "claude-code:s1", api: http.HandlerFunc(func(w http.ResponseWriter, in *http.Request) {
		sent = in.Header.Get(actor.SessionHeader)
	})}
	req, _ := http.NewRequest("GET", "http://kuso-server/api/x", nil)
	if _, err := tr.RoundTrip(req); err != nil || sent != "claude-code:s1" {
		t.Errorf("inner request session = %q (%v)", sent, err)
	}
}
