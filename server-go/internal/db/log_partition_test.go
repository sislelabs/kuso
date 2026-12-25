package db

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// TestDayPartitionEnd pins the partition-name → end-of-day parser
// the prune path uses to decide what to drop. Names that don't
// match the convention must return ok=false so we never DROP
// something we don't fully recognise (e.g. a manual fold-in
// partition with a different naming scheme).
func TestDayPartitionEnd(t *testing.T) {
	cases := []struct {
		name   string
		want   string // ISO date, empty when ok=false
		wantOk bool
	}{
		{"LogLine_2026_05_18", "2026-05-19T00:00:00Z", true},
		{"LogLine_2026_01_01", "2026-01-02T00:00:00Z", true},
		{"LogLine_2026_12_31", "2027-01-01T00:00:00Z", true},
		// Leap day — Postgres accepts these as range bounds; the
		// parser must too.
		{"LogLine_2024_02_29", "2024-03-01T00:00:00Z", true},
		// Off-convention names: refuse to interpret.
		{"LogLine_legacy", "", false},
		{"LogLine_2026_05", "", false},
		{"LogLine_2026-05-18", "", false},
		{"BuildLog_2026_05_18", "", false},
		{"LogLine_", "", false},
		{"", "", false},
		// Malformed date components: don't drop on these.
		{"LogLine_abcd_ef_gh", "", false},
		{"LogLine_2026_13_01", "", false}, // month 13
		{"LogLine_2026_02_30", "", false}, // feb 30 doesn't exist
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			end, ok := dayPartitionEnd(tc.name)
			if ok != tc.wantOk {
				t.Fatalf("dayPartitionEnd(%q) ok = %v, want %v", tc.name, ok, tc.wantOk)
			}
			if !ok {
				return
			}
			want, err := time.Parse(time.RFC3339, tc.want)
			if err != nil {
				t.Fatalf("parse want: %v", err)
			}
			if !end.Equal(want) {
				t.Errorf("dayPartitionEnd(%q) = %v, want %v", tc.name, end, want)
			}
		})
	}
}

// TestLogPartitions_Unpartitioned covers a fresh install, where LogLine
// is a regular table per schema.sql. DB-dependent — skips when
// KUSO_TEST_PG_DSN isn't set.
func TestLogPartitions_Unpartitioned(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	// The catalog query returns Partitioned=false on a fresh install.
	t.Run("StateNotPartitioned", func(t *testing.T) {
		st, err := d.LogPartitionState(ctx)
		if err != nil {
			t.Fatalf("LogPartitionState: %v", err)
		}
		if st.Partitioned {
			t.Errorf("fresh install should report Partitioned=false")
		}
		if st.PartitionCount != 0 {
			t.Errorf("Partitioned=false implies PartitionCount=0, got %d", st.PartitionCount)
		}
	})

	// Guards the callsite in the daily cleanup tick: every install calls
	// Ensure* unconditionally, and it must no-op cleanly when the table is
	// a regular (non-partitioned) one. Otherwise the daily tick errors
	// every 24h on default installs.
	t.Run("EnsureIsNoOp", func(t *testing.T) {
		if err := d.EnsureLogPartitionForDay(ctx, time.Now()); err != nil {
			t.Fatalf("EnsureLogPartitionForDay on unpartitioned table: %v", err)
		}
		if err := d.EnsureLogPartitionWindow(ctx, time.Now(), 3); err != nil {
			t.Fatalf("EnsureLogPartitionWindow on unpartitioned table: %v", err)
		}
	})

	// Same for the prune path: PruneLogPartitionsBefore must return
	// (0, nil) on regular tables so the daily cleanup's chunked-DELETE
	// fallback still runs without false errors in the log.
	t.Run("PruneIsNoOp", func(t *testing.T) {
		n, err := d.PruneLogPartitionsBefore(ctx, time.Now().Add(-30*24*time.Hour))
		if err != nil {
			t.Fatalf("PruneLogPartitionsBefore on unpartitioned table: %v", err)
		}
		if n != 0 {
			t.Errorf("dropped %d partitions on a non-partitioned table, want 0", n)
		}
	})
}

