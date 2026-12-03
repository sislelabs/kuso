package http

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// agentTokenRig is newEnvScopeRig over a real DB whose user "root" is an
// instance admin, so a token's project role comes from its scope alone.
func agentTokenRig(t *testing.T) *envScopeRig {
	t.Helper()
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
	return newEnvScopeRigDB(t, d)
}

// `kuso env list` reads the shared-key subscription, so both tokens
// `kuso setup agent` mints must be able to: key names only, never values.
func TestAgentTokensReadSharedEnvKeyNames(t *testing.T) {
	g := agentTokenRig(t)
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

// An environment made by `kuso environment create` runs as its own copy of
// the service; GET env?env= lists the copy's variables, not only overrides.
func TestEnvListOfEnvGroupShowsWhatItRunsWith(t *testing.T) {
	g := agentTokenRig(t)
	staging := g.token(t, auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}, Environments: []string{auth.EnvNonProduction}})
	for _, path := range []string{"web/env?env=staging", "web-staging/env?env=staging"} {
		w := call(g.r, staging, http.MethodGet, "/api/projects/alpha/services/"+path, "")
		var got struct {
			EnvVars []struct {
				Name, Value string
				EnvOnly     bool
			}
			EnvService string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		vals := map[string]string{}
		for _, e := range got.EnvVars {
			vals[e.Name] = e.Value
			if e.Name == "FEATURE_X" && !e.EnvOnly || e.Name == "APP_MODE" && e.EnvOnly {
				t.Errorf("%s: %s marked envOnly=%v", path, e.Name, e.EnvOnly)
			}
		}
		if vals["APP_MODE"] != "staging-copy" || vals["FEATURE_X"] != "on" || got.EnvService != "web-staging" {
			t.Errorf("%s: %s", path, w.Body)
		}
		if strings.Contains(w.Body.String(), "prod-literal") {
			t.Errorf("%s shows production's variable: %s", path, w.Body)
		}
	}
}
