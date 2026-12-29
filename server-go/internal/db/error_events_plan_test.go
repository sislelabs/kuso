package db

import (
	"context"
	"strings"
	"testing"
)

// The planner may turn a plain NOT EXISTS into a hash anti-join on pod,
// quadratic in the errors per pod; it must stay a per-row probe.
func TestHideSplitContinuationIsNotAnAntiJoin(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	rows, err := d.QueryContext(context.Background(), `EXPLAIN SELECT 1 FROM "ErrorEvent" e
		WHERE project = 'p' AND service = 'p-s' AND `+hideSplitContinuation)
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
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan.String(), "Anti Join") || !strings.Contains(plan.String(), "SubPlan") {
		t.Fatalf("plan:\n%s", plan.String())
	}
}
