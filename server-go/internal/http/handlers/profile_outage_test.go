package handlers

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/serverstate"
)

// ux-2: the web reads the profile before it shows any page, so an outage
// must answer it from the cached access, and grant nothing beyond that.
func TestProfile_DatabaseOutage(t *testing.T) {
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "member", "p1", db.ProjectRoleViewer)
	seedUserWithProjectRole(t, d, "unseen", "p1", db.ProjectRoleViewer)
	h := &AdminHandler{DB: d, Logger: slog.Default()}
	get := func(user string) (int, map[string]any) {
		r := httptest.NewRequest(http.MethodGet, "/api/users/profile", nil)
		w := httptest.NewRecorder()
		h.Profile(w, r.WithContext(auth.WithClaimsForTest(r.Context(), &auth.Claims{UserID: user, Username: user})))
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	if code, body := get("member"); code != 200 || body["degraded"] != nil {
		t.Fatalf("healthy: %d %v", code, body)
	}

	serverstate.SetDBUnavailable(true)
	t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
	d.SetMaxIdleConns(0)

	code, body := get("member")
	if code != 200 || body["degraded"] != true || body["username"] != "member" || body["adminAll"] != false || body["instanceRole"] != "" {
		t.Fatalf("outage: %d %v", code, body)
	}
	if roles, _ := body["projectRoles"].(map[string]any); len(roles) != 1 || roles["p1"] != "viewer" {
		t.Errorf("outage roles = %v, want the cached viewer on p1 only", body["projectRoles"])
	}
	if code, _ := get("unseen"); code == 200 {
		t.Error("no cached access: want an error, not an account that looks unapproved")
	}
}
