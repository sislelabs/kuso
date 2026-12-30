package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

// TestLogDB_InsertSearch round-trips a log line through the v0.9
// Postgres-backed LogDB. FTS5 was dropped — search is now ILIKE so
// the query path is shorter; the contract (filter by project/service,
// match by substring) is unchanged.
func TestLogDB_InsertSearch(t *testing.T) {
	t.Parallel()
	d := openTestDB(t).AsLogDB()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := d.InsertLogLines(ctx, []LogLine{
		{Ts: now, Pod: "pod-a", Project: "alpha", Service: "web", Env: "production", Line: "boot complete"},
		{Ts: now, Pod: "pod-a", Project: "alpha", Service: "web", Env: "production", Line: "request 200 OK"},
	}); err != nil {
		t.Fatalf("InsertLogLines: %v", err)
	}

	rows, err := d.SearchLogs(ctx, SearchLogsRequest{Project: "alpha", Service: "web", Query: "boot"})
	if err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	if len(rows) != 1 || rows[0].Line != "boot complete" {
		t.Errorf("SearchLogs: got %+v", rows)
	}

	rows, err = d.SearchLogs(ctx, SearchLogsRequest{Project: "alpha", Service: "web"})
	if err != nil {
		t.Fatalf("SearchLogs metadata: %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("SearchLogs metadata: got %d, want 2", len(rows))
	}

	n, err := d.CountLogMatches(ctx, "alpha", "web", "", "request", time.Time{})
	if err != nil {
		t.Fatalf("CountLogMatches: %v", err)
	}
	if n != 1 {
		t.Errorf("CountLogMatches: got %d, want 1", n)
	}

	deleted, err := d.PruneLogsOlderThan(ctx, now.Add(time.Second))
	if err != nil {
		t.Fatalf("PruneLogsOlderThan: %v", err)
	}
	if deleted != 2 {
		t.Errorf("PruneLogsOlderThan: deleted %d, want 2", deleted)
	}
}

// SCL-4: a 1-2 character query can't use the trigram index and was a
// full-table seq scan; anything slow is cut off server-side; alert
// counts stop at the cap.
func TestLogDB_SearchBounds(t *testing.T) {
	d := openTestDB(t).AsLogDB()
	ctx := context.Background()
	if _, err := d.SearchLogs(ctx, SearchLogsRequest{Project: "alpha", Query: " ab "}); !errors.Is(err, ErrLogQueryTooShort) {
		t.Fatalf("2-char query: got %v, want ErrLogQueryTooShort", err)
	}

	prevTimeout := logQueryTimeout
	logQueryTimeout = "50ms"
	err := d.withLogQueryTimeout(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `SELECT pg_sleep(1)`)
		return err
	})
	logQueryTimeout = prevTimeout
	if !errors.Is(err, ErrLogSearchTooBroad) {
		t.Fatalf("slow query: got %v, want ErrLogSearchTooBroad", err)
	}

	now := time.Now().UTC()
	lines := make([]LogLine, 5)
	for i := range lines {
		lines[i] = LogLine{Ts: now, Pod: "p", Project: "alpha", Service: "web", Line: "error here"}
	}
	if err := d.InsertLogLines(ctx, lines); err != nil {
		t.Fatal(err)
	}
	prevCap := logCountCap
	logCountCap = 3
	defer func() { logCountCap = prevCap }()
	n, err := d.CountLogMatches(ctx, "alpha", "web", "", "error", time.Time{})
	if err != nil || n != 3 || !LogCountCapped(n) {
		t.Fatalf("capped count: n=%d err=%v, want 3 and capped", n, err)
	}
}

