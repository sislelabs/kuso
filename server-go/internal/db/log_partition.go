// Log partitioning — declarative range partitioning on LogLine by day.
//
// Why it's separate from schema.sql: existing installs already have a
// regular (unpartitioned) LogLine table with production data. PostgreSQL
// can't ALTER a regular table to partitioned in-place; the migration
// is rename → new partitioned → copy → swap, which holds a write lock
// for the duration of the copy. On a 200 GB LogLine that's hours.
//
// So we treat partitioning as an opt-in operator choice:
//
//   - schema.sql keeps the regular LogLine table for compatibility.
//     Fresh installs land on it and stay there until they opt in.
//   - Operators set KUSO_LOG_PARTITIONING=true on a maintenance
//     window. On first boot with the flag, the migration runs:
//     rename the old table, create the partitioned replacement, copy
//     data in batches, swap. Subsequent boots see the partitioned
//     state and skip the migration, or finish an interrupted copy.
//   - Once partitioned, an EnsurePartitionForDay tick runs daily so
//     writes never hit "no partition for row".
//   - Prune switches from chunked DELETE to DROP PARTITION — O(1)
//     and lock-free vs concurrent writers.
//
// The reader side (SearchLogs, errorscan) is unchanged: a SELECT
// against a partitioned table transparently fans out across child
// partitions and returns a merged result.

package db

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// PartitionState reports whether LogLine is currently partitioned.
// Reads pg_partitioned_table — the canonical Postgres catalog for
// "is this table the parent of a partition hierarchy."
type PartitionState struct {
	Partitioned bool
	// PartitionCount counts child partitions when Partitioned=true,
	// zero otherwise. Useful for boot logging so operators see
	// "20 daily partitions" at a glance.
	PartitionCount int
	// CopyPending: "LogLine_legacy" is still there, so a migration was
	// interrupted and search misses the lines it had not copied.
	CopyPending bool
}

// LogPartitionState returns the current partition state for LogLine.
// Cheap (two small catalog reads); safe to call on every boot.
func (d *DB) LogPartitionState(ctx context.Context) (PartitionState, error) {
	var partitioned bool
	if err := d.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_partitioned_table pt
			JOIN pg_class c ON c.oid = pt.partrelid
			WHERE c.relname = 'LogLine'
		)
	`).Scan(&partitioned); err != nil {
		return PartitionState{}, fmt.Errorf("query partition state: %w", err)
	}
	var legacy bool
	if err := d.QueryRowContext(ctx, `SELECT to_regclass('"LogLine_legacy"') IS NOT NULL`).Scan(&legacy); err != nil {
		return PartitionState{}, fmt.Errorf("query legacy log table: %w", err)
	}
	if !partitioned {
		return PartitionState{CopyPending: legacy}, nil
	}
	var count int
	if err := d.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pg_inherits i
		JOIN pg_class p ON p.oid = i.inhparent
		WHERE p.relname = 'LogLine'
	`).Scan(&count); err != nil {
		return PartitionState{}, fmt.Errorf("count partitions: %w", err)
	}
	return PartitionState{Partitioned: true, PartitionCount: count, CopyPending: legacy}, nil
}

// EnsureLogPartitionForDay creates the daily partition covering the
// given timestamp (UTC). The partition name follows the convention
// `LogLine_YYYY_MM_DD` so operators can find/drop them by date with
// a glance at `\d+ "LogLine"`. Idempotent: re-running with the same
// day is a no-op (`IF NOT EXISTS`).
//
// Called from the daily cleanup tick AND immediately before writes
// near a day boundary (the logship flusher could otherwise insert a
// 00:00:05 row into a not-yet-created partition and 23-error).
//
// Returns nil and no-ops when LogLine isn't partitioned — callers
// can run this unconditionally; the function gates itself on state.
func (d *DB) EnsureLogPartitionForDay(ctx context.Context, day time.Time) error {
	st, err := d.LogPartitionState(ctx)
	if err != nil {
		return err
	}
	if !st.Partitioned {
		return nil
	}
	return createLogPartition(ctx, d, day)
}

