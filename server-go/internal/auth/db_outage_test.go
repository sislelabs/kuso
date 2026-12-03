package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/serverstate"
)

// r6 M2: a permission or tenancy lookup that fails during the outage is the
// outage, not "you lack access": the answer is the typed 503, never a 403.
func TestMiddleware_PermissionLookupOutageIs503(t *testing.T) {
	t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
	for name, set := range map[string]func(*Issuer){
		"permissions": func(i *Issuer) {
			i.SetPermissionResolver(func(context.Context, *Claims) ([]string, bool) { return nil, false })
		},
		"tenancy": func(i *Issuer) {
			i.SetTenancyResolver(func(context.Context, string) (db.GroupTenancy, error) {
				return db.GroupTenancy{}, errors.New("dial tcp: i/o timeout")
			})
		},
	} {
		iss, _ := NewIssuer("s", time.Hour)
		set(iss)
		tok, _ := iss.Sign(Claims{UserID: "u1", Username: "u1", Role: "admin"})
		h := iss.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "forbidden", http.StatusForbidden)
		}))
		serverstate.SetDBUnavailable(true)
		req := httptest.NewRequest(http.MethodGet, "/api/projects", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), `"db_unavailable"`) {
			t.Errorf("%s lookup failed: %d %s", name, rr.Code, rr.Body.String())
		}
	}
}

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

// A lookup still queued for a database connection when the request's time
// runs out is the outage too, even before the database watch has noticed:
// live, such a GET came back 403 a minute after its client gave up.
func TestMiddleware_LookupCutShortIs503(t *testing.T) {
	serverstate.SetDBUnavailable(false)
	waitForCtx := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	for name, set := range map[string]func(*Issuer){
		"permissions": func(i *Issuer) {
			i.SetPermissionResolver(func(ctx context.Context, _ *Claims) ([]string, bool) { return nil, waitForCtx(ctx) == nil })
		},
		"tenancy": func(i *Issuer) {
			i.SetTenancyResolver(func(ctx context.Context, _ string) (db.GroupTenancy, error) {
				return db.GroupTenancy{}, waitForCtx(ctx)
			})
		},
		"revocation": func(i *Issuer) {
			i.SetRevocationChecker(func(ctx context.Context, _, _ string, _ time.Time) bool { return waitForCtx(ctx) != nil })
		},
	} {
		iss, _ := NewIssuer("s", time.Hour)
		set(iss)
		tok, _ := iss.Sign(Claims{UserID: "u1", Username: "u1", Role: "admin"})
		h := iss.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "forbidden", http.StatusForbidden)
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		req := httptest.NewRequest(http.MethodGet, "/api/projects", nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+tok)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		cancel()
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), `"db_unavailable"`) {
			t.Errorf("%s lookup cut short: %d %s", name, rr.Code, rr.Body.String())
		}
	}
}

// Writes outlive their client, so the access lookups carry their own
// deadline: one queued on a dead database ends as the 503 instead of
// waiting for Postgres to come back and letting the write land then.
func TestMiddleware_AccessLookupsHaveADeadline(t *testing.T) {
	serverstate.SetDBUnavailable(false)
	defer func(b time.Duration) { accessLookupBudget = b }(accessLookupBudget)
	accessLookupBudget = 50 * time.Millisecond
	iss, _ := NewIssuer("s", time.Hour)
	iss.SetTenancyResolver(func(ctx context.Context, _ string) (db.GroupTenancy, error) {
		<-ctx.Done()
		return db.GroupTenancy{}, ctx.Err()
	})
	tok, _ := iss.Sign(Claims{UserID: "u1", Username: "u1", Role: "admin"})
	h := iss.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	req := httptest.NewRequest(http.MethodPut, "/api/projects/p/services/s/env-vars/X", nil) // context without deadline
	req.Header.Set("Authorization", "Bearer "+tok)
	rr := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { h.ServeHTTP(rr, req); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("access lookup still waiting after 3s")
	}
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d %s, want the outage 503", rr.Code, rr.Body.String())
	}
}
