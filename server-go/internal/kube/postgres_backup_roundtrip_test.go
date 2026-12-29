package kube

import (
	"fmt"
	"math/rand/v2"
	"os/exec"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/backup"
	"kuso/server/internal/testsh"
)

// The Postgres backup CronJob and restore script against a rebuilt, empty
// server: what an app holding the conn Secret can make besides tables in its
// own database (roles and grants, role and database settings, databases with
// any name, tables in the maintenance database, large objects) has to come
// back, and an upgrade's read-only freeze must not.
func TestPostgresBackupRestore_Docker(t *testing.T) {
	t.Parallel()
	docker := requireDocker(t)
	image := testsh.BackupImage(t, docker)
	const pgImage = "postgres:16-alpine"
	ensureImage(t, docker, pgImage)
	script := renderedCronJobScript(t, "postgres")

	id := fmt.Sprintf("kuso-pgrt-%d", rand.Int64())
	run := func(args ...string) (string, error) {
		out, err := exec.Command(docker, args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := run("network", "create", id); err != nil {
		t.Fatalf("network: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_, _ = run("rm", "-fv", id+"-old", id+"-new")
		_, _ = run("volume", "rm", "-f", id+"-store")
		_, _ = run("network", "rm", id)
	})
	start := func(c string) {
		if out, err := run("run", "-d", "--name", id+"-"+c, "--network", id, "-e", "POSTGRES_USER=kuso", "-e", "POSTGRES_PASSWORD=pw", "-e", "POSTGRES_DB=app", pgImage); err != nil {
			t.Fatalf("start %s: %v\n%s", c, err, out)
		}
		for i := 0; ; i++ {
			if _, err := run("exec", id+"-"+c, "pg_isready", "-h", "127.0.0.1", "-U", "kuso", "-d", "app"); err == nil {
				return
			} else if i > 120 {
				t.Fatalf("%s never came up", c)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	sql := func(c, db, q string) string {
		t.Helper()
		out, err := run("exec", "-e", "PGPASSWORD=pw", "-e", "PGOPTIONS=-c default_transaction_read_only=off", id+"-"+c, "psql", "-X", "-h", "127.0.0.1", "-U", "kuso", "-d", db, "-v", "ON_ERROR_STOP=1", "-tAc", q)
		if err != nil {
			t.Fatalf("psql %s/%s %q: %v\n%s", c, db, q, err, out)
		}
		return out
	}
	start("old")
	sql("old", "app", `CREATE SCHEMA shop; CREATE TABLE shop.orders (id serial PRIMARY KEY, v text); INSERT INTO shop.orders (v) VALUES ('a'), ('b');
CREATE ROLE reporters NOLOGIN; CREATE ROLE "rep'orting" LOGIN PASSWORD 'rep-pw' IN ROLE reporters CONNECTION LIMIT 7;
GRANT USAGE ON SCHEMA shop TO reporters; GRANT SELECT ON shop.orders TO reporters; GRANT SELECT ON shop.orders TO "rep'orting";
ALTER ROLE "rep'orting" SET statement_timeout = '5s'; ALTER ROLE "rep'orting" IN DATABASE app SET work_mem = '8MB';
GRANT CREATE ON DATABASE app TO "rep'orting"; CREATE FUNCTION f() RETURNS int LANGUAGE sql AS 'SELECT 1'`)
	// The SQL browser's roles, which "new" does not have.
	sql("old", "app", `CREATE ROLE kuso_reader LOGIN; GRANT SELECT ON shop.orders TO kuso_reader; ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO kuso_reader`)
	sql("old", "app", `SELECT lo_from_bytea(4242, 'blob')`)
	sql("old", "app", `ALTER DATABASE app SET search_path TO shop, public; `)
	sql("old", "app", `ALTER DATABASE app SET app.tenant TO 'it''s 100%'`)
	sql("old", "app", `CREATE DATABASE "my-shop 2"`)
	sql("old", "my-shop 2", `CREATE TABLE t AS SELECT 9 AS id`)
	// A name libpq would take for connection settings as an argument.
	sql("old", "app", `CREATE DATABASE "host=elsewhere"`)
	sql("old", "postgres", `CREATE TABLE stray AS SELECT 3 AS id`)
	sql("old", "app", `ALTER DATABASE app SET default_transaction_read_only = on`)

	const key = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZab"
	inImage := func(c, sh string, extra ...string) (string, error) {
		args := []string{"run", "--rm", "--network", id, "-v", id + "-store:/store", "-u", "0"}
		for _, e := range append([]string{"BUCKET=backups", "S3_ENDPOINT=http://unused", "PROJECT=alpha", "ADDON=alpha-pg", "RETENTION_DAYS=0", "BACKUP_ENCRYPTION_KEY=" + key,
			"POSTGRES_HOST=" + id + "-" + c, "POSTGRES_USER=kuso", "POSTGRES_DB=app", "POSTGRES_PASSWORD=pw"}, extra...) {
			args = append(args, "-e", e)
		}
		return run(append(args, "--entrypoint", "sh", image, "-c", fakeS3Shell+sh)...)
	}
	if out, err := inImage("old", script); err != nil {
		t.Fatalf("backup run: %v\n%s", err, out)
	}
	dump := func(suffix string) string {
		t.Helper()
		out, err := inImage("old", `cd /store/backups && ls alpha/alpha-pg/*Z`+suffix)
		if err != nil {
			t.Fatalf("no dump %s: %v\n%s", suffix, err, out)
		}
		return "KEY=" + out
	}
	dump(".db-host=elsewhere.sql.gz")
	restore := func(key string, extra ...string) {
		t.Helper()
		p, _ := backup.NewDefaultRegistry().For("postgres")
		if out, err := inImage("new", p.RestoreScript(), append([]string{key}, extra...)...); err != nil {
			t.Fatalf("restore %s %v: %v\n%s", key, extra, err, out)
		}
	}
	start("new")

	// Into another addon: the data and the database's settings, not the roles.
	sql("new", "app", `CREATE DATABASE other`)
	restore(dump(".sql.gz"), "POSTGRES_DB=other", "RESTORE_STRIP_OWNERSHIP=1")
	if got := sql("new", "other", `SELECT count(*), current_setting('search_path'), (SELECT count(*) FROM pg_roles WHERE rolname LIKE 'rep%') FROM orders`); got != "2|shop, public|0" {
		t.Errorf("restored into another addon: %s", got)
	}

	// A drill restores on the live server and must leave its roles alone.
	sql("new", "app", `CREATE DATABASE drill`)
	p, _ := backup.NewDefaultRegistry().For("postgres")
	if out, err := inImage("new", p.RestoreScript(), dump(".sql.gz"), "POSTGRES_DB=drill", "RESTORE_NO_GLOBALS=1"); err == nil || !strings.Contains(out, "does not exist") {
		t.Errorf("drill of a dump granting to a missing role: %v\n%s", err, out)
	}
	if got := sql("new", "app", `SELECT count(*) FROM pg_roles WHERE rolname LIKE 'rep%'`); got != "0" {
		t.Errorf("the drill made roles on the live server")
	}

	restore(dump(".sql.gz"))
	for q, want := range map[string]string{
		`SELECT count(*) FROM orders`:               "2",
		`SELECT current_setting('app.tenant')`:      "it's 100%",
		`SELECT current_setting('search_path')`:     "shop, public",
		`SELECT convert_from(lo_get(4242), 'UTF8')`: "blob",
		`SELECT nextval('shop.orders_id_seq')`:      "3",
		`SELECT has_table_privilege('rep''orting', 'shop.orders', 'SELECT') AND pg_has_role('rep''orting', 'reporters', 'MEMBER') AND has_database_privilege('rep''orting', 'app', 'CREATE')`: "t",
		`SELECT rolconnlimit FROM pg_roles WHERE rolname = 'rep''orting'`:                                                                                              "7",
		`SELECT string_agg(c, ',' ORDER BY c) FROM pg_db_role_setting s, unnest(setconfig) c WHERE setrole = (SELECT oid FROM pg_roles WHERE rolname = 'rep''orting')`: "statement_timeout=5s,work_mem=8MB",
		`SELECT count(*) FROM pg_db_role_setting s, unnest(setconfig) c WHERE c LIKE 'default_transaction_read_only%'`:                                                 "0",
	} {
		if got := sql("new", "app", q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
	if out, err := run("exec", "-e", "PGPASSWORD=rep-pw", id+"-new", "psql", "-X", "-h", "127.0.0.1", "-U", "rep'orting", "-d", "app", "-tAc", "SELECT count(*) FROM shop.orders"); err != nil || out != "2" {
		t.Errorf("the extra role can't use its old password: %v %s", err, out)
	}

	// The large objects bring their own BEGIN/COMMIT; a failure after them must
	// still roll everything back.
	sql("new", "app", `UPDATE orders SET v = 'live'`)
	if out, err := inImage("new", `cd /store/backups/alpha/alpha-pg && { openssl enc -d -aes-256-cbc -pbkdf2 -iter 100000 -md sha256 -pass env:BACKUP_ENCRYPTION_KEY -in "/store/backups/${KEY}" | gunzip -c; echo 'SELECT 1/0;'; } | gzip > bad.sql.gz
export KEY=alpha/alpha-pg/bad.sql.gz
`+p.RestoreScript(), dump(".sql.gz"), "ALLOW_UNVERIFIED=1"); err == nil {
		t.Errorf("a failing dump was restored:\n%s", out)
	}
	if out, err := inImage("new", `cd /store/backups/alpha/alpha-pg && openssl enc -d -aes-256-cbc -pbkdf2 -iter 100000 -md sha256 -pass env:BACKUP_ENCRYPTION_KEY -in "/store/backups/${KEY}" | head -c 900 > cut.sql.gz
export KEY=alpha/alpha-pg/cut.sql.gz
`+p.RestoreScript(), dump(".sql.gz"), "ALLOW_UNVERIFIED=1"); err == nil || !strings.Contains(out, "truncated") {
		t.Errorf("a truncated dump: %v\n%s", err, out)
	}
	if got := sql("new", "app", `SELECT string_agg(DISTINCT v, ',') FROM orders`); got != "live" {
		t.Errorf("a failed restore left %q, want the live rows", got)
	}

	restore(dump(`.db-my-shop\ 2.sql.gz`), "POSTGRES_DB=my-shop 2", "RESTORE_ADMIN_DB=app")
	if got := sql("new", "my-shop 2", `SELECT id FROM t`); got != "9" {
		t.Errorf("second database: %s", got)
	}
	restore(dump(".db-postgres.sql.gz"), "POSTGRES_DB=postgres", "RESTORE_ADMIN_DB=app")
	if got := sql("new", "postgres", `SELECT id FROM stray`); got != "3" {
		t.Errorf("maintenance database: %s", got)
	}

	// A conn role that is no superuser (appRole, HA) still backs up, with its
	// database's settings and without roles it could not have made.
	sql("old", "app", `CREATE ROLE plain LOGIN PASSWORD 'pw'`)
	sql("old", "app", `CREATE DATABASE plain OWNER plain`)
	sql("old", "plain", `ALTER DATABASE plain SET timezone TO 'Europe/Sofia'`)
	if out, err := inImage("old", `rm -rf /store/backups/alpha/plain
`+script, "ADDON=plain", "POSTGRES_USER=plain", "POSTGRES_DB=plain"); err == nil {
		t.Logf("backup as a plain role:\n%s", out)
	}
	out, err := inImage("old", `openssl enc -d -aes-256-cbc -pbkdf2 -iter 100000 -md sha256 -pass env:BACKUP_ENCRYPTION_KEY -in /store/backups/alpha/plain/*Z.sql.gz | gunzip -c | grep kuso_globals`)
	if err != nil || !strings.Contains(out, "Europe/Sofia") || strings.Contains(out, "CREATE ROLE") {
		t.Errorf("globals of a plain role's dump: %v\n%s", err, out)
	}
}
