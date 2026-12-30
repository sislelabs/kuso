package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/testsh"
)

// schemaGenerations are the database shapes earlier releases ran: the
// release's schema.sql (testdata/schema_generations, taken with git show) and
// the numbered migrations it had, which never change once shipped.
var schemaGenerations = []struct {
	release    string
	schema     string
	migrations int
}{
	{"v0.64.0", "v0.63.0", 27},
	{"v0.63.0", "v0.63.0", 26},
	{"v0.61.1", "v0.61.1", 24},
	{"v0.60.0", "v0.60.0", 24},
	{"v0.59.0", "v0.59.0", 23},
	{"v0.58.1", "v0.58.1", 23},
	{"v0.58.0", "v0.58.0", 23},
	{"v0.55.0", "v0.55.0", 23},
	{"v0.54.0", "v0.54.0", 23},
	{"v0.53.1", "v0.53.1", 20},
	{"v0.46.0", "v0.53.1", 18},
	{"v0.42.0", "v0.42.0", 18},
	{"v0.41.0", "v0.34.0", 17},
	{"v0.34.0", "v0.34.0", 16},
	{"v0.27.8", "v0.27.8", 13},
	{"v0.22.17", "v0.22.17", 11},
}

// The newest release must be one of the generations, so the next schema
// change is tested against the dumps it is about to make old. hack/release.sh
// adds a release's schema in its own commit. KUSO_TEST_RELEASE_TAGS=1 (CI)
// fails instead of skipping in a checkout without tags.
func TestSchemaGenerations_CoverTheNewestRelease(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	skip := t.Skip
	if os.Getenv("KUSO_TEST_RELEASE_TAGS") != "" {
		skip = t.Fatal
	}
	tag, err := exec.Command("git", "describe", "--tags", "--abbrev=0", "--match", "v*").Output()
	if err != nil {
		skip("no release tags here")
	}
	release := strings.TrimSpace(string(tag))
	want, err := exec.Command("git", "show", release+":../../db/schema.sql").Output()
	if err != nil {
		want, err = exec.Command("git", "show", release+":server-go/internal/db/schema.sql").Output()
	}
	if err != nil {
		skip("release " + release + " is not in this clone")
	}
	for _, g := range schemaGenerations {
		if got, err := os.ReadFile(filepath.Join("testdata", "schema_generations", g.schema+".sql")); err != nil {
			t.Fatal(err)
		} else if bytes.Equal(got, want) {
			return
		}
	}
	t.Errorf("no entry of schemaGenerations has the schema of %s; add it: hack/schema-generation.py %s, with %s checked out", release, release, release)
}

