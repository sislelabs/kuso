package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/projects"
)

// A mounted file can be code, and its text can be a credential: only a
// project admin writes one, and only who may read secrets reads one.
func TestServiceFilesNeedProjectAdmin(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "fl-ed", "p1", db.ProjectRoleEditor)
	seedUserWithProjectRole(t, d, "fl-adm", "p1", db.ProjectRoleAdmin)
	base, k := execDefaultsRouter(t, d)
	h := &ProjectsHandler{Svc: projects.New(k, "kuso"), Kube: k, DB: d, Logger: quietLogger(), Namespace: "kuso"}
	r := chi.NewRouter()
	r.Mount("/", base)
	r.Get("/f/{project}/{service}", h.ListFiles)
	r.Put("/f/{project}/{service}", h.SetFile)
	r.Delete("/f/{project}/{service}", h.DeleteFile)
	r.Get("/s/{project}/{service}", h.GetService)
	call := func(user, method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: user, Username: user})))
		return rr.Code, rr.Body.String()
	}
	const file = `{"path":"/etc/app/a.conf","content":"hunter2"}`
	if code, body := call("fl-ed", http.MethodPut, "/f/p1/web", file); code != http.StatusForbidden {
		t.Errorf("editor sets a file: %d %s", code, body)
	}
	if code, body := call("fl-ed", http.MethodPatch, "/api/projects/p1/services/web", `{"files":[`+file+`]}`); code != http.StatusForbidden {
		t.Errorf("editor patches files: %d %s", code, body)
	}
	if code, body := call("fl-adm", http.MethodPut, "/f/p1/web", file); code != http.StatusNoContent {
		t.Fatalf("admin sets a file: %d %s", code, body)
	}
	for _, path := range []string{"/f/p1/web", "/s/p1/web"} {
		if code, body := call("fl-ed", http.MethodGet, path, ""); code != http.StatusOK || strings.Contains(body, "hunter2") || !strings.Contains(body, "/etc/app/a.conf") {
			t.Errorf("editor reads %s: %d %s", path, code, body)
		}
	}
	if code, body := call("fl-adm", http.MethodGet, "/f/p1/web", ""); code != http.StatusOK || !strings.Contains(body, "hunter2") {
		t.Errorf("admin reads: %d %s", code, body)
	}
	// Echoing the masked list back changes nothing, so it isn't refused.
	if code, body := call("fl-ed", http.MethodPatch, "/api/projects/p1/services/web",
		`{"port":9000,"files":[{"path":"/etc/app/a.conf","content":"`+envMaskSentinel+`"}]}`); code != http.StatusOK || strings.Contains(body, "hunter2") {
		t.Errorf("editor echoes the mask: %d %s", code, body)
	}
	if _, body := call("fl-adm", http.MethodGet, "/f/p1/web", ""); !strings.Contains(body, "hunter2") {
		t.Errorf("the mask was written: %s", body)
	}
	if code, body := call("fl-ed", http.MethodDelete, "/f/p1/web?path=/etc/app/a.conf", ""); code != http.StatusForbidden {
		t.Errorf("editor removes a file: %d %s", code, body)
	}
	if code, body := call("fl-adm", http.MethodDelete, "/f/p1/web?path=/etc/app/a.conf", ""); code != http.StatusNoContent {
		t.Errorf("admin removes a file: %d %s", code, body)
	}
	if code, _ := call("fl-adm", http.MethodPut, "/f/p1/web", `{"path":"/etc/passwd","content":"x"}`); code != http.StatusBadRequest {
		t.Errorf("a system path: %d", code)
	}
}
