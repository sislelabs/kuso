package main

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

func TestAnnounceProductionRule(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ctx := context.Background()
	reset := func() {
		t.Helper()
		for _, q := range []string{`TRUNCATE "User", "ProjectGrant" CASCADE`, `DELETE FROM "Setting" WHERE key LIKE 'access.%'`} {
			if _, err := d.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		d.EvictAllTenancy()
	}
	t.Cleanup(reset)
	run := func() (out []notify.Event) {
		announceProductionRule(ctx, d, func(e notify.Event) { out = append(out, e) }, slog.New(slog.DiscardHandler))
		return out
	}
	editor := func() {
		t.Helper()
		if _, err := d.ExecContext(ctx, `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
			VALUES ('ed', 'ed', 'ed@example.com', 'h', true, 'local', NOW(), NOW())`); err != nil {
			t.Fatal(err)
		}
		if _, err := d.AddProjectGrant(ctx, "shop", "ed", "", db.ProjectRoleEditor); err != nil {
			t.Fatal(err)
		}
	}

	reset()
	if ev := run(); len(ev) != 0 {
		t.Errorf("fresh install: %v", ev)
	}
	editor()
	if ev := run(); len(ev) != 0 {
		t.Errorf("an editor added after the install was announced: %v", ev)
	}

	reset()
	editor()
	ev := run()
	if len(ev) != 1 || ev[0].Type != notify.EventProductionRule || !strings.Contains(ev[0].Body, "ed (shop)") {
		t.Errorf("upgrade: %+v", ev)
	}
	if ev := run(); len(ev) != 0 {
		t.Errorf("announced twice: %v", ev)
	}
}