func TestLogDB_LatestPodLogTs(t *testing.T) {
	t.Parallel()
	d := openTestDB(t).AsLogDB()
	ctx := context.Background()
	base := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	if err := d.InsertLogLines(ctx, []LogLine{
		{Ts: base, Pod: "pod-a", Project: "alpha", Service: "web", Line: "1"},
		{Ts: base.Add(5 * time.Second), Pod: "pod-a", Project: "alpha", Service: "web", Line: "2"},
		{Ts: base.Add(9 * time.Second), Pod: "pod-b", Project: "alpha", Service: "web", Line: "3"},
	}); err != nil {
		t.Fatalf("InsertLogLines: %v", err)
	}
	got, err := d.LatestPodLogTs(ctx, "alpha", "web", "pod-a", base.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(base.Add(5 * time.Second)) {
		t.Fatalf("pod-a latest = %v, want %v", got, base.Add(5*time.Second))
	}
	got, err = d.LatestPodLogTs(ctx, "alpha", "web", "pod-c", base.Add(-time.Hour))
	if err != nil || !got.IsZero() {
		t.Fatalf("unknown pod = %v, %v; want zero, nil", got, err)
	}
}

// TestLogDB_SearchLogsPaging covers scrollback past the first page.
// SearchLogs returns newest-first with no cursor, so the UI could only
// ever show the most recent page (200 lines) and "scroll to the start
// of the logs" was impossible. BeforeID is a keyset cursor: it pages on
// the primary key rather than OFFSET, so concurrent inserts at the head
// can't shift rows across a page boundary and duplicate or skip lines.
func TestLogDB_SearchLogsPaging(t *testing.T) {
	t.Parallel()
	d := openTestDB(t).AsLogDB()
	ctx := context.Background()
	now := time.Now().UTC()

	lines := make([]LogLine, 0, 25)
	for i := 0; i < 25; i++ {
		lines = append(lines, LogLine{
			Ts: now.Add(time.Duration(i) * time.Second), Pod: "pod-a",
			Project: "alpha", Service: "web", Env: "production",
			Line: fmt.Sprintf("line %02d", i),
		})
	}
	if err := d.InsertLogLines(ctx, lines); err != nil {
		t.Fatalf("InsertLogLines: %v", err)
	}

	page1, err := d.SearchLogs(ctx, SearchLogsRequest{Project: "alpha", Service: "web", Limit: 10})
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	if len(page1) != 10 {
		t.Fatalf("page1: got %d rows, want 10", len(page1))
	}
	if page1[0].Line != "line 24" {
		t.Errorf("page1 newest-first broken: got %q, want %q", page1[0].Line, "line 24")
	}

	// Walk backwards through every page via the cursor.
	seen := map[string]bool{}
	for _, r := range page1 {
		seen[r.Line] = true
	}
	cursor := page1[len(page1)-1].ID
	for pages := 0; pages < 10; pages++ {
		next, err := d.SearchLogs(ctx, SearchLogsRequest{
			Project: "alpha", Service: "web", Limit: 10, BeforeID: cursor,
		})
		if err != nil {
			t.Fatalf("page after %d: %v", cursor, err)
		}
		if len(next) == 0 {
			break
		}
		for _, r := range next {
			if seen[r.Line] {
				t.Errorf("duplicate row across pages: %q", r.Line)
			}
			seen[r.Line] = true
		}
		if next[len(next)-1].ID >= cursor {
			t.Fatalf("cursor did not advance: %d >= %d", next[len(next)-1].ID, cursor)
		}
		cursor = next[len(next)-1].ID
	}

	// Paging must reach the very first line, which is the whole point.
	if len(seen) != 25 {
		t.Errorf("paged %d distinct lines, want 25 (cannot scroll to start)", len(seen))
	}
	if !seen["line 00"] {
		t.Error("never reached the oldest line; scrollback is still truncated")
	}

	// A cursor must not silently widen the page past the clamp.
	big, err := d.SearchLogs(ctx, SearchLogsRequest{Project: "alpha", Service: "web", Limit: 10_000})
	if err != nil {
		t.Fatalf("clamp: %v", err)
	}
	if len(big) != 25 {
		t.Errorf("clamp: got %d, want all 25", len(big))
	}
}

// Several search texts are ORed, each escaped like a single one.
func TestLogDB_SearchAnyOfTerms(t *testing.T) {
	t.Parallel()
	d := openTestDB(t).AsLogDB()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := d.InsertLogLines(ctx, []LogLine{
		{Ts: now, Pod: "p", Project: "alpha", Service: "web", Line: "cron/export started"},
		{Ts: now, Pod: "p", Project: "alpha", Service: "web", Line: "OOMKilled"},
		{Ts: now, Pod: "p", Project: "alpha", Service: "web", Line: "request 200 OK"},
		{Ts: now, Pod: "p", Project: "alpha", Service: "web", Line: "100x done"},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := d.SearchLogs(ctx, SearchLogsRequest{Project: "alpha", Queries: []string{"cron/export", "oomkilled", "100%"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.Line)
	}
	if len(got) != 2 || !slices.Contains(got, "cron/export started") || !slices.Contains(got, "OOMKilled") {
		t.Fatalf("want the cron and OOM lines, got %q", got)
	}
	// The project filter still applies to every ORed term.
	if rows, err := d.SearchLogs(ctx, SearchLogsRequest{Project: "beta", Queries: []string{"cron/export", "OOMKilled"}}); err != nil || len(rows) != 0 {
		t.Fatalf("other project: %v %v", rows, err)
	}
	if _, err := d.SearchLogs(ctx, SearchLogsRequest{Queries: []string{"okay", "ab"}}); !errors.Is(err, ErrLogQueryTooShort) {
		t.Fatalf("short second term: %v", err)
	}
	many := make([]string, MaxLogQueryTerms+1)
	for i := range many {
		many[i] = fmt.Sprintf("term-%d", i)
	}
	if _, err := d.SearchLogs(ctx, SearchLogsRequest{Queries: many}); !errors.Is(err, ErrLogTooManyTerms) {
		t.Fatalf("too many terms: %v", err)
	}
}
