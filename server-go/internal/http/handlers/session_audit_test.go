package handlers

import (
	"context"
	"testing"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db/dbtest"
)

// A session's audit row must say which environment it reached and keep
// the command's argument boundaries (exec-6).
func TestSessionAuditRows(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	h := &TerminalWSHandler{Audit: &audit.Service{DB: d, Enabled: true}}
	ctx := context.Background()
	claims := &auth.Claims{UserID: "u1"}

	h.auditTerminal(ctx, claims, "p1", "web", "staging", "web-1", "app")
	h.auditTerminal(ctx, claims, "p1", "web", "production", "web-2", "app")
	t1 := execPod{pod: "web-1", container: "app", service: "web", env: "production"}
	h.auditExec(ctx, claims, "p1", t1, []string{"sh", "-c", "a; b"})
	h.auditExec(ctx, claims, "p1", t1, []string{"sh", "-c", "a;", "b"})
	h.auditExec(ctx, claims, "p1", t1, []string{"psql", "postgres://u:hunter2@db/x", ""})

	rows, err := d.DB.Query(`SELECT action, phase, message FROM "Audit" ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][3]string
	for rows.Next() {
		var r [3]string
		if err := rows.Scan(&r[0], &r[1], &r[2]); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	want := [][3]string{
		{"service.terminal", "staging", "browser terminal opened on pod web-1 (container app)"},
		{"service.terminal", "production", "browser terminal opened on pod web-2 (container app)"},
		{"service.exec", "production", `ran sh -c "a; b" in pod web-1 (container app)`},
		{"service.exec", "production", `ran sh -c "a;" b in pod web-1 (container app)`},
		{"service.exec", "production", `ran psql "postgres://u:••••••••@db/x" "" in pod web-1 (container app)`},
	}
	if len(got) != len(want) {
		t.Fatalf("rows = %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %q\nwant     %q", i, got[i], want[i])
		}
	}
}
