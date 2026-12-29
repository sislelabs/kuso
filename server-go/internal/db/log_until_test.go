package db

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// A search over a past window must not walk every newer row (scale-1):
// ORDER BY id DESC with only `ts < until` reads the whole newer part of
// the table before the first match.
func TestLogDB_SearchLogsUntilSkipsNewerRows(t *testing.T) {
	t.Parallel()
	d := openTestDB(t).AsLogDB()
	ctx := context.Background()
	base := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	const total, older = 20000, 5000
	for start := 0; start < total; start += 2000 {
		lines := make([]LogLine, 0, 2000)
		for i := start; i < start+2000; i++ {
			lines = append(lines, LogLine{Ts: base.Add(time.Duration(i) * time.Second), Pod: "p", Project: "alpha", Service: "web", Env: "production", Line: fmt.Sprintf("line %05d", i)})
		}
		if err := d.InsertLogLines(ctx, lines); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ExecContext(ctx, `ANALYZE "LogLine"`); err != nil {
		t.Fatal(err)
	}
	req := SearchLogsRequest{Project: "alpha", Since: base, Until: base.Add(older * time.Second), Limit: 50}

	got, err := d.SearchLogs(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 50 || got[0].Line != fmt.Sprintf("line %05d", older-1) {
		t.Fatalf("got %d rows, first %+v; want 50 rows from line %05d down", len(got), got, older-1)
	}

	query, args := searchLogsQuery(req, nil, req.Limit)
	var plan string
	if err := d.QueryRowContext(ctx, `EXPLAIN (ANALYZE, FORMAT JSON) `+query, args...).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	var nodes []map[string]any
	if err := json.Unmarshal([]byte(plan), &nodes); err != nil {
		t.Fatal(err)
	}
	if removed := rowsRemovedByFilter(nodes[0]["Plan"]); removed > total/10 {
		t.Errorf("the search read and dropped %d rows newer than its window (of %d)", removed, total-older)
	}
}

func rowsRemovedByFilter(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		if r, ok := x["Rows Removed by Filter"].(float64); ok {
			n += int(r)
		}
		for _, c := range x {
			n += rowsRemovedByFilter(c)
		}
	case []any:
		for _, c := range x {
			n += rowsRemovedByFilter(c)
		}
	}
	return n
}

// Concurrent flushes commit slightly out of ts order. A line stamped
// before until that lands after lines stamped just past it is still found.
func TestLogDB_SearchLogsUntilKeepsLateRows(t *testing.T) {
	t.Parallel()
	d := openTestDB(t).AsLogDB()
	ctx := context.Background()
	until := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	line := func(at time.Duration, text string) LogLine {
		return LogLine{Ts: until.Add(at), Pod: "p", Project: "alpha", Service: "web", Env: "production", Line: text}
	}
	for _, batch := range [][]LogLine{
		{line(-time.Minute, "early"), line(time.Minute, "just after")},
		{line(-30*time.Second, "late")},
		{line(10*time.Minute, "well after")},
	} {
		if err := d.InsertLogLines(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.SearchLogs(ctx, SearchLogsRequest{Project: "alpha", Until: until, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range got {
		lines = append(lines, l.Line)
	}
	if fmt.Sprint(lines) != "[late early]" {
		t.Errorf("lines before until = %v, want [late early]", lines)
	}
}