// logExecer is a *DB or a *Tx.
type logExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func createLogPartition(ctx context.Context, x logExecer, day time.Time) error {
	// Normalise to UTC midnight; partition bounds are [start, end).
	start := time.Date(day.UTC().Year(), day.UTC().Month(), day.UTC().Day(), 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	partName := fmt.Sprintf("LogLine_%04d_%02d_%02d", start.Year(), int(start.Month()), start.Day())
	stmt := fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %q
		PARTITION OF "LogLine"
		FOR VALUES FROM ('%s') TO ('%s')
	`, partName, start.Format("2006-01-02 15:04:05"), end.Format("2006-01-02 15:04:05"))
	if _, err := x.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("create partition %s: %w", partName, err)
	}
	return nil
}

// EnsureLogPartitionWindow keeps the next `days` daily partitions
// provisioned. Called from the daily cleanup tick so that even a
// week-long server outage doesn't leave the flusher hitting "no
// partition for row" for ~7 days after recovery. days=3 is the
// default (yesterday + today + tomorrow) — enough cushion for
// timezone surprises + clock drift.
func (d *DB) EnsureLogPartitionWindow(ctx context.Context, anchor time.Time, days int) error {
	if days <= 0 {
		days = 3
	}
	for i := -1; i < days; i++ {
		if err := d.EnsureLogPartitionForDay(ctx, anchor.AddDate(0, 0, i)); err != nil {
			return err
		}
	}
	return nil
}

// PruneLogPartitionsBefore drops daily partitions whose end-of-day is
// strictly before `before`. Returns the number of partitions dropped.
// Each DROP is its own transaction so a partial outage doesn't undo
// the work already done; the catalog locks are millisecond-scale.
//
// When LogLine isn't partitioned, returns (0, nil) — the caller's
// chunked DELETE fallback handles that case. Callers can wire both
// PruneLogsOlderThan and this method side-by-side and let the
// partition state decide which one does work.
func (d *DB) PruneLogPartitionsBefore(ctx context.Context, before time.Time) (int, error) {
	st, err := d.LogPartitionState(ctx)
	if err != nil {
		return 0, err
	}
	if !st.Partitioned {
		return 0, nil
	}
	// List partition names + their upper bound. Partition bounds are
	// stored as text expressions on pg_class.relpartbound; parsing
	// them ourselves is fragile. Use the convention-based name:
	// LogLine_YYYY_MM_DD → covers [start, end) for that day.
	rows, err := d.QueryContext(ctx, `
		SELECT c.relname
		FROM pg_inherits i
		JOIN pg_class p ON p.oid = i.inhparent
		JOIN pg_class c ON c.oid = i.inhrelid
		WHERE p.relname = 'LogLine'
		ORDER BY c.relname ASC
	`)
	if err != nil {
		return 0, fmt.Errorf("list partitions: %w", err)
	}
	defer rows.Close()
	var dropped int
	cutoff := before.UTC()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return dropped, fmt.Errorf("scan partition name: %w", err)
		}
		end, ok := dayPartitionEnd(name)
		if !ok {
			// Skip partitions whose name doesn't match the convention —
			// an operator may have stamped a manual one (legacy data
			// fold-in). We refuse to drop what we don't fully recognise.
			continue
		}
		if !end.Before(cutoff) {
			// This partition's tail is at or after the cutoff — keep.
			// Partitions are listed in name (date) order, so we could
			// `break` here, but staying defensive: if an old straggler
			// somehow sorts after a newer one, we still get to it.
			continue
		}
		if _, err := d.ExecContext(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %q`, name)); err != nil {
			return dropped, fmt.Errorf("drop partition %s: %w", name, err)
		}
		dropped++
	}
	return dropped, rows.Err()
}

// dayPartitionEnd parses a partition name of the convention shape
// `LogLine_YYYY_MM_DD` and returns end-of-day in UTC. Returns ok=false
// when the name doesn't match the convention — caller skips it.
func dayPartitionEnd(name string) (time.Time, bool) {
	const prefix = "LogLine_"
	if !strings.HasPrefix(name, prefix) {
		return time.Time{}, false
	}
	rest := name[len(prefix):] // "YYYY_MM_DD"
	if len(rest) != len("2006_01_02") {
		return time.Time{}, false
	}
	t, err := time.Parse("2006_01_02", rest)
	if err != nil {
		return time.Time{}, false
	}
	// End-of-day = midnight on the next day (partition upper bound is
	// exclusive, so a partition for 2026-05-18 ends at 2026-05-19 00:00).
	return t.Add(24 * time.Hour), true
}

