// Package db wraps the kuso Postgres database.
//
// The original SQLite schema was replaced in v0.9 with Postgres. The dialect change unlocks:
//
//   - HA: kuso-server can run replicas behind a leader-elected
//     poller. Postgres handles concurrent writes; we don't pin a
//     writer.
//   - Zero-downtime upgrades: the deploy yaml uses RollingUpdate
//     (no more Recreate / RWO PVC).
//   - Higher write throughput: multi-conn replaces SetMaxOpenConns(1).
//
// Driver: github.com/lib/pq. DSN comes from KUSO_DB_DSN. CGO stays
// off; the kuso-server image remains a static binary.
package db

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
)

//go:embed schema.sql
var schemaSQL string

// DB is a thin wrapper around *sql.DB that holds a write-error counter
// for the alert engine. Exec/ExecContext shadow the embedded methods
// to bump that counter on failure; every other method falls through to
// the embedded *sql.DB. All queries in this package are native
// Postgres `$N` placeholders (the v0.9 Postgres migration; the
// SQLite-dialect `?`/`INSERT OR IGNORE` translation shim was removed in
// v0.18 once every query was converted).
type DB struct {
	*sql.DB
	Stats   Stats
	tenancy *tenancyCache
	// maint is the direct maintenance pool (see direct.go); nil when the
	// main pool serves that role. pooledOnly is set when the only path is
	// a transaction-mode pooler, where session locks and SETs don't hold.
	maint      *sql.DB
	pooledOnly bool
}

// Close closes the main pool and the maintenance pool.
func (d *DB) Close() error {
	d.closeMaintenance()
	connectors.Delete(d.DB)
	return d.DB.Close()
}

// Pool sizing. defaultMaxOpenConns is the historical hard-coded value;
// it stays the default so an install that sets nothing behaves exactly
// as before.
const (
	defaultMaxOpenConns = 25
	minMaxOpenConns     = 2
)

// maxOpenConns returns the per-replica open-connection cap, honouring
// the KUSO_DB_MAX_CONNS override.
//
// Sizing rule: keep (value × replicas) comfortably under the server's
// max_connections, leaving headroom for the operator, addon poolers,
// backup jobs and an operator's own psql session. Postgres's default
// max_connections is 100.
//
// An unparseable or nonsensical value falls back to the default rather
// than failing boot — a typo'd tuning knob must not take the control
// plane down. Values below minMaxOpenConns are clamped up: a pool of 1
// serialises every request behind one connection and deadlocks any code
// path that holds a conn while acquiring a second (the migration runner
// does exactly this).
func maxOpenConns() int {
	v := strings.TrimSpace(os.Getenv("KUSO_DB_MAX_CONNS"))
	if v == "" {
		return defaultMaxOpenConns
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return defaultMaxOpenConns
	}
	if n < minMaxOpenConns {
		return minMaxOpenConns
	}
	return n
}

// idleConnsFor sizes the idle pool from the open cap.
//
// The previous fixed 5-idle against 25-open meant that under the
// dashboard's 3-10s polling the pool steadily opened and closed the
// other 20, paying a TCP+TLS+auth handshake each time. Keeping ~40% of
// the cap warm (min 5, so small pools are unaffected) absorbs the
// steady-state poll load without holding connections a bigger install
// would rather leave free. ConnMaxIdleTime still reaps genuinely idle
// ones, so a quiet instance converges back down.
func idleConnsFor(maxOpen int) int {
	idle := maxOpen * 2 / 5
	if idle < 5 {
		idle = 5
	}
	if idle > maxOpen {
		idle = maxOpen
	}
	return idle
}

// withUTCSession pins the session TimeZone to UTC unless the DSN sets
// one. Several queries bind naive timestamp strings into TIMESTAMPTZ
// columns; on a server whose default zone isn't UTC (external Postgres)
// those shifted by the offset, so the notify outbox lease and retry
// backoff landed hours in the past and rows were double-claimed. lib/pq
// sends unrecognised DSN keys as startup parameters.
func withUTCSession(dsn string) string {
	if strings.Contains(strings.ToLower(dsn), "timezone=") {
		return dsn
	}
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		q.Set("timezone", "UTC")
		u.RawQuery = q.Encode()
		return u.String()
	}
	return dsn + " timezone=UTC"
}

