package http

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	mcpembed "github.com/sislelabs/kuso/mcp/embed"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	httphandlers "kuso/server/internal/http/handlers"
)

// Writes are audited with the tool and the token's scope, reads aren't, and
// one token can't run past its cap.
func TestMCPAuditAndLimit(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, q := range []string{`TRUNCATE "Audit"`, `TRUNCATE "LoginAttempt"`} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	g := newEnvScopeRig(t)
	httphandlers.SetRateLimiterDB(d)
	m := &mcpServer{audit: &audit.Service{DB: d, Enabled: true}, logger: quiet()}
	m.db = d
	if err := d.CreateUser(t.Context(), db.CreateUserInput{ID: "u1", Username: "u1", Email: "u1@example.com", PasswordHash: "x"}); err != nil && !db.IsUniqueViolation(err) {
		t.Fatal(err)
	}
	if _, err := d.SetProjectGrant(t.Context(), "alpha", "u1", "", db.ProjectRoleEditor, nil); err != nil {
		t.Fatal(err)
	}
	d.EvictAllTenancy()
	claims := &auth.Claims{UserID: "u1", Scope: &auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}}}
	hungUp, cancel := context.WithCancel(t.Context())
	cancel()
	m.record(hungUp, claims, mcpCallOf("build", true), false)
	d.EvictAllTenancy()
	m.record(t.Context(), claims, mcpCallOf("apply", true), true)
	m.record(t.Context(), claims, mcpCallOf("logs", false), false)
	unconfirmed := mcpCallOf("run", true)
	unconfirmed.Failed, unconfirmed.Code = true, "confirm_required"
	m.record(t.Context(), claims, unconfirmed, false)
	foreign := mcpCallOf("build", true)
	foreign.Arguments = []byte(`{"project":"beta","service":"web"}`)
	m.record(t.Context(), claims, foreign, false)
	rows, err := d.Query(`SELECT action, pipeline, message FROM "Audit" ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var a, p, msg string
		if err := rows.Scan(&a, &p, &msg); err != nil {
			t.Fatal(err)
		}
		got = append(got, a+" "+p+" "+msg)
	}
	want := []string{
		"mcp.tool alpha MCP tool build called with deploy access, limited to alpha",
		"mcp.tool alpha MCP tool apply refused (read-only) with deploy access, limited to alpha",
		"mcp.tool alpha MCP tool run failed (confirm_required) with deploy access, limited to alpha",
		`mcp.tool  MCP tool build called on project "beta", which the caller can't open, with deploy access, limited to alpha`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit rows:\n%s", strings.Join(got, "\n"))
	}

	tok := g.token(t, auth.TokenScope{Access: auth.AccessRead})
	start, last := time.Now(), 0
	for range mcpPerMinute + 1 {
		last = mcpPost(g.r, "/mcp", tok, mcpList, nil).Code
	}
	t.Logf("%v per tools/list", time.Since(start)/(mcpPerMinute+1))
	if last != 429 {
		t.Errorf("request %d: %d, want 429", mcpPerMinute+1, last)
	}
	other := g.token(t, auth.TokenScope{Access: auth.AccessRead})
	if c := mcpPost(g.r, "/mcp", other, mcpList, nil).Code; c != 200 {
		t.Errorf("another token: %d", c)
	}
}

func mcpCallOf(tool string, writes bool) mcpembed.Call {
	return mcpembed.Call{Tool: tool, Writes: writes, Arguments: []byte(`{"project":"alpha","service":"web"}`)}
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

// P1: call_api on the hosted endpoint reads the document and sends each
// request through the router with the caller's token, so the token's scope
// is judged again on every call.
func TestMCPCallAPIFollowsTheToken(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ctx := t.Context()
	if _, err := d.ExecContext(ctx, `TRUNCATE "User", "UserGroup", "ProjectGrant" CASCADE`); err != nil {
		t.Fatal(err)
	}
	d.EvictAllTenancy()
	// The rig's tokens belong to "root", an instance admin.
	if _, err := d.ExecContext(ctx, `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
		VALUES ('root', 'root', 'root@example.com', 'h', true, 'local', NOW(), NOW())`); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateGroup(ctx, "admins", "admins", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE "UserGroup" SET "instanceRole" = 'admin' WHERE id = 'admins'`); err != nil {
		t.Fatal(err)
	}
	if err := d.AddUserToGroup(ctx, "root", "admins"); err != nil {
		t.Fatal(err)
	}
	g := newEnvScopeRigDB(t, d)
	httphandlers.SetRateLimiterDB(nil)
	read := g.token(t, auth.TokenScope{Access: auth.AccessRead})
	deploy := g.token(t, auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}})
	qa := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}})
	for _, c := range []struct{ name, tok, args, want string }{
		{"index", read, `{"method":"GET","path":"/api/openapi.json","query":{"search":"env-groups"}}`, "POST /api/projects/{project}/env-groups"},
		{"a read", read, `{"method":"GET","path":"/api/projects/alpha"}`, ": 200"},
		{"another project", deploy, `{"method":"GET","path":"/api/projects/beta"}`, "this needs a token that includes project"},
		{"beyond deploy", deploy, `{"method":"PATCH","path":"/api/projects/alpha/addons/db","body":{"size":"large"},"confirm":true}`, "this token may only deploy"},
		{"read-only", read, `{"method":"DELETE","path":"/api/projects/alpha","confirm":true}`, "scope is read-only"},
		{"production", qa, `{"method":"POST","path":"/api/projects/alpha/services/web/restart","body":{"env":"production"},"confirm":true}`, "scope"},
	} {
		a := mcpCall(t, g.r, "/mcp", c.tok, "call_api", c.args)
		if !strings.Contains(a.text(), c.want) || a.Result.IsError != (c.want != ": 200" && c.name != "index") {
			t.Errorf("%s: %v %q, want %q", c.name, a.Result.IsError, a.text(), c.want)
		}
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("refused calls changed the cluster: %v", wr)
	}
}