// MigrateLogLineToPartitioned converts a regular LogLine table into a
// partitioned table. Called only when KUSO_LOG_PARTITIONING=true. The
// caller holds the singleton lease (leader-elected wiring) so only one
// replica attempts the migration.
//
// The migration shape:
//
//  1. In one transaction: rename "LogLine" → "LogLine_legacy" and create the
//     partitioned "LogLine" with PRIMARY KEY (id, ts), its indexes and the
//     partitions new lines need.
//  2. Copy legacy rows into the new table in 100k-row batches, oldest id
//     first, each batch its own statement.
//  3. Drop the legacy table.
//
// Step 1 holds an exclusive lock on the table, briefly (<1s). While
// "LogLine_legacy" exists the migration isn't finished: a later call picks
// the copy up where it stopped.
//
// Returns nil + no-ops when there is nothing left to do. Logs progress at
// info level so operators see the copy advance during the maintenance
// window.
func (d *DB) MigrateLogLineToPartitioned(ctx context.Context, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	st, err := d.LogPartitionState(ctx)
	if err != nil {
		return err
	}
	if st.Partitioned && !st.CopyPending {
		logger.Info("log-partition: already partitioned, skipping migration")
		return nil
	}
	if st.Partitioned {
		logger.Warn("log-partition: an earlier migration was interrupted, resuming its copy")
	} else {
		logger.Info("log-partition: starting migration to partitioned LogLine")
		if err := d.createPartitionedLogLine(ctx, logger, st.CopyPending); err != nil {
			return err
		}
	}
	return d.copyLegacyLogLines(ctx, logger)
}

// createPartitionedLogLine is step 1. legacyExists: an older version died
// between its rename and its create, and the next boot made a regular LogLine
// beside the legacy table; its lines join the legacy ones.
func (d *DB) createPartitionedLogLine(ctx context.Context, logger *slog.Logger, legacyExists bool) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin partitioning: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	setup := []string{`ALTER TABLE "LogLine" RENAME TO "LogLine_legacy"`}
	if legacyExists {
		setup = []string{
			`INSERT INTO "LogLine_legacy" ("ts","pod","project","service","env","line")
			 SELECT "ts","pod","project","service","env","line" FROM "LogLine" ORDER BY "id"`,
			`DROP TABLE "LogLine"`,
		}
	}
	// Postgres carries the table's indexes along with the RENAME, keeping
	// their ORIGINAL names, and index names are schema-global: the CREATE
	// INDEX calls below would collide. The legacy table is only read in
	// PK order from here on, so its secondary indexes are dead weight.
	for _, idx := range []string{
		"LogLine_project_service_ts_idx",
		"LogLine_project_service_id_idx",
		"LogLine_project_service_env_id_idx",
		"LogLine_project_id_idx",
		"LogLine_ts_idx",
		"LogLine_line_trgm_idx",
	} {
		setup = append(setup, `DROP INDEX IF EXISTS "`+idx+`"`)
	}
	setup = append(setup,
		// The PK must include the partition key (ts) — Postgres rule for
		// partitioned tables.
		`CREATE TABLE "LogLine" (
			"id" BIGSERIAL,
			"ts" TIMESTAMPTZ NOT NULL,
			"pod" TEXT NOT NULL,
			"project" TEXT NOT NULL DEFAULT '',
			"service" TEXT NOT NULL DEFAULT '',
			"env" TEXT NOT NULL DEFAULT '',
			"line" TEXT NOT NULL DEFAULT '',
			PRIMARY KEY ("id", "ts")
		) PARTITION BY RANGE ("ts")`,
		// The indexes propagate to every partition the table parents.
		`CREATE INDEX "LogLine_project_service_ts_idx" ON "LogLine"("project","service","ts" DESC)`,
		// Migration 0012's keyset-paging index: without it log search falls
		// back to ~1s per page.
		`CREATE INDEX "LogLine_project_service_id_idx" ON "LogLine"("project","service","id" DESC)`,
		`CREATE INDEX "LogLine_project_service_env_id_idx" ON "LogLine"("project","service","env","id" DESC)`,
		`CREATE INDEX "LogLine_project_id_idx" ON "LogLine"("project","id" DESC)`,
		`CREATE INDEX "LogLine_ts_idx" ON "LogLine"("ts")`,
	)
	for _, stmt := range setup {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("create partitioned LogLine: %w", err)
		}
	}
	if err := raiseLogLineSequence(ctx, tx); err != nil {
		return err
	}
	if !LogTrigramIndexEnabled() {
		logger.Info("log-partition: trigram index skipped (KUSO_LOG_SEARCH_INDEX=none)")
	} else if err := createTrigramIndex(ctx, tx); err != nil {
		// pg_trgm missing → the schema apply also skipped it. Not
		// fatal — alert performance is degraded but logs work.
		logger.Warn("log-partition: trigram index skipped", "err", err)
	}
	for i := -1; i < 3; i++ {
		if err := createLogPartition(ctx, tx, time.Now().AddDate(0, 0, i)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit partitioned LogLine: %w", err)
	}
	logger.Info("log-partition: renamed LogLine → LogLine_legacy")
	return nil
}