// withConnectTimeout bounds a dial: while Postgres has no pod, its Service
// drops the SYN and a connect hangs for minutes.
func withConnectTimeout(dsn string) string {
	if strings.Contains(dsn, "connect_timeout=") {
		return dsn
	}
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		q.Set("connect_timeout", "5")
		u.RawQuery = q.Encode()
		return u.String()
	}
	return dsn + " connect_timeout=5"
}

// Open opens a Postgres connection. dsn is the libpq URI (e.g.
// "postgres://kuso:secret@kuso-postgres:5432/kuso?sslmode=disable").
// Idempotent — applies the embedded schema on every Open so a fresh
// install gets the full shape and an existing one is left intact.
func Open(dsn string) (*DB, error) {
	ctx, cancel := context.WithTimeout(context.Background(), bootPingBudget)
	defer cancel()
	return OpenWaiting(ctx, dsn, nil)
}

// OpenWaiting is Open that waits for the database until ctx ends, telling
// attempt (when set) how each connection try went.
func OpenWaiting(ctx context.Context, dsn string, attempt func(error)) (*DB, error) {
	d, err := connect(ctx, dsn, attempt)
	if err != nil {
		return nil, err
	}
	// Apply the baseline schema (idempotent) + any pending versioned
	// migrations, in order, recorded in SchemaMigration. runMigrations
	// calls applySchema internally for the baseline.
	if err := d.runMigrations(context.Background()); err != nil {
		_ = d.Close()
		return nil, err
	}
	// One-shot role-system-v2 wipe-and-re-grant. Marker-guarded; no-op
	// after the first boot on the new schema.
	if err := d.migrateRoleSystemV2(context.Background()); err != nil {
		_ = d.Close()
		return nil, err
	}
	// After migrations, so the baseline and migrations never run under
	// the new defaults on the boot that introduces them. Not fatal: a
	// managed Postgres may refuse ALTER ROLE.
	if err := d.applyRoleTimeouts(context.Background()); err != nil {
		slog.Default().Warn("db: could not apply role statement timeouts", "err", err)
	}
	return d, nil
}

// OpenPrepared connects to a database whose schema is already this
// binary's. Tests open clones of a migrated template with it.
func OpenPrepared(dsn string) (*DB, error) {
	ctx, cancel := context.WithTimeout(context.Background(), bootPingBudget)
	defer cancel()
	return connect(ctx, dsn, nil)
}

