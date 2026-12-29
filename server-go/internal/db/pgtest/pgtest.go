// Package pgtest gives each test a clean Postgres database on the
// KUSO_TEST_PG_DSN server without applying the schema for each one. A
// template is prepared once, cloned as often as tests run at the same time,
// and a clone is put back to the template's rows before the next test takes
// it. Under cmd/pgtestexec all packages of one go test share the template.
// Test-only.
package pgtest

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/lib/pq"
)

//go:embed reset.sql
var resetSQL string

// SharedEnv names the server's own DSN and a prefix for the databases that
// all packages of one go test share: "<prefix> <dsn>". cmd/pgtestexec sets it.
const SharedEnv = "KUSO_TEST_PG_SHARED"

// Template is a prepared database that tests get copies of.
type Template struct {
	id      string
	prepare func(dsn string) error

	once   sync.Once
	err    error
	admin  *sql.DB
	url    *url.URL
	name   string // of the template
	clones string // prefix of this process's clones
	shape  string

	mu   sync.Mutex
	free []*clone
	made int
}

type clone struct {
	dsn  string
	conn *sql.DB
}

// New returns a template that prepare fills on first use. Templates with the
// same id are the same database. prepare must close every connection it opens.
func New(id string, prepare func(dsn string) error) *Template {
	return &Template{id: id, prepare: prepare}
}

// DSN returns the DSN of a database in the template's state, private to t.
// Skips t without KUSO_TEST_PG_DSN.
func (tp *Template) DSN(t testing.TB) string {
	t.Helper()
	raw := os.Getenv("KUSO_TEST_PG_DSN")
	if raw == "" {
		t.Skip("KUSO_TEST_PG_DSN not set; skipping postgres-backed test")
	}
	tp.once.Do(func() { tp.err = tp.init(raw) })
	if tp.err != nil {
		t.Fatalf("pgtest: %v", tp.err)
	}
	c, err := tp.take()
	if err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	t.Cleanup(func() {
		tp.mu.Lock()
		defer tp.mu.Unlock()
		tp.free = append(tp.free, c)
	})
	return c.dsn
}

func (tp *Template) init(raw string) error {
	ctx := context.Background()
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse KUSO_TEST_PG_DSN: %w", err)
	}
	tp.url = u
	// The parent's name first: pgtestexec and hack/testdb.sh drop by prefix.
	tp.clones = fmt.Sprintf("%s_%d_%s", strings.TrimPrefix(u.Path, "/"), os.Getpid(), tp.id)
	tp.name = tp.clones
	server := raw
	if prefix, dsn, ok := strings.Cut(os.Getenv(SharedEnv), " "); ok {
		tp.name, server = prefix+"_"+tp.id, dsn
	}
	if tp.admin, err = sql.Open("postgres", server); err != nil {
		return err
	}
	if server == raw { // no pgtestexec to do it
		Sweep(tp.admin, raw, strings.TrimPrefix(u.Path, "/"))
	}
	lock, err := tp.admin.Conn(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err := lock.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext($1))`, tp.name); err != nil {
		return err
	}
	defer func() { _, _ = lock.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtext($1))`, tp.name) }()
	var shape sql.NullString
	err = lock.QueryRowContext(ctx, `SELECT shobj_description(oid, 'pg_database') FROM pg_database WHERE datname = $1`, tp.name).Scan(&shape)
	if err == nil && shape.Valid {
		tp.shape = shape.String
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return tp.build()
}

// build makes the template. Its shape is its comment, written last: a
// database without one was left by a prepare that failed.
func (tp *Template) build() error {
	if _, err := tp.admin.Exec(`DROP DATABASE IF EXISTS ` + pq.QuoteIdentifier(tp.name)); err != nil {
		return err
	}
	if _, err := tp.admin.Exec(`CREATE DATABASE ` + pq.QuoteIdentifier(tp.name)); err != nil {
		return err
	}
	dsn := tp.dsnOf(tp.name)
	if err := tp.prepare(dsn); err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	d, err := sql.Open("postgres", dsn)
	if err != nil {
		return err
	}
	defer d.Close()
	if _, err := d.Exec(resetSQL); err != nil {
		return fmt.Errorf("install reset: %w", err)
	}
	if err := d.QueryRow(`SELECT pgtest.shape()`).Scan(&tp.shape); err != nil {
		return err
	}
	_, err = d.Exec(`COMMENT ON DATABASE ` + pq.QuoteIdentifier(tp.name) + ` IS ` + pq.QuoteLiteral(tp.shape))
	return err
}

func (tp *Template) dsnOf(name string) string {
	u := *tp.url
	u.Path = "/" + name
	return u.String()
}

func (tp *Template) take() (*clone, error) {
	tp.mu.Lock()
	var c *clone
	if n := len(tp.free); n > 0 {
		c, tp.free = tp.free[n-1], tp.free[:n-1]
	}
	tp.mu.Unlock()
	if c != nil {
		var shape string
		if err := c.conn.QueryRow(`SELECT pgtest.reset()`).Scan(&shape); err == nil && shape == tp.shape {
			return c, nil
		}
		// A test changed the schema, or left a transaction open.
		_ = c.conn.Close()
	}
	return tp.clone()
}

func (tp *Template) clone() (*clone, error) {
	tp.mu.Lock()
	tp.made++
	name := fmt.Sprintf("%s_%d", tp.clones, tp.made)
	tp.mu.Unlock()
	if _, err := tp.admin.Exec(fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s STRATEGY FILE_COPY`, pq.QuoteIdentifier(name), pq.QuoteIdentifier(tp.name))); err != nil {
		return nil, err
	}
	// Per-database role settings don't come with the template.
	if err := tp.copySettings(name); err != nil {
		return nil, err
	}
	conn, err := sql.Open("postgres", tp.dsnOf(name))
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(1)
	return &clone{dsn: tp.dsnOf(name), conn: conn}, nil
}

func (tp *Template) copySettings(name string) error {
	rows, err := tp.admin.QueryContext(context.Background(), `
		SELECT format('ALTER ROLE %I IN DATABASE %I SET %s = %L', r.rolname, $2::text, split_part(c, '=', 1), substr(c, strpos(c, '=') + 1))
		  FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole JOIN pg_database b ON b.oid = s.setdatabase, unnest(s.setconfig) c
		 WHERE b.datname = $1`, tp.name, name)
	if err != nil {
		return err
	}
	defer rows.Close()
	var stmts []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		stmts = append(stmts, s)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(stmts) == 0 {
		return nil
	}
	_, err = tp.admin.Exec(strings.Join(stmts, ";"))
	return err
}
