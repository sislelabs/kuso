package http

import (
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
	claims := &auth.Claims{UserID: "u1", Scope: &auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}}}
	m.record(t.Context(), claims, mcpCallOf("build", true), false)
	m.record(t.Context(), claims, mcpCallOf("apply", true), true)
	m.record(t.Context(), claims, mcpCallOf("logs", false), false)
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
