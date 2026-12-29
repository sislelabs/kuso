package http

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
)

// Every write must outlive its client; reads must not.
func TestFinishWrites(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		survives     bool
	}{
		{"POST", "/api/projects/p/addons/db/rotate-password", true},
		{"PATCH", "/api/projects/p/services/web", true},
		{"PUT", "/api/admin/backup", true},
		{"DELETE", "/api/projects/p/addons/db", true},
		{"GET", "/api/projects", false},
		{"POST", "/api/projects/p/addons/db/sql/query", false},
		{"POST", "/api/projects/p/export", false},
		{"POST", "/api/projects/p/addons/db/webui/login", false},
		{"DELETE", "/api/projects/p/services/export", true},
		{"DELETE", "/api/projects/p/services/webui", true},
		{"POST", "/mcp", false},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		var err error
		h := finishWrites(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			cancel()
			err = r.Context().Err()
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.path, nil).WithContext(ctx))
		if (err == nil) != tc.survives {
			t.Errorf("%s %s: context after the client left: %v", tc.method, tc.path, err)
		}
	}
}

// The router itself must detach: the middleware is useless if unmounted.
func TestRouterFinishesWrites(t *testing.T) {
	t.Parallel()
	iss, err := auth.NewIssuer("test-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	r := NewRouter(Deps{Issuer: iss, Logger: slog.Default()}).(chi.Router)
	var err2 error
	r.Post("/probe", func(_ http.ResponseWriter, req *http.Request) { err2 = req.Context().Err() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("POST", "/probe", nil).WithContext(ctx))
	if rec.Code != http.StatusOK || err2 != nil {
		t.Errorf("status %d, context %v", rec.Code, err2)
	}
}