// TestMigrateLogLineToPartitioned_HappyPath exercises the full
// migration: seed legacy rows, run the migration, verify state
// transitions to partitioned and the data survives.
//
// DB-dependent — skips when KUSO_TEST_PG_DSN isn't set. Heavy by
// design (creates child partitions, copies data) so it doubles as
// a smoke test for the partition machinery.
func TestMigrateLogLineToPartitioned_HappyPath(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	t.Cleanup(func() { restoreUnpartitionedLogLine(t, d) })

	// Seed a handful of rows spanning two days so the migration
	// has to provision multiple partitions.
	yesterday := time.Now().Add(-24 * time.Hour)
	today := time.Now()
	logDB := d.AsLogDB()
	if err := logDB.InsertLogLines(ctx, []LogLine{
		{Ts: yesterday, Pod: "p1", Project: "alpha", Service: "web", Env: "production", Line: "hello"},
		{Ts: today, Pod: "p1", Project: "alpha", Service: "web", Env: "production", Line: "world"},
	}); err != nil {
		t.Fatalf("seed legacy rows: %v", err)
	}

	// Migrate.
	if err := d.MigrateLogLineToPartitioned(ctx, slog.Default()); err != nil {
		t.Fatalf("MigrateLogLineToPartitioned: %v", err)
	}

	// State should now be partitioned with at least 2 daily partitions
	// (for the rows we seeded) + the future window (3 more days).
	st, err := d.LogPartitionState(ctx)
	if err != nil {
		t.Fatalf("LogPartitionState: %v", err)
	}
	if !st.Partitioned {
		t.Fatal("LogLine should be partitioned after migration")
	}
	if st.PartitionCount < 2 {
		t.Errorf("expected at least 2 partitions, got %d", st.PartitionCount)
	}

	// Data should have survived. Querying the partitioned parent
	// transparently fans out across children.
	var rowCount int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM "LogLine"`).Scan(&rowCount); err != nil {
		t.Fatalf("count after migration: %v", err)
	}
	if rowCount != 2 {
		t.Errorf("row count after migration = %d, want 2", rowCount)
	}

	// The deferred indexes must survive the cutover.
	for _, ix := range deferredIndexes {
		var n int
		if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_indexes WHERE indexname = $1`, ix.name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			t.Errorf("%s lost in the migration", ix.name)
		}
	}
	// A line shipped after the cutover must get an id above every
	// copied one.
	if err := logDB.InsertLogLines(ctx, []LogLine{{Ts: today, Pod: "p1", Project: "alpha", Service: "web", Line: "after"}}); err != nil {
		t.Fatal(err)
	}
	var dupIDs int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) - COUNT(DISTINCT "id") FROM "LogLine"`).Scan(&dupIDs); err != nil {
		t.Fatal(err)
	}
	if dupIDs != 0 {
		t.Errorf("%d duplicate ids after migration", dupIDs)
	}

	// A second migration call should be a no-op (already partitioned).
	if err := d.MigrateLogLineToPartitioned(ctx, slog.Default()); err != nil {
		t.Fatalf("second MigrateLogLineToPartitioned: %v", err)
	}
}

// restoreUnpartitionedLogLine puts LogLine back to its fresh-install
// shape (plain table from schema.sql plus the deferred indexes) so the
// NotPartitioned tests pass on the next run against the same database.
func restoreUnpartitionedLogLine(t *testing.T, d *DB) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		`DROP TABLE IF EXISTS "LogLine" CASCADE`,
		`DROP TABLE IF EXISTS "LogLine_legacy" CASCADE`,
	} {
		if _, err := d.ExecContext(ctx, stmt); err != nil {
			t.Errorf("restore LogLine: %s: %v", stmt, err)
			return
		}
	}
	if err := d.applySchema(); err != nil {
		t.Errorf("restore LogLine: applySchema: %v", err)
		return
	}
	if err := d.BuildDeferredIndexes(ctx, nil); err != nil {
		t.Errorf("restore LogLine: deferred indexes: %v", err)
	}
}

// stopHandler cancels a migration once it has copied its first batch.
type stopHandler struct {
	slog.Handler
	stop func()
}

func (h stopHandler) Handle(ctx context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "copy progress") {
		h.stop()
	}
	return h.Handler.Handle(ctx, r)
}

func seedLogLines(t *testing.T, d *DB, table string, n int) {
	t.Helper()
	if _, err := d.ExecContext(context.Background(), fmt.Sprintf(`INSERT INTO %q ("ts","pod","project","service","env","line")
		SELECT now() - interval '3 days' + g * interval '1 second', 'p', 'alpha', 'web', 'production', 'l' || g FROM generate_series(1, %d) g`, table, n)); err != nil {
		t.Fatal(err)
	}
}

func countLogLines(t *testing.T, d *DB) (rows, distinctLines int) {
	t.Helper()
	if err := d.QueryRowContext(context.Background(), `SELECT COUNT(*), COUNT(DISTINCT "line") FROM "LogLine"`).Scan(&rows, &distinctLines); err != nil {
		t.Fatal(err)
	}
	return rows, distinctLines
}

func TestMigrateLogLineToPartitioned_ResumesAnInterruptedCopy(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { restoreUnpartitionedLogLine(t, d) })
	restoreUnpartitionedLogLine(t, d)
	const n = 150_000
	seedLogLines(t, d, "LogLine", n)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := d.MigrateLogLineToPartitioned(ctx, slog.New(stopHandler{slog.Default().Handler(), cancel})); err == nil {
		t.Fatal("the interrupted migration reported success")
	}
	st, err := d.LogPartitionState(context.Background())
	if err != nil || !st.Partitioned || !st.CopyPending {
		t.Fatalf("state after the interruption = %+v, %v", st, err)
	}
	if rows, _ := countLogLines(t, d); rows == 0 || rows >= n {
		t.Fatalf("%d of %d lines copied, want a partial copy", rows, n)
	}
	if err := d.AsLogDB().InsertLogLines(context.Background(), []LogLine{{Ts: time.Now(), Pod: "p", Project: "alpha", Service: "web", Line: "meanwhile"}}); err != nil {
		t.Fatal(err)
	}

	if err := d.MigrateLogLineToPartitioned(context.Background(), slog.Default()); err != nil {
		t.Fatal(err)
	}
	if rows, lines := countLogLines(t, d); rows != n+1 || lines != n+1 {
		t.Fatalf("after the resume: %d rows, %d distinct lines, want %d of each", rows, lines, n+1)
	}
	if st, err := d.LogPartitionState(context.Background()); err != nil || st.CopyPending {
		t.Fatalf("state after the resume = %+v, %v", st, err)
	}
	var newest string
	if err := d.QueryRowContext(context.Background(), `SELECT "line" FROM "LogLine" ORDER BY "id" DESC LIMIT 1`).Scan(&newest); err != nil || newest != "meanwhile" {
		t.Fatalf("highest id is %q (%v), want the line written during the copy", newest, err)
	}
}

// An older server that died between its rename and its create left a regular
// LogLine, made by the next boot, beside the legacy one.
func TestMigrateLogLineToPartitioned_RenamedButNotCreated(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { restoreUnpartitionedLogLine(t, d) })
	restoreUnpartitionedLogLine(t, d)
	seedLogLines(t, d, "LogLine", 100)
	if _, err := d.ExecContext(context.Background(), `ALTER TABLE "LogLine" RENAME TO "LogLine_legacy"`); err != nil {
		t.Fatal(err)
	}
	if err := d.applySchema(); err != nil {
		t.Fatal(err)
	}
	if err := d.AsLogDB().InsertLogLines(context.Background(), []LogLine{{Ts: time.Now(), Pod: "p", Project: "alpha", Service: "web", Line: "after"}}); err != nil {
		t.Fatal(err)
	}
	if err := d.MigrateLogLineToPartitioned(context.Background(), slog.Default()); err != nil {
		t.Fatal(err)
	}
	if rows, lines := countLogLines(t, d); rows != 101 || lines != 101 {
		t.Fatalf("%d rows, %d distinct lines, want 101", rows, lines)
	}
	if st, err := d.LogPartitionState(context.Background()); err != nil || !st.Partitioned || st.CopyPending {
		t.Fatalf("state = %+v, %v", st, err)
	}
}

func TestInsertLogLines_CreatesAMissingDay(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { restoreUnpartitionedLogLine(t, d) })
	restoreUnpartitionedLogLine(t, d)
	if err := d.MigrateLogLineToPartitioned(context.Background(), slog.Default()); err != nil {
		t.Fatal(err)
	}
	later := time.Now().AddDate(0, 0, 10)
	if err := d.AsLogDB().InsertLogLines(context.Background(), []LogLine{
		{Ts: later, Pod: "p", Project: "alpha", Service: "web", Line: "one"},
		{Ts: later.AddDate(0, 0, 1), Pod: "p", Project: "alpha", Service: "web", Line: "two"},
	}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := countLogLines(t, d); rows != 2 {
		t.Fatalf("stored %d of 2 lines", rows)
	}
}