func connect(ctx context.Context, dsn string, attempt func(error)) (*DB, error) {
	if dsn == "" {
		return nil, fmt.Errorf("db: empty DSN (set KUSO_DB_DSN)")
	}
	sqldb, err := openPool(withConnectTimeout(withUTCSession(dsn)))
	if err != nil {
		return nil, fmt.Errorf("db: open: %w", err)
	}
	// Connection pool. Postgres handles concurrent writes; cap at 25
	// so we don't exhaust the per-database max_connections (default
	// 100, shared with operator + addons).
	//
	// The cap is per REPLICA, so the fleet-wide total is
	// maxOpen × replicas. At the documented HA target of 2 replicas
	// that's 50/100 — fine. At 4 it is the entire default
	// max_connections and new sessions (including the operator's and
	// psql) start getting "too many clients already". Hence the
	// override: an install running many replicas, or one pointed at a
	// managed Postgres with a larger max_connections, needs to tune
	// this without a rebuild. See maxOpenConns for the sizing rule.
	maxOpen := maxOpenConns()
	sqldb.SetMaxOpenConns(maxOpen)
	sqldb.SetMaxIdleConns(idleConnsFor(maxOpen))
	sqldb.SetConnMaxIdleTime(5 * time.Minute)
	// 5min lifetime cycles connections aggressively enough that a
	// Postgres rollout's stale connections get reaped in tens of
	// seconds rather than tens of minutes — old "30m" meant the
	// post-rollout error wave (driver retries handle most of it but
	// some surface as 5xx) lasted for a long tail. Trade-off: more
	// reconnect handshakes; negligible at our request rate.
	sqldb.SetConnMaxLifetime(5 * time.Minute)

	// Boot ping with backoff. Postgres may be starting on a fresh install
	// or replaying WAL after a crash; exiting after a few seconds turned
	// that recovery into a kuso-server crashloop.
	err = pingWithBackoff(ctx, func(ctx context.Context) error {
		err := Probe(ctx, sqldb)
		if attempt != nil {
			attempt(err)
		}
		return err
	}, slog.Default())
	if err != nil {
		_ = sqldb.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	d := &DB{DB: sqldb, tenancy: newTenancyCache()}
	maint, sessionSafe := openMaintenance(dsn, slog.Default())
	d.maint, d.pooledOnly = maint, !sessionSafe
	return d, nil
}

const bootPingBudget = 4 * time.Minute

// pingTimeout bounds one attempt, the login included.
const pingTimeout = 8 * time.Second

// pingWithBackoff retries ping (500ms doubling to 5s) until it succeeds
// or ctx ends, logging every failed attempt. Returns the last ping error.
func pingWithBackoff(ctx context.Context, ping func(context.Context) error, log *slog.Logger) error {
	delay := 500 * time.Millisecond
	for attempt := 1; ; attempt++ {
		pctx, cancel := context.WithTimeout(ctx, pingTimeout)
		err := ping(WithProbe(pctx))
		cancel()
		if err == nil {
			if attempt > 1 {
				log.Info("db: reachable", "attempts", attempt)
			}
			return nil
		}
		log.Warn("db: not reachable yet, retrying", "attempt", attempt, "retryIn", delay.String(), "err", err)
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return err
		case <-t.C:
		}
		delay = min(2*delay, 5*time.Second)
	}
}

// Stats holds runtime counters for the DB layer. Read by the alert
// engine and exposed on /api/stats.
type Stats struct {
	WriteErrors atomic.Uint64
}

// applySchema executes schema.sql one statement at a time. lib/pq's
// simple-query path doesn't reliably handle multi-statement strings,
// so we split on `;` ourselves.
func (d *DB) applySchema() error {
	return d.applySchemaSQL(context.Background(), schemaSQL)
}

func (d *DB) applySchemaSQL(ctx context.Context, blob string) error {
	for _, stmt := range splitSQL(blob) {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" || strings.HasPrefix(stmt, "--") {
			continue
		}
		// ADD CONSTRAINT has no IF NOT EXISTS, and ADD COLUMN IF NOT EXISTS
		// takes ACCESS EXCLUSIVE before checking. Either would lock a hot
		// table (LogLine, User, AlertRule, ...) on every boot; probe the
		// catalog first.
		if m := addConstraintRe.FindStringSubmatch(stmt); m != nil {
			var exists bool
			if err := d.DB.QueryRowContext(ctx,
				`SELECT EXISTS (SELECT 1 FROM pg_constraint WHERE conname = $1 AND conrelid = to_regclass($2))`,
				m[2], `"`+m[1]+`"`,
			).Scan(&exists); err == nil && exists {
				continue
			}
		}
		if table, cols, ok := parseAddColumnsIfNotExists(stmt); ok {
			if exists, err := columnsAllExist(ctx, d.DB, table, cols); err == nil && exists {
				continue
			}
		}
		if err := retryCatalogRace(func() error { return execDDL(ctx, d.DB, stmt) }); err != nil {
			// IF NOT EXISTS catches most re-runs; tolerate the
			// remaining edge cases (constraint already present,
			// duplicate column under ALTER … ADD COLUMN even with
			// the IF NOT EXISTS clause).
			msg := err.Error()
			if !isLockTimeout(err) && (strings.Contains(msg, "already exists") ||
				strings.Contains(msg, "duplicate column")) {
				continue
			}
			return fmt.Errorf("db: apply schema: %w\n  stmt: %s", err, stmt)
		}
	}
	return nil
}

