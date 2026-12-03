package db

import (
	"context"
	"testing"
	"time"
)

// The attention read matched every problem row against every later row,
// so ~30k rows with every problem closed took >10s and the bell (5s
// budget) returned 500.
func TestNotificationAttention_ScalesWithClosedProblems(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "NotificationEvent"`); err != nil {
		t.Fatal(err)
	}
	// 15k problems across 100 projects, each closed by a later row a
	// scattered distance away; every 10th pair is a multi-target alert
	// and its all-clear.
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "NotificationEvent" ("type","title","severity","project","service","extra")
		SELECT t.type, t.title, t.sev, 'proj' || (i % 100), 'svc' || ((i / 100) % 5), t.extra
		FROM generate_series(1, 15000) i
		CROSS JOIN LATERAL (VALUES
		  (1, CASE WHEN i % 10 = 0 THEN 'alert.fired' ELSE 'pod.crashed' END, 'problem', 'error',
		      CASE WHEN i % 10 = 0 THEN json_build_object('rule_id', 'r' || (i % 37), 'targets', 'svc' || ((i / 100) % 5) || ',other')::text
		           ELSE json_build_object('env', 'production')::text END),
		  (2, CASE WHEN i % 10 = 0 THEN 'alert.fired' ELSE 'pod.recovered' END, 'closer', 'info',
		      CASE WHEN i % 10 = 0 THEN json_build_object('rule_id', 'r' || (i % 37), 'state', 'resolved', 'targets', 'svc' || ((i / 100) % 5) || ',other')::text
		           ELSE json_build_object('env', 'production')::text END)
		) AS t(ord, type, title, sev, extra)
		ORDER BY i + CASE WHEN t.ord = 2 THEN (i * 7919) % 15000 ELSE 0 END, t.ord`); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "pod.crashed", Title: "still down", Severity: "error", Project: "proj1", Service: "svc1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `ANALYZE "NotificationEvent"`); err != nil {
		t.Fatal(err)
	}

	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	start := time.Now()
	list, err := d.ListAttentionNotificationEvents(qctx, 200)
	if err != nil {
		t.Fatal(err)
	}
	// The old predicate took 10s+ here; 3s leaves room for JIT and a busy CI box.
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("attention list took %v, want < 3s", took)
	}
	if len(list) != 1 || list[0].Title != "still down" {
		t.Errorf("attention list = %d rows, want only the open crash", len(list))
	}

	start = time.Now()
	n, err := d.CountUnreadNotificationEventsForUser(qctx, "scale-user", true)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("attention count took %v, want < 3s", took)
	}
	if n != 1 {
		t.Errorf("attention count = %d, want 1", n)
	}
}
