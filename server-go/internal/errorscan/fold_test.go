package errorscan

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"kuso/server/internal/db"
)

func insertLines(t *testing.T, d *db.DB, pod string, at func(i int) time.Time, n int, line func(i int) string) {
	t.Helper()
	tx, err := d.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if _, err := tx.Exec(`INSERT INTO "LogLine" (ts, pod, project, service, env, line) VALUES ($1, $2, 'p', 'p-web', 'production', $3)`,
			at(i), pod, line(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func errorRows(t *testing.T, d *db.DB) (rows, occurrences int) {
	t.Helper()
	if err := d.DB.QueryRow(`SELECT count(*), COALESCE(SUM("count"), 0) FROM "ErrorEvent"`).Scan(&rows, &occurrences); err != nil {
		t.Fatal(err)
	}
	return rows, occurrences
}

// SC-3: 30,000 identical error lines were 29,999 rows (~20 MB), 6.5 GiB a
// day from one service. They must cost rows per minute, and still count.
func TestScan_FoldsALoopingErrorPerMinute(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	start := time.Now().UTC().Add(-30 * time.Minute).Truncate(time.Minute)
	const n = 400
	step := 2 * time.Minute / n
	insertLines(t, d, "web-1", func(i int) time.Time { return start.Add(time.Duration(i) * step) }, n, func(i int) string {
		return fmt.Sprintf(`{"level":"error","msg":"charge failed","order":%d,"token":"%x"}`, i, i*7919)
	})
	// 40 batches per minute: one error must not use up the row cap of 30.
	s := &Scanner{DB: d, Logger: slog.Default(), BatchSize: 5, MaxBatchesPerTick: 400}
	s.tick(ctx)
	rows, occ := errorRows(t, d)
	if rows > 3 || occ != n {
		t.Fatalf("rows = %d, occurrences = %d; want at most 3 rows for %d", rows, occ, n)
	}
	groups, err := d.ListErrorGroups(ctx, "p", "p-web", "", start.Add(-time.Hour), 10, 0)
	if err != nil || len(groups) != 1 || groups[0].Count != n {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	sum, err := d.SummarizeErrors(ctx, []string{"p"}, "", start.Add(-time.Hour), nil)
	if err != nil || len(sum) != 1 || sum[0].Occurrences != n {
		t.Fatalf("summary = %+v, %v", sum, err)
	}
	det, err := d.GetErrorGroupDetail(ctx, "p", "p-web", "", groups[0].Fingerprint, start.Add(-time.Hour), time.Minute, 5)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, b := range det.Buckets {
		total += b[1]
	}
	if total != n {
		t.Fatalf("histogram counts %d of %d", total, n)
	}
}

// Messages that defeat the fingerprint must not bypass the cap.
func TestScan_CapsDistinctErrorsPerMinute(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	start := time.Now().UTC().Add(-30 * time.Minute).Truncate(time.Minute)
	const n = 500
	word := func(i int) string {
		b := []byte{}
		for v := i + 1; v > 0; v /= 20 {
			b = append(b, byte('g'+v%20))
		}
		return string(b)
	}
	insertLines(t, d, "web-1", func(i int) time.Time { return start.Add(time.Duration(i) * 110 * time.Millisecond) }, n, func(i int) string {
		return "ERROR cannot load " + word(i)
	})
	s := &Scanner{DB: d, Logger: slog.Default(), BatchSize: 500}
	s.tick(context.Background())
	rows, occ := errorRows(t, d)
	if rows != maxRowsPerMinute+1 || occ != n {
		t.Fatalf("rows = %d, occurrences = %d; want %d rows for %d", rows, occ, maxRowsPerMinute+1, n)
	}
}

// A restart re-reads the lines after the oldest held chain. The ones already
// folded into a minute row must not be counted again.
func TestScan_RestartDoesNotRecountFoldedErrors(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.Add(-20 * time.Minute)
	insertLines(t, d, "web-2", func(int) time.Time { return now }, 1, func(int) string { return "ERROR held open" })
	insertLines(t, d, "web-1", func(i int) time.Time { return old.Add(time.Duration(i) * time.Second) }, 5, func(int) string { return "ERROR boom" })
	first := &Scanner{DB: d, Logger: slog.Default(), BatchSize: 500, now: func() time.Time { return now }}
	first.tick(ctx)
	if _, occ := errorRows(t, d); occ != 5 {
		t.Fatalf("first pass recorded %d, want 5", occ)
	}
	later := now.Add(time.Minute)
	second := &Scanner{DB: d, Logger: slog.Default(), BatchSize: 500, now: func() time.Time { return later }}
	second.tick(ctx)
	if _, occ := errorRows(t, d); occ != 6 {
		t.Fatalf("after the restart %d occurrences, want 6 (5 + the held one)", occ)
	}
}
