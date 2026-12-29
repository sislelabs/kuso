package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
)

// Indexes on the log tables are built out-of-band instead of inside Open.
//
// LogLine grows to tens of millions of rows. A
// plain CREATE INDEX on it inside db.Open (baseline or a versioned
// migration's transaction) runs before the HTTP listener is up, holds a
// SHARE lock that stalls the running pod's log inserts, and can outlast
// the startupProbe: the kubelet kills the pod, the migration tx rolls
// back, and the next boot starts the build from scratch — a crashloop.
//
// BuildDeferredIndexes runs after the listener is up and uses
// CREATE INDEX CONCURRENTLY, which doesn't block writes and can't run in
// a transaction. A deferred migration is recorded in SchemaMigration
// only once its index is valid, so MigrationState shows it pending
// until then.
type deferredIndex struct {
	name string
	// def is everything after `ON "<table>" `.
	def string
	// migration is the versioned migration this index stands in for, or
	// 0 when it comes from the schema.sql baseline.
	migration int
	// table is the table it is on, "" for LogLine.
	table string
	// replaces names an index this one makes redundant, dropped once this
	// one is valid.
	replaces string
}

const deferredIndexTable = "LogLine"

func (ix deferredIndex) on() string {
	if ix.table != "" {
		return ix.table
	}
	return deferredIndexTable
}

var deferredIndexes = []deferredIndex{
	{name: "LogLine_project_service_id_idx", def: `("project", "service", "id" DESC)`, migration: 12},
	// Serves env-filtered log search: without it a quiet env's lines are
	// found by reading every line of its service.
	{name: "LogLine_project_service_env_id_idx", def: `("project", "service", "env", "id" DESC)`},
	// A whole project's search (no service picked): without it a quiet
	// project's lines are found by reading the newest of every project's
	// (SCL-1, 3-4 s on 5M rows).
	{name: "LogLine_project_id_idx", def: `("project", "id" DESC)`},
	// Request search orders by time: rows can arrive late, and a search that
	// ends in the past must not read everything newer.
	{name: "HttpRequest_project_ts_idx", def: `("project", "ts" DESC, "id" DESC)`, table: "HttpRequest", replaces: "HttpRequest_project_id_idx"},
	{name: "HttpRequest_project_service_ts_idx", def: `("project", "service", "ts" DESC, "id" DESC)`, table: "HttpRequest"},
	// Finds a rare status without reading every stored request: the service
	// and status are checked in the index. Most rows are 2xx and left out.
	{name: "HttpRequest_project_ts_errors_idx", def: `("project", "ts" DESC, "id" DESC, "service", "status") WHERE "status" >= 300`, table: "HttpRequest", replaces: "HttpRequest_project_id_errors_idx"},
	// The newest row of an error group, read once per group listed.
	{name: "ErrorEvent_fingerprint_ts_idx", def: `("project", "service", "fingerprint", "ts" DESC)`, table: "ErrorEvent", replaces: "ErrorEvent_fingerprint_idx"},
	// ListLatestUnsucceededBuilds: is there a newer build of the same branch.
	{name: "BuildRecord_branch_createdAt_idx", def: `("project", "service", "branch", "createdAt" DESC)`, table: "BuildRecord"},
	// ClaimOutboxRow: the first waiting message about each thing.
	{name: outboxTurnIndex, def: outboxTurnIndexDef, table: "NotificationOutbox"},
	{name: logTrigramIndex, def: `USING GIN ("line" gin_trgm_ops)`},
}

// logTrigramIndex serves substring log search and log-match alerts. It
// is ~40% of every LogLine row's bytes, so under the byte budget it
// costs that share of retention; KUSO_LOG_SEARCH_INDEX=none trades fast
// substring search (it then scans within the statement timeout) for
// roughly 1.7x more history.
const logTrigramIndex = "LogLine_line_trgm_idx"

// LogTrigramIndexEnabled is false when KUSO_LOG_SEARCH_INDEX is "none"
// (or "off"). Anything else, including unset, keeps the index.
func LogTrigramIndexEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KUSO_LOG_SEARCH_INDEX"))) {
	case "none", "off", "false":
		return false
	}
	return true
}

// deferredIndexAdvisoryLockKey serialises builders across replicas.
// "kuso_idx" in ASCII.
const deferredIndexAdvisoryLockKey int64 = 0x6b75736f5f696478

func isDeferredMigration(version int) bool {
	for _, ix := range deferredIndexes {
		if ix.migration != 0 && ix.migration == version {
			return true
		}
	}
	return false
}

