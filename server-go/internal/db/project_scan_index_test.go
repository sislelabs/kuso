package db

import (
	"context"
	"strings"
	"testing"
)

func explain(t *testing.T, d *DB, query string) string {
	t.Helper()
	rows, err := d.QueryContext(context.Background(), `EXPLAIN `+query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line + "\n")
	}
	return plan.String()
}

// SCL-1, SCL-2: a whole quiet project's logs and requests, and the builds
// of a time window, are found through an index, not by reading the table.
func TestProjectWideSearchesUseAnIndex(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if err := d.BuildDeferredIndexes(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO "LogLine"(ts,pod,project,service,env,line)
		 SELECT now(), 'pod', CASE WHEN i < 3 THEN 'quiet' ELSE 'busy' END, 's', 'production', 'line ' || i
		 FROM generate_series(1, 20000) i`,
		`INSERT INTO "HttpRequest"("ts","project","service","env","pod","host","method","path","status","durationMs","bytes","sampled")
		 SELECT now(), CASE WHEN i < 3 THEN 'quiet' ELSE 'busy' END, 's', 'production', 'pod', 'h', 'GET', '/', 200, 1, 1, false
		 FROM generate_series(1, 20000) i`,
		`INSERT INTO "BuildRecord"("buildName","project","service","status","createdAt")
		 SELECT 'b' || i, 'p', 's', 'succeeded', now() - (i || ' minutes')::interval
		 FROM generate_series(1, 20000) i`,
		`INSERT INTO "ErrorEvent"("project","service","fingerprint","message","ts")
		 SELECT 'p', 'p-s', CASE WHEN i > 19990 THEN 'quiet' ELSE 'loop' END, 'm', now() - (i || ' seconds')::interval FROM generate_series(1, 20000) i`,
		`ANALYZE "ErrorEvent"`, `ANALYZE "LogLine"`, `ANALYZE "HttpRequest"`, `ANALYZE "BuildRecord"`,
	} {
		if _, err := d.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for query, index := range map[string]string{
		`SELECT id FROM "LogLine" WHERE project = 'quiet' ORDER BY id DESC LIMIT 200`:                                                                          "LogLine_project_id_idx",
		`SELECT "id" FROM "HttpRequest" WHERE "project" = 'quiet' ORDER BY "ts" DESC, "id" DESC LIMIT 200`:                                                     "HttpRequest_project_ts_idx",
		`SELECT "id" FROM "HttpRequest" WHERE "project" = 'busy' AND "service" = 's' AND "status" BETWEEN 500 AND 599 ORDER BY "ts" DESC, "id" DESC LIMIT 200`: "HttpRequest_project_ts_errors_idx",
		`SELECT "pod" FROM "ErrorEvent" WHERE project = 'p' AND service = 'p-s' AND fingerprint = 'quiet' ORDER BY ts DESC LIMIT 1`:                            "ErrorEvent_fingerprint_ts_idx",
		`SELECT "buildName" FROM "BuildRecord" WHERE "createdAt" >= now() - interval '1 hour'`:                                                                 "BuildRecord_createdAt_idx",
	} {
		if plan := explain(t, d, query); !strings.Contains(plan, index) {
			t.Errorf("%s does not use %s:\n%s", query, index, plan)
		}
	}
}
