package backup

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Restoring over a database a migration has changed since the dump: without
// replace it must roll back and name the way out, with replace the result is
// the dump and nothing else. As the plain owner role an appRole addon uses.
func TestPostgresRestoreReplace_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	c := fmt.Sprintf("kuso-replace-%d", rand.Int64())
	docker := func(args ...string) (string, error) {
		out, err := exec.Command("docker", args...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := docker(args...)
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
		return out
	}
	must("run", "-d", "--name", c, "-e", "POSTGRES_PASSWORD=x", "-e", "POSTGRES_DB=app", "postgres:16")
	t.Cleanup(func() { _, _ = docker("rm", "-fv", c) })
	for i := 0; ; i++ {
		if _, err := docker("exec", c, "pg_isready", "-h", "127.0.0.1", "-d", "app"); err == nil {
			break
		}
		if i > 120 {
			t.Fatal("postgres never came up")
		}
		time.Sleep(500 * time.Millisecond)
	}
	sqlAs := func(user, q string) string {
		t.Helper()
		return must("exec", "-e", "PGPASSWORD=pw", c, "psql", "-X", "-h", map[bool]string{true: "/var/run/postgresql", false: "127.0.0.1"}[user == "postgres"], "-U", user, "-d", "app", "-v", "ON_ERROR_STOP=1", "-tAc", q)
	}
	sqlAs("postgres", `CREATE ROLE kuso LOGIN PASSWORD 'pw'`)
	sqlAs("postgres", `ALTER DATABASE app OWNER TO kuso`)
	sqlAs("kuso", `CREATE EXTENSION hstore`)
	sqlAs("kuso", `CREATE TYPE mood AS ENUM ('ok'); CREATE FUNCTION f(i int) RETURNS int LANGUAGE sql AS 'SELECT i'; CREATE TABLE a (id serial PRIMARY KEY, m mood, h hstore); INSERT INTO a (m, h) VALUES ('ok', 'k=>v'); CREATE SCHEMA s; CREATE TABLE s.b (id int)`)

	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		must("cp", filepath.Join(dir, name), c+":/usr/local/bin/"+name)
	}
	write("aws", `#!/bin/bash
src=${@: -2:1}; dst=${@: -1}
case "$src" in *.manifest.json) printf '{"sha256":"%s"}' "$(sha256sum /dump.gz | cut -d' ' -f1)" > "$dst" ;; *) cp /dump.gz "$dst" ;; esac
`)
	// With HALF set, a reader that dies between two statements of the dump.
	write("gunzip", `#!/bin/bash
if [ -n "$HALF" ] && [ "$1" = -c ]; then /usr/bin/gunzip -c "$2" | sed '/^-- Name: .* Type: CONSTRAINT/,$d'; exit 137; fi
exec /usr/bin/gunzip "$@"
`)
	write("restore.sh", postgresProducer{}.RestoreScript())
	must("exec", "-e", "PGPASSWORD=pw", c, "bash", "-c", "set -o pipefail; pg_dump --clean --if-exists -h 127.0.0.1 -U kuso app | gzip > /dump.gz")
	restore := func(env ...string) (string, error) {
		args := []string{"exec", "-e", "KEY=k", "-e", "BUCKET=b", "-e", "S3_ENDPOINT=e", "-e", "POSTGRES_HOST=127.0.0.1", "-e", "POSTGRES_USER=kuso", "-e", "POSTGRES_DB=app", "-e", "POSTGRES_PASSWORD=pw"}
		for _, e := range env {
			args = append(args, "-e", e)
		}
		return docker(append(args, c, "bash", "/usr/local/bin/restore.sh")...)
	}

	sqlAs("kuso", `CREATE TABLE newer (a_id int REFERENCES a(id)); CREATE VIEW v AS SELECT id, m FROM a; CREATE FUNCTION g(x mood) RETURNS mood LANGUAGE sql AS 'SELECT x'; CREATE TYPE newtype AS (x int); CREATE SCHEMA s2; CREATE TABLE s2.t (id int); DELETE FROM a`)
	out, err := restore()
	if err == nil || !strings.Contains(out, "replace") {
		t.Errorf("restore without replace: err=%v, must fail and name replace:\n%s", err, out)
	}
	if got := sqlAs("kuso", `SELECT count(*) FROM a`); got != "0" {
		t.Errorf("the failed restore was not rolled back: %s rows", got)
	}
	sqlAs("kuso", `CREATE COLLATION later_coll (provider = icu, locale = 'und'); CREATE TEXT SEARCH CONFIGURATION later_ts (copy = simple); CREATE PUBLICATION later_pub; SELECT lo_from_bytea(0, 'later')`)
	if out, err := restore("RESTORE_REPLACE=1", "HALF=1"); err == nil {
		t.Errorf("a restore whose reader died halfway passed:\n%s", out)
	}
	if got := sqlAs("kuso", `SELECT count(*) FROM a`) + sqlAs("kuso", `SELECT count(*) FROM newer`); got != "00" {
		t.Errorf("half a dump was committed: %s", got)
	}
	if out, err = restore("RESTORE_REPLACE=1"); err != nil {
		t.Fatalf("restore with replace: %v\n%s", err, out)
	}
	for q, want := range map[string]string{
		`SELECT m || (h -> 'k') FROM a`: "okv",
		`SELECT to_regclass('newer') IS NULL AND to_regclass('v') IS NULL AND to_regnamespace('s2') IS NULL AND to_regtype('newtype') IS NULL AND to_regproc('g') IS NULL`:                                                                   "t",
		`SELECT (SELECT count(*) FROM pg_collation WHERE collname = 'later_coll') + (SELECT count(*) FROM pg_ts_config WHERE cfgname = 'later_ts') + (SELECT count(*) FROM pg_publication) + (SELECT count(*) FROM pg_largeobject_metadata)`: "0",
		`SELECT to_regclass('s.b') IS NOT NULL AND f(1) = 1`:                                                                             "t",
		`SELECT count(*) FROM pg_extension WHERE extname = 'hstore'`:                                                                     "1",
		`INSERT INTO a (m) VALUES ('ok') RETURNING id`:                                                                                   "2\nINSERT 0 1",
		`SELECT nspowner::regrole || ' ' || has_schema_privilege('kuso', 'public', 'create') FROM pg_namespace WHERE nspname = 'public'`: "pg_database_owner true",
	} {
		if got := sqlAs("kuso", q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
	// Onto itself again: nothing to replace must work too.
	if out, err := restore("RESTORE_REPLACE=1"); err != nil {
		t.Errorf("second replace: %v\n%s", err, out)
	}
}
