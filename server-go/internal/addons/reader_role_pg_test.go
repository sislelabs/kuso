package addons

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/lib/pq"
)

// Runs the exact reader DDL against a real Postgres, then connects as the
// reader: SELECT works on tables from before and after provisioning (new
// schema included), and every write is refused on privileges, not by the
// read-only transaction, so it holds even when a statement escapes it.
func TestReaderRoleDDL_PG(t *testing.T) {
	t.Parallel()
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var dbName, adminUser string
	if err := admin.QueryRowContext(ctx, `SELECT current_database(), current_user`).Scan(&dbName, &adminUser); err != nil {
		t.Fatal(err)
	}

	sfx := uniqueProject(t)
	role, pass := "rd_"+sfx, "pw"+sfx
	pre, post, sch := "rd_pre_"+sfx, "rd_post_"+sfx, "rd_sch_"+sfx
	t.Cleanup(func() {
		for _, q := range []string{
			`DROP TABLE IF EXISTS ` + pre + `, ` + post,
			`DROP SCHEMA IF EXISTS ` + sch + ` CASCADE`,
			`DROP OWNED BY ` + role,
			`DROP ROLE IF EXISTS ` + role,
		} {
			if _, err := admin.Exec(q); err != nil {
				t.Logf("cleanup %s: %v", q, err)
			}
		}
	})

	exec(admin, `CREATE TABLE `+pre+` (id int PRIMARY KEY, v text); INSERT INTO `+pre+` VALUES (1, 'a')`)
	ddl := readerRoleDDL(role, pgPasswordLiteral(pass), dbName, adminUser)
	exec(admin, ddl)
	exec(admin, `CREATE TABLE `+post+` (id serial PRIMARY KEY, v text); INSERT INTO `+post+` (v) VALUES ('b')`)
	exec(admin, `CREATE SCHEMA `+sch+`; CREATE TABLE `+sch+`.t (id int); INSERT INTO `+sch+`.t VALUES (7)`)

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, pass)
	reader, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	reader.SetMaxOpenConns(1)

	for _, q := range []string{
		`SELECT count(*) FROM ` + pre,
		`SELECT count(*) FROM ` + post,
		`SELECT count(*) FROM ` + sch + `.t`,
		`SELECT last_value FROM ` + post + `_id_seq`,
		// The browser's table and column introspection filters by privilege.
		`SELECT count(*) FROM information_schema.tables WHERE table_name = '` + post + `'`,
		`SELECT count(*) FROM information_schema.columns WHERE table_name = '` + post + `'`,
	} {
		var n int
		if err := reader.QueryRowContext(ctx, q).Scan(&n); err != nil || n == 0 {
			t.Errorf("%s as reader: n=%d err=%v", q, n, err)
		}
	}

	writes := []string{
		`INSERT INTO ` + pre + ` VALUES (2, 'x')`,
		`UPDATE ` + pre + ` SET v = 'x'`,
		`DELETE FROM ` + pre,
		`TRUNCATE ` + pre,
		`INSERT INTO ` + post + ` (v) VALUES ('x')`,
		`UPDATE ` + post + ` SET v = 'x'`,
		`INSERT INTO ` + sch + `.t VALUES (8)`,
		`SELECT nextval('` + post + `_id_seq')`,
	}
	denied := func(where, q string, err error) {
		t.Helper()
		var pqErr *pq.Error
		if !errors.As(err, &pqErr) || pqErr.Code != "42501" {
			t.Errorf("%s %q: err = %v, want permission denied (42501)", where, q, err)
		}
	}
	for _, q := range writes {
		_, err := reader.ExecContext(ctx, q)
		denied("autocommit", q, err)

		tx, err := reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `SET TRANSACTION READ WRITE`); err != nil {
			t.Fatalf("SET TRANSACTION READ WRITE: %v", err)
		}
		_, err = tx.ExecContext(ctx, q)
		denied("escaped read-only tx", q, err)
		_ = tx.Rollback()
	}

	// DML granted by hand is stripped the next time the DDL runs.
	exec(admin, `GRANT INSERT ON `+pre+` TO `+role)
	exec(admin, ddl)
	_, err = reader.ExecContext(ctx, `INSERT INTO `+pre+` VALUES (3, 'x')`)
	denied("after re-provision", "INSERT", err)

	var n int
	if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM `+pre).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%s after writes: n=%d err=%v, want 1 row", pre, n, err)
	}
}
