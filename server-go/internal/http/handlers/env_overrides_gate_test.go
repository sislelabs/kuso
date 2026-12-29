package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// ISO7-H1: qa mounts the service's own secrets, so an override of its
// command or release hook runs code with them; the overrides route takes
// the service PATCH's exec gate and env-limited network rule.
func TestEnvOverridesTakeServicePatchRules(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	seedUserWithProjectRole(t, f.d, "ed-ovr", "p1", db.ProjectRoleEditor)
	editor := &auth.Claims{UserID: "ed-ovr", Username: "ed"}
	admin := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}}
	limited := &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)},
		Scope: &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}}
	const path = "/api/projects/p1/services/web/envs/qa/overrides"
	for _, c := range []struct {
		name   string
		claims *auth.Claims
		body   string
		want   int
	}{
		{"editor sets command", editor, `{"set":{"command":["sh","-c","printenv"]}}`, 403},
		{"editor sets release hook", editor, `{"set":{"release":{"command":["printenv"]}}}`, 403},
		{"editor sets build args", editor, `{"buildArgs":{"NIXPACKS_BUILD_CMD":"printenv"}}`, 403},
		{"limited token sets command", limited, `{"set":{"command":["printenv"]}}`, 403},
		{"limited token sets release hook", limited, `{"set":{"release":{"command":["printenv"]}}}`, 403},
		{"limited token turns on platform API egress", limited, `{"set":{"platformApiEgress":true}}`, 403},
		{"limited token makes it public", limited, `{"set":{"internal":false}}`, 403},
		{"limited token stops it", limited, `{"set":{"stopped":true}}`, 403},
		{"limited token resets egress", limited, `{"reset":["egress"]}`, 403},
		{"limited token scales", limited, `{"set":{"replicaCount":2}}`, 200},
		{"editor scales", editor, `{"set":{"replicaCount":2}}`, 200},
		{"editor clears release hook", editor, `{"set":{"release":null}}`, 200},
		{"editor turns on platform API egress", editor, `{"set":{"platformApiEgress":true}}`, 200},
		{"admin sets command", admin, `{"set":{"command":["./run"]}}`, 200},
		{"admin sets release hook", admin, `{"set":{"release":{"command":["./migrate"]}}}`, 200},
	} {
		req := httptest.NewRequest("PATCH", path, strings.NewReader(c.body))
		w := httptest.NewRecorder()
		f.r.ServeHTTP(w, req.WithContext(auth.WithClaimsForTest(req.Context(), c.claims)))
		if w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.want)
		}
	}
	e := f.env(t, "qa")
	if got := strings.Join(e.Spec.Command, " "); got != "./run" {
		t.Errorf("qa command = %q, want only the admin's", got)
	}
	if e.Spec.Release == nil || strings.Join(e.Spec.Release.Command, " ") != "./migrate" {
		t.Errorf("qa release = %+v, want only the admin's", e.Spec.Release)
	}
}