func createTrigramIndex(ctx context.Context, tx *Tx) error {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT trgm`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `CREATE INDEX "LogLine_line_trgm_idx" ON "LogLine" USING GIN ("line" gin_trgm_ops)`)
	if err != nil {
		_, _ = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT trgm`)
	}
	return err
}

// raiseLogLineSequence starts new ids above every legacy one. Lines shipped
// during the copy otherwise get ids from 1 up, below the error scanner's id
// watermark (skipped) and duplicating copied ids (the PK is (id, ts), so
// nothing rejects them).
func raiseLogLineSequence(ctx context.Context, x logExecer) error {
	if _, err := x.ExecContext(ctx, `
		SELECT setval(s.seq, m.max + 1, false)
		FROM (SELECT pg_get_serial_sequence('"LogLine"', 'id')::regclass AS seq) s,
		     (SELECT COALESCE(MAX("id"), 0) AS max FROM "LogLine_legacy") m
		WHERE COALESCE(pg_sequence_last_value(s.seq), 0) <= m.max
	`); err != nil {
		return fmt.Errorf("seed serial above legacy ids: %w", err)
	}
	return nil
}

// legacyCopyBatch is the lines one statement copies. A variable for tests.
var legacyCopyBatch = 100_000

// copyLegacyLogLines is steps 2 and 3, from wherever an earlier copy stopped.
func (d *DB) copyLegacyLogLines(ctx context.Context, logger *slog.Logger) error {
	if err := raiseLogLineSequence(ctx, d); err != nil {
		return err
	}
	// Batches go in id order, so the highest legacy id in the new table is
	// the last one copied. The ts must match too: a line written since can
	// have the id of a legacy one if an older version died before it raised
	// the sequence.
	var lastID int64
	if err := d.QueryRowContext(ctx, `
		SELECT COALESCE((
			SELECT n."id" FROM "LogLine" n
			JOIN "LogLine_legacy" l ON l."id" = n."id" AND l."ts" = n."ts"
			WHERE n."id" <= (SELECT MAX("id") FROM "LogLine_legacy")
			ORDER BY n."id" DESC LIMIT 1), 0)
	`).Scan(&lastID); err != nil {
		return fmt.Errorf("find last copied line: %w", err)
	}
	if lastID > 0 {
		logger.Info("log-partition: resuming copy", "lastId", lastID)
	}
	var minTs, maxTs *time.Time
	if err := d.QueryRowContext(ctx, `SELECT MIN("ts"), MAX("ts") FROM "LogLine_legacy" WHERE "id" > $1`, lastID).Scan(&minTs, &maxTs); err != nil {
		return fmt.Errorf("scan legacy bounds: %w", err)
	}
	if minTs != nil && maxTs != nil {
		end := maxTs.UTC().Add(24 * time.Hour).Truncate(24 * time.Hour)
		for day := minTs.UTC().Truncate(24 * time.Hour); day.Before(end); day = day.Add(24 * time.Hour) {
			if err := createLogPartition(ctx, d, day); err != nil {
				return err
			}
		}
	}
	// id is preserved so error-scan watermarks keep working across the
	// cutover. Paginate by the last id seen, not a running row count: a
	// pruned legacy table has id gaps.
	var copiedTotal int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var n, batchMax int64
		if err := d.QueryRowContext(ctx, `
			WITH src AS (
				SELECT "id", "ts", "pod", "project", "service", "env", "line"
				FROM "LogLine_legacy"
				WHERE "id" > $1
				ORDER BY "id" ASC
				LIMIT $2
			), moved AS (
				INSERT INTO "LogLine" ("id", "ts", "pod", "project", "service", "env", "line")
				SELECT "id", "ts", "pod", "project", "service", "env", "line" FROM src
				ON CONFLICT DO NOTHING
			)
			SELECT COUNT(*), COALESCE(MAX("id"), 0) FROM src
		`, lastID, legacyCopyBatch).Scan(&n, &batchMax); err != nil {
			return fmt.Errorf("copy batch: %w", err)
		}
		if n == 0 {
			break
		}
		copiedTotal += n
		lastID = batchMax
		logger.Info("log-partition: copy progress", "rows", copiedTotal, "lastId", lastID)
	}
	// The new partitioned table now carries every row that was in the legacy
	// one, plus the lines written since step 1.
	if _, err := d.ExecContext(ctx, `DROP TABLE "LogLine_legacy"`); err != nil {
		return fmt.Errorf("drop legacy: %w", err)
	}
	logger.Info("log-partition: migration complete", "totalRows", copiedTotal)
	return nil
}