// A control-plane dump of any earlier release must load into this one, over
// a running install (in place) and into a fresh one (a new box). A dump taken
// now must load into the older schema with that release's plain restore, and
// leave that release able to start on it.
func TestControlPlaneRestore_EveryGeneration_Docker(t *testing.T) {
	t.Parallel()
	pg := os.Getenv("KUSO_TEST_PG_CONTAINER")
	if os.Getenv("KUSO_TEST_DOCKER") == "" && pg == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker), or KUSO_TEST_PG_CONTAINER to a hack/testdb.sh container, to run it")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("KUSO_TEST_DOCKER is set but docker is not on PATH")
	}
	run := func(args ...string) (string, error) {
		out, err := exec.Command(docker, args...).CombinedOutput()
		return string(out), err
	}
	if pg == "" {
		pg = fmt.Sprintf("kuso-cpgen-%d", rand.Int64())
		if out, err := run("run", "-d", "--rm", "--name", pg, "-p", "127.0.0.1::5432", "-e", "POSTGRES_USER=kuso", "-e", "POSTGRES_PASSWORD=kuso",
			"--tmpfs", "/var/lib/postgresql/data",
			"postgres:16-alpine", "-c", "fsync=off", "-c", "synchronous_commit=off", "-c", "full_page_writes=off"); err != nil {
			t.Fatalf("start postgres: %v\n%s", err, out)
		}
		t.Cleanup(func() { _, _ = run("rm", "-fv", pg) })
	}
	portOut, err := run("port", pg, "5432/tcp")
	if err != nil {
		t.Fatalf("port: %v\n%s", err, portOut)
	}
	addr := strings.TrimSpace(strings.Split(portOut, "\n")[0])
	super := func(dbname, q string) (string, error) {
		return run("exec", "-e", "PGPASSWORD=kuso", pg, "psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-h", "127.0.0.1", "-U", "kuso", "-d", dbname, "-c", q)
	}
	// kuso's role is not the bootstrap superuser, as on CloudNativePG and
	// managed Postgres: extensions and the public schema may not be its own.
	const role = "cp_app"
	deadline := time.Now().Add(time.Minute)
	for {
		out, err := super("postgres", `DROP ROLE IF EXISTS cp_app; CREATE ROLE cp_app LOGIN PASSWORD 'pw'`)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("postgres never came up: %s", out)
		}
		time.Sleep(time.Second)
	}
	psql := func(t *testing.T, dbname, q string) string {
		t.Helper()
		out, err := run("exec", "-e", "PGPASSWORD=pw", pg, "psql", "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-h", "127.0.0.1", "-U", role, "-d", dbname, "-c", q)
		if err != nil {
			t.Fatalf("%s: psql %q: %v\n%s", dbname, q, err, out)
		}
		return strings.TrimSpace(out)
	}
	// pipe runs sql as the app role, going on after errors, and returns them.
	pipe := func(dbname, sql string) []string {
		cmd := exec.Command(docker, "exec", "-i", "-e", "PGPASSWORD=pw", pg, "psql", "-X", "-q", "-h", "127.0.0.1", "-U", role, "-d", dbname)
		cmd.Stdin = strings.NewReader(sql)
		out, _ := cmd.CombinedOutput()
		var errs []string
		for _, l := range strings.Split(string(out), "\n") {
			if strings.Contains(l, "ERROR:") {
				errs = append(errs, l)
			}
		}
		return errs
	}
	migrationFiles, err := filepath.Glob(filepath.Join("..", "..", "db", "migrations", "*.sql"))
	if err != nil || len(migrationFiles) == 0 {
		t.Fatalf("migrations: %v %d", err, len(migrationFiles))
	}
	sort.Strings(migrationFiles)
	// bootOld is what that release does at start: its schema, then the
	// migrations it knows that aren't recorded.
	bootOld := func(t *testing.T, dbname, schema string, migrations int) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("testdata", "schema_generations", schema+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range pipe(dbname, string(raw)) {
			if !strings.Contains(e, "already exists") && !strings.Contains(e, "multiple primary keys") {
				t.Fatalf("schema of %s on %s: %s", schema, dbname, e)
			}
		}
		psql(t, dbname, `CREATE TABLE IF NOT EXISTS "SchemaMigration" ("version" INTEGER PRIMARY KEY, "name" TEXT NOT NULL, "checksum" TEXT NOT NULL, "appliedAt" TIMESTAMPTZ NOT NULL DEFAULT now())`)
		recorded := "," + psql(t, dbname, `SELECT string_agg("version"::text, ',') FROM "SchemaMigration"`) + ","
		for _, f := range migrationFiles {
			base := filepath.Base(f)
			v, err := strconv.Atoi(base[:4])
			if err != nil {
				t.Fatal(err)
			}
			if v > migrations || strings.Contains(recorded, fmt.Sprintf(",%d,", v)) {
				continue
			}
			body, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if errs := pipe(dbname, string(body)); len(errs) > 0 {
				t.Fatalf("%s on %s: %v", base, dbname, errs)
			}
			sum := sha256.Sum256(body)
			psql(t, dbname, fmt.Sprintf(`INSERT INTO "SchemaMigration" ("version","name","checksum") VALUES (%d,'%s','%s')`,
				v, strings.TrimSuffix(base[5:], ".sql"), hex.EncodeToString(sum[:])))
		}
	}
	// boot is the current server's start.
	boot := func(t *testing.T, dbname string) {
		t.Helper()
		d, err := db.Open("postgres://" + role + ":pw@" + addr + "/" + dbname + "?sslmode=disable")
		if err != nil {
			t.Fatalf("this release does not start on %s: %v", dbname, err)
		}
		defer d.Close()
		if err := d.BuildDeferredIndexes(context.Background(), nil); err != nil {
			t.Fatalf("deferred indexes on %s: %v", dbname, err)
		}
	}
	create := func(t *testing.T, dbname string) {
		t.Helper()
		if out, err := super("postgres", "CREATE DATABASE "+dbname+" OWNER "+role); err != nil {
			t.Fatalf("create %s: %s", dbname, out)
		}
	}
	populate := func(t *testing.T, dbname, who string) {
		t.Helper()
		psql(t, dbname, fmt.Sprintf(`INSERT INTO "User" ("id","username","email","password","createdAt","updatedAt") VALUES ('u-%[1]s','%[1]s','%[1]s@x.y','h',now(),now())`, who))
		psql(t, dbname, fmt.Sprintf(`INSERT INTO "EnvHint" ("project","service","name","lastSeen") VALUES ('p','s','%s',now())`, who))
	}
	dump := func(t *testing.T, dbname string) {
		t.Helper()
		if out, err := run("exec", "-e", "PGPASSWORD=pw", pg, "sh", "-c",
			`set -eo pipefail; pg_dump --format=plain --no-owner --no-privileges --clean --if-exists --quote-all-identifiers --exclude-table-data-and-children='"LogLine"' -h 127.0.0.1 -U cp_app "$0" | gzip > "/tmp/$0.sql.gz"`, dbname); err != nil {
			t.Fatalf("dump %s: %v\n%s", dbname, err, out)
		}
	}
	restore := func(t *testing.T, from, into string) {
		t.Helper()
		sh := strings.Replace(secretRestoreScript, "/data/dump.sql.gz", "/tmp/"+from+".sql.gz", 1)
		sh = strings.Replace(sh, "sleep 10", "sleep 0", 1)
		if out, err := run("exec", "-e", "DSN=postgres://"+role+":pw@127.0.0.1:5432/"+into, pg, "sh", "-ec", sh); err != nil {
			t.Fatalf("restore %s into %s: %v\n%s", from, into, err, out)
		}
	}
	// shape is everything a restore followed by a start must bring back.
	shape := func(t *testing.T, dbname string) string {
		t.Helper()
		return psql(t, dbname, `
			SELECT 'col ' || table_name || '.' || column_name || ' ' || data_type FROM information_schema.columns WHERE table_schema = 'public' AND table_name !~ '^LogLine_'
			UNION SELECT 'con ' || conrelid::regclass || ' ' || contype::text || ' ' || pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = 'public'::regnamespace AND conrelid::regclass::text !~ 'LogLine_'
			UNION SELECT 'idx ' || indexname FROM pg_indexes WHERE schemaname = 'public' AND tablename !~ '^LogLine_'
			UNION SELECT 'trg ' || tgrelid::regclass || ' ' || pg_get_triggerdef(oid) FROM pg_trigger WHERE NOT tgisinternal
			UNION SELECT 'ext ' || extname FROM pg_extension
			UNION SELECT 'mig ' || "version" FROM "SchemaMigration"
			ORDER BY 1`)
	}
	names := func(t *testing.T, dbname string) string {
		t.Helper()
		return psql(t, dbname, `SELECT string_agg("username", ',' ORDER BY "username") FROM "User"`) + "|" +
			psql(t, dbname, `SELECT string_agg("name", ',' ORDER BY "name") FROM "EnvHint"`)
	}
	const recoveryCode = `INSERT INTO "UserRecoveryCode" ("userId","codeHash") VALUES ('u-%s','x')`

	t.Cleanup(func() { _, _ = super("postgres", "DROP DATABASE IF EXISTS current WITH (FORCE)") })
	create(t, "current")
	boot(t, "current")
	want := shape(t, "current")
	populate(t, "current", "now")
	psql(t, "current", fmt.Sprintf(recoveryCode, "now"))
	dump(t, "current")

	for _, g := range schemaGenerations {
		t.Run(g.release, func(t *testing.T) {
			t.Parallel()
			old := "old_" + strings.ReplaceAll(strings.TrimPrefix(g.release, "v"), ".", "_")
			live, fresh, back := old+"_live", old+"_fresh", old+"_back"
			t.Cleanup(func() {
				for _, d := range []string{old, live, fresh, back} {
					_, _ = super("postgres", "DROP DATABASE IF EXISTS "+d+" WITH (FORCE)")
				}
			})
			create(t, old)
			bootOld(t, old, g.schema, g.migrations)
			populate(t, old, "old")
			dump(t, old)

			// In place: a live database with rows, an extension we don't own,
			// and what an admin built on kuso's tables since the dump.
			create(t, live)
			if out, err := super(live, `CREATE EXTENSION pg_trgm`); err != nil {
				t.Fatalf("extension: %s", out)
			}
			boot(t, live)
			populate(t, live, "live")
			psql(t, live, fmt.Sprintf(recoveryCode, "live"))
			psql(t, live, `CREATE TYPE mood AS ENUM ('ok'); CREATE FUNCTION f() RETURNS mood LANGUAGE sql AS $$ SELECT 'ok'::mood $$;
				CREATE VIEW people AS SELECT "id", f() AS m FROM "User"; CREATE MATERIALIZED VIEW people_m AS SELECT * FROM people`)
			restore(t, old, live)
			if got := names(t, live); got != "old|old" {
				t.Errorf("in place: %s, want the dump's rows only", got)
			}
			boot(t, live)
			if got := shape(t, live); got != want {
				t.Errorf("in place: the schema differs from a fresh install:\n%s", lineDiff(want, got))
			}

			// A new box: the installer's empty database.
			create(t, fresh)
			boot(t, fresh)
			restore(t, old, fresh)
			boot(t, fresh)
			if got := names(t, fresh); got != "old|old" {
				t.Errorf("new box: %s", got)
			}
			if got := shape(t, fresh); got != want {
				t.Errorf("new box: the schema differs from a fresh install:\n%s", lineDiff(want, got))
			}

			create(t, back)
			bootOld(t, back, g.schema, g.migrations)
			populate(t, back, "back")
			// Releases before migration 0015 have a foreign key the dump
			// doesn't, so their runbook empties the schema first.
			wipe := ""
			if g.migrations < 15 {
				wipe = `echo 'DROP SCHEMA public CASCADE; CREATE SCHEMA public;';`
			}
			sh := `set -eo pipefail; { ` + wipe + ` gunzip -c /tmp/current.sql.gz; } | psql -q -v ON_ERROR_STOP=1 --single-transaction "$DSN"`
			if out, err := run("exec", "-e", "DSN=postgres://"+role+":pw@127.0.0.1:5432/"+back, pg, "sh", "-ec", sh); err != nil {
				t.Fatalf("rollback: %v\n%s", err, out)
			}
			if got := names(t, back); got != "now|now" {
				t.Errorf("rollback: %s", got)
			}
			bootOld(t, back, g.schema, g.migrations)
		})
	}
}

func lineDiff(want, got string) string {
	in := func(s string) map[string]bool {
		m := map[string]bool{}
		for _, l := range strings.Split(s, "\n") {
			m[l] = true
		}
		return m
	}
	w, g := in(want), in(got)
	var out []string
	for l := range w {
		if !g[l] {
			out = append(out, "missing: "+l)
		}
	}
	for l := range g {
		if !w[l] {
			out = append(out, "extra: "+l)
		}
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}
