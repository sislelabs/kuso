package handlers

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/projects"
)

type resolvedEnvFakeSvc struct {
	ProjectsAPI
	calls int
}

func (f *resolvedEnvFakeSvc) ResolveEnv(_ context.Context, _, _, env string) (*projects.ResolvedEnv, error) {
	f.calls++
	return &projects.ResolvedEnv{Name: env, Vars: []projects.ResolvedEnvVar{{Name: "TOKEN", Value: "hunter2-value"}}}, nil
}

func TestGetResolvedEnv_AdminOnlyAuditedNoStore(t *testing.T) {
	d := openTestDB(t)
	seedUserWithProjectRole(t, d, "res-ad", "p1", db.ProjectRoleAdmin)
	seedUserWithProjectRole(t, d, "res-ed", "p1", db.ProjectRoleEditor)
	seedUserWithProjectRole(t, d, "res-view", "p1", db.ProjectRoleViewer)
	seedUserWithProjectRole(t, d, "res-other", "p2", db.ProjectRoleAdmin)
	aud := audit.New(context.Background(), d)
	for _, user := range []string{"res-ad", "res-ed", "res-view", "res-other"} {
		fake := &resolvedEnvFakeSvc{}
		h := &ProjectsHandler{Svc: fake, DB: d, Logger: slog.Default(), Namespace: "kuso", Audit: aud}
		r := chi.NewRouter()
		h.Mount(r)
		req := httptest.NewRequest(http.MethodGet, "/api/projects/p1/services/web/envs/staging/resolved", nil)
		req = req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: user, Username: user}))
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		if user == "res-ad" {
			if rr.Code != 200 || rr.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rr.Body.String(), "hunter2-value") {
				t.Errorf("%s: %d %q %s", user, rr.Code, rr.Header().Get("Cache-Control"), rr.Body)
			}
			continue
		}
		if rr.Code != http.StatusForbidden && rr.Code != http.StatusNotFound || fake.calls != 0 {
			t.Errorf("%s: %d, %d calls", user, rr.Code, fake.calls)
		}
	}
	var n int
	var msg string
	if err := d.QueryRow(`SELECT count(*), COALESCE(max("message"), '') FROM "Audit" WHERE "action" = 'environment.values.read'`).Scan(&n, &msg); err != nil {
		t.Fatal(err)
	}
	if n != 1 || strings.Contains(msg, "hunter2") || !strings.Contains(msg, "p1/web env staging") {
		t.Errorf("audit: %d rows, %q", n, msg)
	}
}
