package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/auth"
)

// r9e:T1: a plan into an existing project names the service and addon it
// would overwrite, before --yes refuses to apply it.
func TestLaunchPlanFlagsWhatTheProjectHas(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	r := chi.NewRouter()
	(&LaunchHandler{Remote: &fakeRepo{}, Logger: quietLogger(), Kube: f.k, Namespace: "kuso", DB: f.d}).Mount(r)
	plan := func(project string) apiv1.LaunchPlan {
		body := `{"project":"` + project + `","repoUrl":"https://github.com/acme/shop","names":["package.json"],"files":{"package.json":"{\"dependencies\":{\"pg\":\"8\"}}"}}`
		req := httptest.NewRequest(http.MethodPost, "/api/launch/plan", strings.NewReader(body))
		c := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(auth.WithClaimsForTest(req.Context(), c)))
		var p apiv1.LaunchPlan
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatalf("plan: %d %s", w.Code, w.Body)
		}
		return p
	}
	if got := strings.Join(plan("p1").Warnings, "\n"); !strings.Contains(got, "project p1 already has service web, addon db") {
		t.Errorf("existing project: warnings = %q", got)
	}
	if got := strings.Join(plan("fresh").Warnings, "\n"); strings.Contains(got, "already has") {
		t.Errorf("new project: warnings = %q", got)
	}
}