// retryCatalogRace re-runs an IF NOT EXISTS statement that lost to another
// replica booting on the same empty database: IF NOT EXISTS doesn't see an
// uncommitted object, and the loser hits a system-catalog unique index once
// the winner commits.
func retryCatalogRace(fn func() error) error {
	err := fn()
	for try := 0; try < 5; try++ {
		var pqe *pq.Error
		if !errors.As(err, &pqe) {
			break
		}
		// 42P07, 42710: the winner committed between the existence check and
		// the create of the table or its row type.
		if pqe.Code != "42P07" && pqe.Code != "42710" && (pqe.Code != "23505" || !strings.HasPrefix(pqe.Constraint, "pg_")) {
			break
		}
		err = fn()
	}
	return err
}

var addConstraintRe = regexp.MustCompile(`(?is)^ALTER\s+TABLE\s+"?([A-Za-z_][A-Za-z0-9_]*)"?\s+ADD\s+CONSTRAINT\s+"?([A-Za-z_][A-Za-z0-9_]*)"?\s`)

// splitSQL splits a multi-statement SQL blob on `;` while respecting
// single-quoted strings, double-quoted identifiers, and `--` line
// comments. Comments are stripped (not preserved) so an apostrophe
// inside an English-prose comment can't toggle the splitter into
// phantom-string-literal mode and swallow `;` boundaries.
//
// Doesn't handle plpgsql DO $$ ... $$ blocks. schema.sql doesn't use
// them; if it ever does, swap this for a real parser.
func splitSQL(in string) []string {
	out := []string{}
	var cur strings.Builder
	inSingle, inDouble, inLineComment := false, false, false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if inLineComment {
			// Drop the comment body; just track when it ends.
			if c == '\n' {
				inLineComment = false
				cur.WriteByte(c) // keep the newline so statement
				// boundaries (whitespace) are preserved.
			}
			continue
		}
		// Line comment start: `--` outside of any string. Skip the
		// `--` itself (don't write); inLineComment will eat the rest.
		if !inSingle && !inDouble && c == '-' && i+1 < len(in) && in[i+1] == '-' {
			inLineComment = true
			i++ // consume the second `-`
			continue
		}
		switch {
		case c == '\'' && !inDouble:
			inSingle = !inSingle
			cur.WriteByte(c)
		case c == '"' && !inSingle:
			inDouble = !inDouble
			cur.WriteByte(c)
		case c == ';' && !inSingle && !inDouble:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	if strings.TrimSpace(cur.String()) != "" {
		out = append(out, cur.String())
	}
	return out
}

// Query methods on *DB. These shadow the embedded *sql.DB methods
// (Go resolves the outer receiver first) for one reason: the write
// paths increment the WriteErrors counter the alert engine reads.
// Queries are native Postgres `$N` — no placeholder rewriting; the
// SQLite-dialect shim was removed in v0.18 once every query in this
// package was converted to `$N` + `ON CONFLICT`.

func (d *DB) Exec(query string, args ...any) (sql.Result, error) {
	res, err := d.DB.Exec(query, args...)
	if err != nil {
		d.Stats.WriteErrors.Add(1)
	}
	return res, err
}

func (d *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	res, err := d.DB.ExecContext(ctx, query, args...)
	if err != nil {
		d.Stats.WriteErrors.Add(1)
	}
	return res, err
}

// Tx wraps *sql.Tx so BeginTx returns a type whose ExecContext bumps
// the same WriteErrors counter as the *DB path. Commit, Rollback,
// Stmt, etc remain reachable through the embedded *sql.Tx.
type Tx struct {
	*sql.Tx
}

// BeginTx wraps sql.DB.BeginTx and returns the wrapping *Tx. Callers
// that already used `d.DB.BeginTx(...)` keep working since *sql.Tx is
// embedded — the upgrade is transparent for every method.
func (d *DB) BeginTx(ctx context.Context, opts *sql.TxOptions) (*Tx, error) {
	tx, err := d.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &Tx{Tx: tx}, nil
}

func (t *Tx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return t.Tx.ExecContext(ctx, query, args...)
}
