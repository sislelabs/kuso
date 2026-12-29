package db

import (
	"context"
	"encoding/json"
	"testing"
)

// The bell's reads once looked every problem's closing row up on its own: past
// the handler's 5s budget with many closed problems, many alerts of one rule,
// or many build, run and backup failures. They may pass over the table twice.
// Pages, not time: a busy machine stretches the time tenfold.
func TestNotificationAttention_ReadsTheTableOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, seed string
	}{
		// 3k problems across 100 projects, each closed by a later row a
		// scattered distance away; every 10th pair is a multi-target alert
		// and its all-clear. One more is still open.
		{"closed problems", `
		INSERT INTO "NotificationEvent" ("type","title","severity","project","service","extra")
		SELECT t.type, t.title, t.sev, 'proj' || (i % 100), 'svc' || ((i / 100) % 5), t.extra
		FROM generate_series(1, 3000) i
		CROSS JOIN LATERAL (VALUES
		  (1, CASE WHEN i % 10 = 0 THEN 'alert.fired' ELSE 'pod.crashed' END, 'problem', 'error',
		      CASE WHEN i % 10 = 0 THEN json_build_object('rule_id', 'r' || (i % 7), 'targets', 'svc' || ((i / 100) % 5) || ',other')::text
		           ELSE json_build_object('env', 'production')::text END),
		  (2, CASE WHEN i % 10 = 0 THEN 'alert.fired' ELSE 'pod.recovered' END, 'closer', 'info',
		      CASE WHEN i % 10 = 0 THEN json_build_object('rule_id', 'r' || (i % 7), 'state', 'resolved', 'targets', 'svc' || ((i / 100) % 5) || ',other')::text
		           ELSE json_build_object('env', 'production')::text END)
		) AS t(ord, type, title, sev, extra)
		ORDER BY i + CASE WHEN t.ord = 2 THEN (i * 7919) % 3000 ELSE 0 END, t.ord`},
		// 20 rules with 2.5k fires and their all-clears: full, partial,
		// partial for one of two targets, none.
		{"alerts of a rule", `
	INSERT INTO "NotificationEvent" ("type","title","severity","project","service","extra")
	SELECT type, title, sev, proj, svc, extra FROM (
	  -- alert fires + resolves
	  SELECT pos, type, title, sev, proj, svc, extra FROM (
	    SELECT i, (i/7) % 20 AS v,
	      CASE WHEN i % 3 = 0 THEN 'svcA,svcB' ELSE 'svc' || (i % 5) END AS tg,
	      'proj' || (i % 100) AS proj, 'r' || (i % 20) AS rule
	    FROM generate_series(1, 2500) i
	  ) a CROSS JOIN LATERAL (VALUES
	    (i * 10, 'alert.fired', 'fire', 'error', proj, NULL::text,
	      CASE WHEN v = 19 THEN json_build_object('rule_id', rule, 'kind', 'k')::text
	           ELSE json_build_object('rule_id', rule, 'kind', 'k', 'targets', tg)::text END),
	    (CASE WHEN v = 18 THEN NULL ELSE i * 10 + ((i * 7919) % 400) * 10 + 5 END, 'alert.fired', 'resolve', 'info', proj, NULL::text,
	      CASE WHEN v = 16 THEN json_build_object('rule_id', rule, 'kind', 'k', 'state', 'resolved', 'partial', 'true', 'targets', tg)::text
	           WHEN v = 17 THEN json_build_object('rule_id', rule, 'kind', 'k', 'state', 'resolved', 'partial', 'true', 'targets', split_part(tg, ',', 1))::text
	           ELSE json_build_object('rule_id', rule, 'kind', 'k', 'state', 'resolved')::text END)
	  ) AS r(pos, type, title, sev, proj2, svc, extra)
	  WHERE pos IS NOT NULL
	  UNION ALL
	  SELECT pos, type, title, sev, 'proj' || (j % 100), 'svc' || (j % 5), json_build_object('env', 'production')::text
	  FROM generate_series(1, 2000) j CROSS JOIN LATERAL (VALUES
	    (j * 35 + 3, 'pod.crashed', 'crash', 'error'),
	    (CASE WHEN j % 50 = 0 THEN NULL ELSE j * 35 + 3 + ((j * 104729) % 600) * 10 END, 'pod.recovered', 'rec', 'info')
	  ) AS c(pos, type, title, sev)
	  WHERE pos IS NOT NULL
	  UNION ALL
	  SELECT k * 5 + 1, 'build.succeeded', 'ok', 'info', 'proj' || (k % 100), 'svc' || (k % 5), ''
	  FROM generate_series(1, 5000) k
	) all_rows ORDER BY pos`},
		// 500 failures and 200 successes a project. The successes come last
		// and cover every service, run command and addon but the 9th.
		{"outcomes", `
		INSERT INTO "NotificationEvent" ("type","title","severity","project","service","extra")
		SELECT CASE i % 3 WHEN 0 THEN 'build' WHEN 1 THEN 'run' ELSE 'backup' END || CASE WHEN good THEN '.succeeded' ELSE '.failed' END,
			't', CASE WHEN good THEN 'info' ELSE 'error' END, 'proj' || p, CASE WHEN i % 3 = 2 THEN '' ELSE 'svc' || n END,
			CASE i % 3 WHEN 0 THEN json_build_object('env', 'production')
				WHEN 1 THEN json_build_object('env', 'production', 'command', 'task ' || n)
				ELSE json_build_object('kind', 'addon', 'addon', 'db' || n) END::text
		FROM (
			SELECT FALSE AS good, p, i, (i / 3) % 10 AS n FROM generate_series(1, 500) i, generate_series(1, 20) p
			UNION ALL
			SELECT TRUE, p, i, (i / 3) % 9 FROM generate_series(1, 200) i, generate_series(1, 20) p
		) s ORDER BY good, i, p`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := openTestDB(t)
			ctx := context.Background()
			if _, err := d.ExecContext(ctx, tc.seed); err != nil {
				t.Fatal(err)
			}
			if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "pod.crashed", Title: "still down", Severity: "error", Project: "other", Service: "svc1"}); err != nil {
				t.Fatal(err)
			}
			if _, err := d.ExecContext(ctx, `ANALYZE "NotificationEvent"`); err != nil {
				t.Fatal(err)
			}
			count := `SELECT COUNT(*) FROM "NotificationEvent" WHERE ` + attentionPredicate
			var got, pages int
			if err := d.QueryRowContext(ctx, `SELECT (`+count+`), relpages FROM pg_class WHERE oid = '"NotificationEvent"'::regclass`).Scan(&got, &pages); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "closed problems":
				if got != 1 {
					t.Errorf("open = %d, want only the crash", got)
				}
			case "outcomes":
				var want int
				if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM "NotificationEvent"
					WHERE "severity" = 'error' AND ("service" = 'svc9' OR 'db9' = substring("extra" from 'db[0-9]'))`).Scan(&want); err != nil {
					t.Fatal(err)
				}
				if want == 0 || got != want+1 {
					t.Errorf("open = %d, want %d", got, want+1)
				}
			}
			var raw []byte
			if err := d.QueryRowContext(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+count).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var plan []struct {
				Plan struct {
					Hit  int `json:"Shared Hit Blocks"`
					Read int `json:"Shared Read Blocks"`
				}
			}
			if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 {
				t.Fatalf("plan: %v\n%s", err, raw)
			}
			if read := plan[0].Plan.Hit + plan[0].Plan.Read; read == 0 || read > 4*pages {
				t.Errorf("counting read %d pages of a table of %d; it should pass over it twice", read, pages)
			}
		})
	}
}
