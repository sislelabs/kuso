// Package dbtest opens the kuso schema on a clean Postgres for tests of the
// packages above db. Test-only.
package dbtest

import (
	"testing"

	"kuso/server/internal/db"
	"kuso/server/internal/db/pgtest"
)

var template = pgtest.New("kuso", func(dsn string) error {
	d, err := db.Open(dsn)
	if err != nil {
		return err
	}
	defer d.Close()
	// A test makes the rules it wants.
	_, err = d.Exec(`TRUNCATE "AlertRule"`)
	return err
})

// Open returns the database of a fresh install, without the seeded alert
// rules, private to t and closed with it. Skips t without KUSO_TEST_PG_DSN.
func Open(t testing.TB) *db.DB {
	t.Helper()
	d, err := db.OpenPrepared(template.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// DSN is Open for a test that connects by itself.
func DSN(t testing.TB) string {
	t.Helper()
	return template.DSN(t)
}
