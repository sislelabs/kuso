package http

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// `kuso env list` reads the shared-key subscription, so both tokens
// `kuso setup agent` mints must be able to: key names only, never values.
func TestAgentTokensReadSharedEnvKeyNames(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set: the project role check reads the tenancy tables")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "User" CASCADE`); err != nil {
		t.Fatal(err)
	}
	d.EvictAllTenancy()
	if _, err := d.ExecContext(t.Context(), `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
		VALUES ('root', 'root', 'root@example.com', 'h', true, 'local', NOW(), NOW())`); err != nil {
		t.Fatal(err)
	}
	if err := d.SetUserInstanceRole(t.Context(), "root", db.InstanceRoleAdmin); err != nil {
		t.Fatal(err)
	}
	g := newEnvScopeRigDB(t, d)
	read := g.token(t, auth.TokenScope{Access: auth.AccessRead, Projects: []string{"alpha"}})
	staging := g.token(t, auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}, Environments: []string{auth.EnvNonProduction}})
	for name, c := range map[string]struct{ tok, svc string }{
		"read":           {read, "web"},
		"non-production": {staging, "web-staging"},
	} {
		w := call(g.r, c.tok, http.MethodGet, "/api/projects/alpha/services/"+c.svc+"/shared-env-keys?reveal=true", "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"SHARED"`) {
			t.Errorf("%s token: %d %s", name, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "shared-secret") {
			t.Errorf("%s token got a value: %s", name, w.Body)
		}
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("changed the cluster: %v", wr)
	}
}
