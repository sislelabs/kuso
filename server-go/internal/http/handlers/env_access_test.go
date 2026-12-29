package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

type envAccessFakeSvc struct {
	ProjectsAPI
	calls int
	err   error
}

func (f *envAccessFakeSvc) GetEnvAccess(context.Context, string, string, string) (*projects.EnvAccess, error) {
	return &projects.EnvAccess{Password: projects.EnvPassword{Enabled: true, Username: "team"}}, nil
}

func (f *envAccessFakeSvc) SetEnvPassword(_ context.Context, _, _, _ string, req projects.SetEnvPasswordRequest) (*projects.SetEnvPasswordResult, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	out := &projects.SetEnvPasswordResult{Username: "team"}
	if req.Password == "" {
		out.Password, out.Generated = "generated-pw-1234", true
	}
	return out, nil
}

func (f *envAccessFakeSvc) ClearEnvPassword(context.Context, string, string, string) error {
	f.calls++
	return nil
}

func (f *envAccessFakeSvc) SetEnvMaintenance(_ context.Context, _, _, _ string, req projects.EnvMaintenance) (*projects.EnvMaintenance, error) {
	f.calls++
	return &req, nil
}

func TestEnvAccessRoutes_RoleAndSecrets(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "acc-ed", "p1", db.ProjectRoleEditor)
	seedUserWithProjectRole(t, d, "acc-view", "p1", db.ProjectRoleViewer)
	editor := &auth.Claims{UserID: "acc-ed", Username: "ed"}
	viewer := &auth.Claims{UserID: "acc-view", Username: "view"}
	aud := audit.New(context.Background(), d)

	do := func(claims *auth.Claims, fake *envAccessFakeSvc, method, path, body string) *httptest.ResponseRecorder {
		h := &ProjectsHandler{Svc: fake, DB: d, Logger: slog.Default(), Namespace: "kuso", Audit: aud}
		r := chi.NewRouter()
		h.Mount(r)
		req := httptest.NewRequest(method, "/api/projects/p1/services/web/envs/staging/"+path, strings.NewReader(body))
		req = req.WithContext(auth.WithClaimsForTest(req.Context(), claims))
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr
	}

	for _, c := range []struct{ method, path, body string }{
		{http.MethodPut, "password", `{"password":"hunter2-hunter2"}`},
		{http.MethodDelete, "password", ""},
		{http.MethodPut, "maintenance", `{"enabled":true}`},
	} {
		fake := &envAccessFakeSvc{}
		if rr := do(viewer, fake, c.method, c.path, c.body); rr.Code != http.StatusForbidden && rr.Code != http.StatusNotFound || fake.calls != 0 {
			t.Errorf("viewer %s %s: %d, %d calls", c.method, c.path, rr.Code, fake.calls)
		}
		if rr := do(editor, &envAccessFakeSvc{}, c.method, c.path, c.body); rr.Code >= 300 {
			t.Errorf("editor %s %s: %d %s", c.method, c.path, rr.Code, rr.Body)
		}
	}
	if rr := do(viewer, &envAccessFakeSvc{}, http.MethodGet, "access", ""); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"username":"team"`) {
		t.Errorf("viewer read: %d %s", rr.Code, rr.Body)
	}

	rr := do(editor, &envAccessFakeSvc{}, http.MethodPut, "password", `{}`)
	if !strings.Contains(rr.Body.String(), "generated-pw-1234") || rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("generated: %s %v", rr.Body, rr.Header())
	}
	rr = do(editor, &envAccessFakeSvc{}, http.MethodPut, "password", `{"password":"hunter2-hunter2"}`)
	if strings.Contains(rr.Body.String(), "hunter2") {
		t.Errorf("supplied password echoed: %s", rr.Body)
	}
	rr = do(editor, &envAccessFakeSvc{}, http.MethodPut, "password", `{"password":"hunter2-hunter2`)
	if rr.Code != 400 || strings.Contains(rr.Body.String(), "hunter2") {
		t.Errorf("malformed body: %d %s", rr.Code, rr.Body)
	}
	if rr := do(editor, &envAccessFakeSvc{err: errors.Join(projects.ErrConflict)}, http.MethodPut, "password", `{}`); rr.Code != http.StatusConflict {
		t.Errorf("conflict: %d", rr.Code)
	}

	rows, err := d.Query(`SELECT "action", "message" FROM "Audit"`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var action, msg string
		if err := rows.Scan(&action, &msg); err != nil {
			t.Fatal(err)
		}
		seen[action] = true
		if strings.Contains(msg, "hunter2") || strings.Contains(msg, "generated-pw") {
			t.Errorf("audit row leaks the password: %s", msg)
		}
	}
	for _, a := range []string{"environment.password.set", "environment.password.clear", "environment.maintenance.on"} {
		if !seen[a] {
			t.Errorf("no %s audit row (have %v)", a, seen)
		}
	}
}

// An imported env must not come up public: its password isn't in the
// bundle, so it keeps a dangling ref under its new name.
func TestResetImportedAccess(t *testing.T) {
	t.Parallel()
	e := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{
		BasicAuthSecret: "old-web-production-ingress-auth", BasicAuthMarker: "ab",
		Maintenance: &kube.KusoMaintenance{Enabled: true},
	}}
	e.Name = "new-web-production"
	warn := resetImportedAccess(e)
	if warn == "" || e.Spec.BasicAuthSecret != "new-web-production-ingress-auth" || e.Spec.BasicAuthMarker != "ab" || e.Spec.Maintenance != nil {
		t.Errorf("%q %+v", warn, e.Spec)
	}
	p := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{BasicAuthSecret: "team-preview-auth"}}
	if resetImportedAccess(p) != "" || p.Spec.BasicAuthSecret != "team-preview-auth" {
		t.Error("the project's preview secret was rewritten")
	}
}
