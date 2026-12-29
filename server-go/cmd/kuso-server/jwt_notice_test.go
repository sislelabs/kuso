package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/notify"
	"kuso/server/internal/serverstate"
)

func TestInsecureJWTNoticeClosesOnASafeBoot(t *testing.T) {
	d := dbtest.Open(t)
	ctx := context.Background()
	n := notify.New(d, slog.New(slog.NewTextHandler(io.Discard, nil)), 0)
	ev := notify.AlertFired("Insecure JWT secret", "x", "error", map[string]string{"rule_id": serverstate.InsecureJWTRuleID})
	if err := n.EmitDurable(ev); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := closeInsecureJWT(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	open, err := d.ListAttentionNotificationEvents(ctx, 10)
	if err != nil || len(open) != 0 {
		t.Fatalf("still open: %+v (%v)", open, err)
	}
	all, err := d.ListNotificationEvents(ctx, 10, false)
	if err != nil || len(all) != 2 {
		t.Fatalf("%d events (%v), want the notice and one all-clear", len(all), err)
	}
}
