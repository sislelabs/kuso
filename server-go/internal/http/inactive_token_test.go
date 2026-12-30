package http

import (
	"net/http"
	"testing"

	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
)

func TestIssueTokenForDeactivatedAccountRefused(t *testing.T) {
	d := dbtest.Open(t)
	ctx := t.Context()
	d.EvictAllTenancy()
	for _, u := range []string{"owner", "gone"} {
		if _, err := d.ExecContext(ctx, `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
		VALUES ($1, $1, $1, 'h', true, 'local', NOW(), NOW())`, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.SetUserInstanceRole(ctx, "owner", db.InstanceRoleAdmin); err != nil {
		t.Fatal(err)
	}
	g := newEnvScopeRigDB(t, d)
	owner := g.session(t, "owner", nil)
	if w := call(g.r, owner, http.MethodPut, "/api/users/id/gone", `{"isActive":false}`); w.Code/100 != 2 {
		t.Fatalf("deactivate: %d %s", w.Code, w.Body.String())
	}
	if w := call(g.r, owner, http.MethodPost, "/api/tokens/user/gone", `{"name":"ci"}`); w.Code != http.StatusConflict {
		t.Errorf("token for a deactivated account: %d %s, want 409", w.Code, w.Body.String())
	}
	if w := call(g.r, owner, http.MethodPut, "/api/users/id/gone", `{"isActive":true}`); w.Code/100 != 2 {
		t.Fatalf("reactivate: %d %s", w.Code, w.Body.String())
	}
	if w := call(g.r, owner, http.MethodPost, "/api/tokens/user/gone", `{"name":"ci"}`); w.Code/100 != 2 {
		t.Errorf("token for the reactivated account: %d %s", w.Code, w.Body.String())
	}
}
