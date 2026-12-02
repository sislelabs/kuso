package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/serverstate"
)

// r5 M3: the revocation check fails closed when the database is down. The
// request is still refused, but as the outage, not a 401 that logs the UI out.
func TestMiddleware_RevocationOutageIs503(t *testing.T) {
	t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
	iss, _ := NewIssuer("s", time.Hour)
	iss.SetRevocationChecker(func(context.Context, string, string, time.Time) bool { return true })
	tok, _ := iss.Sign(Claims{UserID: "u1", Username: "u1", Role: "admin"})
	h := iss.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	do := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/projects", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}
	if rr := do(); rr.Code != http.StatusUnauthorized {
		t.Fatalf("database up: %d, want 401", rr.Code)
	}
	serverstate.SetDBUnavailable(true)
	rr := do()
	if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), `"db_unavailable"`) {
		t.Fatalf("database down: %d %s", rr.Code, rr.Body.String())
	}
}
