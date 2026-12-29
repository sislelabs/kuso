package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/rehearsal"
)

// ISO7-L1: an outsider gets the same 403 for a service that exists and one
// that doesn't, so the answer doesn't list p1's services.
func TestRehearsalsCheckMembershipBeforeLookup(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	seedUserWithProjectRole(t, f.d, "outsider", "other", db.ProjectRoleAdmin)
	seedUserWithProjectRole(t, f.d, "member", "p1", db.ProjectRoleViewer)
	h := &RehearsalsHandler{Svc: &rehearsal.Service{Kube: f.k, HomeNS: "kuso", Logger: quietLogger()}, DB: f.d, Logger: quietLogger()}
	r := chi.NewRouter()
	h.Mount(r)
	do := func(user, method, path string) int {
		req := httptest.NewRequest(method, "/api/projects/p1/services/"+path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: user, Username: user})))
		return w.Code
	}
	for _, svc := range []string{"web", "missing"} {
		for _, c := range []struct{ method, path string }{{"GET", svc + "/rehearsals"}, {"GET", svc + "/rehearsals/1"}, {"POST", svc + "/rehearsals"}} {
			if got := do("outsider", c.method, c.path); got != http.StatusForbidden {
				t.Errorf("outsider %s %s: %d, want 403", c.method, c.path, got)
			}
		}
	}
	if got := do("member", "GET", "missing/rehearsals"); got != http.StatusNotFound {
		t.Errorf("member GET a missing service: %d, want 404", got)
	}
}
