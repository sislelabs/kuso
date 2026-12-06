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

// seedAlertHeavy: ~70k rows across 100 projects: 12.5k alert fires spread
// over `rules` rules plus their all-clears (full, partial, partial for one
// of two targets, none), 10k crash/recover pairs, 25k successes.
func seedAlertHeavy(t *testing.T, d *DB, rules int) {
	t.Helper()
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `TRUNCATE "NotificationEvent" RESTART IDENTITY`); err != nil {
		t.Fatal(err)
	}
	_, err := d.ExecContext(ctx, `
	INSERT INTO "NotificationEvent" ("type","title","severity","project","service","extra")
	SELECT type, title, sev, proj, svc, extra FROM (
	  -- alert fires + resolves
	  SELECT pos, type, title, sev, proj, svc, extra FROM (
	    SELECT i, (i/7) % 20 AS v,
	      CASE WHEN i % 3 = 0 THEN 'svcA,svcB' ELSE 'svc' || (i % 5) END AS tg,
	      'proj' || (i % 100) AS proj, 'r' || (i % $1) AS rule
	    FROM generate_series(1, 12500) i
	  ) a CROSS JOIN LATERAL (VALUES
	    (i * 10, 'alert.fired', 'fire', 'error', proj, NULL::text,
	      CASE WHEN v = 19 THEN json_build_object('rule_id', rule, 'kind', 'k')::text
	           ELSE json_build_object('rule_id', rule, 'kind', 'k', 'targets', tg)::text END),
	    (CASE WHEN v = 18 THEN NULL ELSE i * 10 + ((i * 7919) % 2000) * 10 + 5 END, 'alert.fired', 'resolve', 'info', proj, NULL::text,
	      CASE WHEN v = 16 THEN json_build_object('rule_id', rule, 'kind', 'k', 'state', 'resolved', 'partial', 'true', 'targets', tg)::text
	           WHEN v = 17 THEN json_build_object('rule_id', rule, 'kind', 'k', 'state', 'resolved', 'partial', 'true', 'targets', split_part(tg, ',', 1))::text
	           ELSE json_build_object('rule_id', rule, 'kind', 'k', 'state', 'resolved')::text END)
	  ) AS r(pos, type, title, sev, proj2, svc, extra)
	  WHERE pos IS NOT NULL
	  UNION ALL
	  SELECT pos, type, title, sev, 'proj' || (j % 100), 'svc' || (j % 5), json_build_object('env', 'production')::text
	  FROM generate_series(1, 10000) j CROSS JOIN LATERAL (VALUES
	    (j * 35 + 3, 'pod.crashed', 'crash', 'error'),
	    (CASE WHEN j % 50 = 0 THEN NULL ELSE j * 35 + 3 + ((j * 104729) % 3000) * 10 END, 'pod.recovered', 'rec', 'info')
	  ) AS c(pos, type, title, sev)
	  WHERE pos IS NOT NULL
	  UNION ALL
	  SELECT k * 5 + 1, 'build.succeeded', 'ok', 'info', 'proj' || (k % 100), 'svc' || (k % 5), ''
	  FROM generate_series(1, 25000) k
	) all_rows ORDER BY pos`, rules)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `ANALYZE "NotificationEvent"`); err != nil {
		t.Fatal(err)
	}
}

// Each fire row probed every later alert row of its rule, so 20 rules over
// 25k alert rows took 5s+ per bell poll, past the handler's 5s budget.
func TestNotificationAttention_ScalesWithAlertsPerRule(t *testing.T) {
	d := openTestDB(t)
	seedAlertHeavy(t, d, 20)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	start := time.Now()
	list, err := d.ListAttentionNotificationEvents(ctx, 200)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 1500*time.Millisecond {
		t.Errorf("attention list took %v, want < 1.5s", took)
	}
	if len(list) != 200 {
		t.Errorf("attention list = %d rows, want a full page of 200", len(list))
	}

	start = time.Now()
	n, err := d.CountUnreadNotificationEventsForUser(ctx, "scale-user", true)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2500*time.Millisecond {
		t.Errorf("attention count took %v, want < 2.5s", took)
	}
	if n != 200 {
		t.Errorf("attention count = %d, want 200", n)
	}
}
