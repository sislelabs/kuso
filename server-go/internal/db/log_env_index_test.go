package db

import (
	"context"
	"strings"
	"testing"
)

// A quiet env of a busy service must be found through an index on env,
// not by reading every line of the service.
func TestLogSearchEnvFilterUsesEnvIndex(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if err := d.BuildDeferredIndexes(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO "LogLine"(ts,pod,project,service,env,line)
		SELECT now(), 'pod', 'p', 'p-s', CASE WHEN i < 3 THEN 'staging' ELSE 'production' END, 'line ' || i
		FROM generate_series(1, 20000) i`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `ANALYZE "LogLine"`); err != nil {
		t.Fatal(err)
	}
	rows, err := d.QueryContext(ctx, `EXPLAIN SELECT id FROM "LogLine"
		WHERE project = 'p' AND service = 'p-s' AND env = 'staging' ORDER BY id DESC LIMIT 200`)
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
	if !strings.Contains(plan.String(), "LogLine_project_service_env_id_idx") {
		t.Fatalf("plan:\n%s", plan.String())
	}
}