// BuildDeferredIndexes creates any missing deferred index. Safe to call
// on every boot: a valid index is a cheap catalog lookup; an INVALID one
// (left behind by a cancelled or failed CONCURRENTLY build) is dropped
// and rebuilt. When another replica already holds the build lock this
// returns nil immediately. Errors from one index don't stop the others
// (pg_trgm may be unavailable on managed Postgres).
func (d *DB) BuildDeferredIndexes(ctx context.Context, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	if d.pooledOnly {
		// The build lock and SET statement_timeout=0 are session-scoped,
		// and CREATE INDEX CONCURRENTLY can't run in a transaction, so a
		// transaction-mode pooler can serve none of it safely.
		logger.Warn("deferred indexes: skipped, no direct connection to the primary (set KUSO_DB_DIRECT_DSN)")
		return nil
	}
	pool := d.DB
	if d.maint != nil {
		pool = d.maint
	}
	conn, err := pool.Conn(ctx)
	if err != nil {
		return fmt.Errorf("deferred indexes: acquire conn: %w", err)
	}
	defer conn.Close()

	var locked bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, deferredIndexAdvisoryLockKey).Scan(&locked); err != nil {
		return fmt.Errorf("deferred indexes: advisory lock: %w", err)
	}
	if !locked {
		logger.Info("deferred indexes: another replica is building, skipping")
		return nil
	}
	defer func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, deferredIndexAdvisoryLockKey)
		_, _ = conn.ExecContext(context.Background(), `RESET statement_timeout`)
	}()
	// A big table can take many minutes; don't let a DSN/role-level
	// statement_timeout cancel the build halfway (that leaves it INVALID).
	if _, err := conn.ExecContext(ctx, `SET statement_timeout = 0`); err != nil {
		return fmt.Errorf("deferred indexes: statement_timeout: %w", err)
	}

	// Postgres can't build an index CONCURRENTLY on a partitioned
	// parent. MigrateLogLineToPartitioned creates these indexes itself,
	// so this branch only fires if one was dropped by hand.
	partitionedTables := map[string]bool{}
	var errs []error
	for _, table := range []string{deferredIndexTable, "HttpRequest", "ErrorEvent", "BuildRecord", "NotificationOutbox"} {
		var relkind string
		err := conn.QueryRowContext(ctx,
			`SELECT relkind::text FROM pg_class WHERE oid = to_regclass($1)`, quoteIdent(table)).Scan(&relkind)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("deferred indexes: table %q missing", table)
		}
		if err != nil {
			return fmt.Errorf("deferred indexes: inspect table: %w", err)
		}
		partitionedTables[table] = relkind == "p"
	}

	for _, ix := range deferredIndexes {
		partitioned := partitionedTables[ix.on()]
		if ix.name == logTrigramIndex && !LogTrigramIndexEnabled() {
			if err := dropDeferredIndex(ctx, conn, ix.name, partitioned, logger); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", ix.name, err))
			}
			continue
		}
		if err := d.buildDeferredIndex(ctx, conn, ix, partitioned, logger); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", ix.name, err))
			continue
		}
		if ix.replaces != "" {
			if err := dropDeferredIndex(ctx, conn, ix.replaces, partitioned, logger); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", ix.replaces, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (d *DB) buildDeferredIndex(ctx context.Context, conn *sql.Conn, ix deferredIndex, partitioned bool, logger *slog.Logger) error {
	var valid bool
	err := conn.QueryRowContext(ctx,
		`SELECT indisvalid FROM pg_index WHERE indexrelid = to_regclass($1)`, quoteIdent(ix.name)).Scan(&valid)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// missing → build below
	case err != nil:
		return fmt.Errorf("inspect: %w", err)
	case valid:
		return d.recordDeferredMigration(ctx, conn, ix)
	default:
		logger.Warn("deferred indexes: dropping INVALID index left by an interrupted build", "index", ix.name)
		if _, err := conn.ExecContext(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+quoteIdent(ix.name)); err != nil {
			return fmt.Errorf("drop invalid: %w", err)
		}
	}

	stmt := `CREATE INDEX CONCURRENTLY IF NOT EXISTS ` + quoteIdent(ix.name) + ` ON ` + quoteIdent(ix.on()) + ` ` + ix.def
	if partitioned {
		stmt = `CREATE INDEX IF NOT EXISTS ` + quoteIdent(ix.name) + ` ON ` + quoteIdent(ix.on()) + ` ` + ix.def
	}
	logger.Info("deferred indexes: building", "index", ix.name, "concurrently", !partitioned)
	start := time.Now()
	if _, err := conn.ExecContext(ctx, stmt); err != nil {
		// A failed CONCURRENTLY build leaves an INVALID index; the next
		// call drops and retries it.
		return fmt.Errorf("create: %w", err)
	}
	logger.Info("deferred indexes: built", "index", ix.name, "took", time.Since(start).Round(time.Millisecond))
	return d.recordDeferredMigration(ctx, conn, ix)
}

// dropDeferredIndex removes an index the operator opted out of or another
// one replaced. On a
// regular table CONCURRENTLY never blocks inserts; a partitioned parent
// can't drop concurrently, so a short lock_timeout keeps the brief
// exclusive lock from queueing log inserts behind a long reader.
func dropDeferredIndex(ctx context.Context, conn *sql.Conn, name string, partitioned bool, logger *slog.Logger) error {
	var exists bool
	if err := conn.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, quoteIdent(name)).Scan(&exists); err != nil {
		return fmt.Errorf("inspect: %w", err)
	}
	if !exists {
		return nil
	}
	logger.Info("deferred indexes: dropping index", "index", name)
	stmt := `DROP INDEX CONCURRENTLY IF EXISTS ` + quoteIdent(name)
	if partitioned {
		if _, err := conn.ExecContext(ctx, `SET lock_timeout = '5s'`); err != nil {
			return err
		}
		defer func() { _, _ = conn.ExecContext(context.Background(), `RESET lock_timeout`) }()
		stmt = `DROP INDEX IF EXISTS ` + quoteIdent(name)
	}
	if _, err := conn.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("drop: %w", err)
	}
	return nil
}

func (d *DB) recordDeferredMigration(ctx context.Context, conn *sql.Conn, ix deferredIndex) error {
	if ix.migration == 0 {
		return nil
	}
	migs, err := loadMigrations()
	if err != nil {
		return err
	}
	for _, m := range migs {
		if m.version != ix.migration {
			continue
		}
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO "SchemaMigration" ("version","name","checksum") VALUES ($1,$2,$3)
			 ON CONFLICT ("version") DO NOTHING`,
			m.version, m.name, m.checksum); err != nil {
			return fmt.Errorf("record migration %04d: %w", m.version, err)
		}
		return nil
	}
	return fmt.Errorf("migration %04d not embedded", ix.migration)
}

// quoteIdent double-quotes a constant identifier. Only ever called with
// the compile-time names above.
func quoteIdent(s string) string { return `"` + s + `"` }
