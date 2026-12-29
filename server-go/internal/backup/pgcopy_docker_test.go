package backup

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

// pgLab is a source (16) and a destination (17 or 18) Postgres set up as the
// chart's init scripts do, each with "kgis": an untrusted extension with a
// configuration table, the shape PostGIS has.
type pgLab struct {
	t      *testing.T
	docker string
	id     string
	dir    string
}

const kgisSQL = `CREATE TABLE spatial_ref_sys (srid int PRIMARY KEY, name text);
INSERT INTO spatial_ref_sys VALUES (1, 'shipped');
SELECT pg_catalog.pg_extension_config_dump('spatial_ref_sys', 'WHERE srid >= 1000');
CREATE FUNCTION kgis_f(int) RETURNS int LANGUAGE sql AS 'SELECT $1 + 1';
GRANT SELECT ON spatial_ref_sys TO PUBLIC;
`

func newPGLab(t *testing.T) *pgLab {
	t.Helper()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("KUSO_TEST_DOCKER is set but docker is not on PATH")
	}
	l := &pgLab{t: t, docker: docker, id: fmt.Sprintf("kuso-pgcopy-%d", os.Getpid()) + "-" + strings.ToLower(t.Name()[4:10]), dir: t.TempDir()}
	if err := os.Chmod(l.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l.must("network", "create", l.id)
	t.Cleanup(func() {
		_, _ = l.run("rm", "-fv", l.id+"-src", l.id+"-dst")
		_, _ = l.run("network", "rm", l.id)
	})
	l.write("kgis.control", "default_version = '1.0'\nrelocatable = false\n")
	l.write("kgis--1.0.sql", kgisSQL)
	return l
}

func (l *pgLab) run(args ...string) (string, error) {
	out, err := exec.Command(l.docker, args...).CombinedOutput()
	return string(out), err
}

func (l *pgLab) must(args ...string) string {
	l.t.Helper()
	out, err := l.run(args...)
	if err != nil {
		l.t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(out)
}

func (l *pgLab) write(name, body string) {
	l.t.Helper()
	if err := os.WriteFile(filepath.Join(l.dir, name), []byte(body), 0o644); err != nil {
		l.t.Fatal(err)
	}
}

func (l *pgLab) server(role string, major int) {
	l.t.Helper()
	ext := fmt.Sprintf("/usr/share/postgresql/%d/extension/", major)
	l.must("run", "-d", "--name", l.id+"-"+role, "--network", l.id, "-e", "POSTGRES_PASSWORD=pw", "-e", "POSTGRES_DB=app",
		"-v", filepath.Join(l.dir, "kgis.control")+":"+ext+"kgis.control:ro",
		"-v", filepath.Join(l.dir, "kgis--1.0.sql")+":"+ext+"kgis--1.0.sql:ro", fmt.Sprintf("postgres:%d", major))
}

// What 10-kuso-app-role.sh and 20-kuso-variant.sh do.
const pgLabInit = `set -e
export PGPASSWORD=pw
ready() { for i in $(seq 1 60); do psql -h "$1" -U postgres -d app -c 'select 1' >/dev/null 2>&1 && return; sleep 1; done; echo "$1 never ready"; exit 1; }
init() {
  ready "$1"
  psql -q -v ON_ERROR_STOP=1 -h "$1" -U postgres -d app -c "CREATE ROLE kuso LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD 'pw'" -c "ALTER DATABASE app OWNER TO kuso" -c "ALTER SCHEMA public OWNER TO kuso"
  for db in template1 app; do
    psql -q -v ON_ERROR_STOP=1 -h "$1" -U postgres -d $db -c "CREATE EXTENSION kgis SCHEMA public" -c "GRANT SELECT, INSERT, UPDATE, DELETE ON spatial_ref_sys TO kuso"
  done
}
q() { psql -X -qAt -v ON_ERROR_STOP=1 -h "$1" -U kuso -d app -c "$2"; }
`

const pgLabData = `
psql -q -v ON_ERROR_STOP=1 -h "$S" -U kuso -d app <<'SQL'
CREATE EXTENSION hstore;
CREATE SCHEMA ext; CREATE EXTENSION citext SCHEMA ext;
CREATE SCHEMA s;
CREATE TABLE s.a (id bigserial PRIMARY KEY, h hstore, e ext.citext NOT NULL DEFAULT 'x', g int DEFAULT kgis_f(1));
INSERT INTO s.a (h) SELECT 'k=>v' FROM generate_series(1, 40);
CREATE TABLE part (id int, d date) PARTITION BY RANGE (d);
CREATE TABLE part1 PARTITION OF part FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
INSERT INTO part SELECT g, '2026-05-01' FROM generate_series(1, 7) g;
CREATE VIEW v AS SELECT count(*) AS n FROM s.a;
CREATE FUNCTION tf() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END';
CREATE TRIGGER tr BEFORE INSERT ON s.a FOR EACH ROW EXECUTE FUNCTION tf();
INSERT INTO spatial_ref_sys VALUES (2000, 'custom');
SELECT lo_from_bytea(0, 'blob');
SQL
`

// The upgrade copy, run for real over a major version, twice: the second
// pass replaces the first, and must fail when the two databases differ.
func TestUpgradeScript_Docker(t *testing.T) {
	t.Parallel()
	l := newPGLab(t)
	l.server("src", 16)
	l.server("dst", 18)
	l.write("upgrade.sh", UpgradeScript())
	out, err := l.run("run", "--rm", "--network", l.id, "-v", l.dir+":/fx:ro", "-e", "S="+l.id+"-src", "-e", "D="+l.id+"-dst",
		"--entrypoint", "bash", testsh.BackupImage(t, l.docker), "-c", pgLabInit+`
init "$S"; init "$D"
`+pgLabData+`
export SRC_HOST="$S" SRC_USER=kuso SRC_DB=app SRC_PASSWORD=pw DST_HOST="$D" DST_USER=kuso DST_DB=app DST_PASSWORD=pw DST_ADMIN_USER=postgres DST_ADMIN_PASSWORD=pw UPGRADE_VOLUME_BYTES=5368709120
set +e
sh /fx/upgrade.sh; echo "FIRST_RC=$?"
q "$S" "INSERT INTO s.a (h) SELECT 'k=>v' FROM generate_series(1, 5); DROP VIEW v; INSERT INTO spatial_ref_sys VALUES (2001, 'custom2')"
q "$D" "CREATE TABLE stray (id int)"
UPGRADE_FROZEN=1 sh /fx/upgrade.sh; echo "FROZEN_RC=$?"
echo "ROWS=$(q "$D" "select count(*) from s.a")/$(q "$D" "select count(*) from part")/$(q "$D" "select string_agg(srid::text, ',' order by srid) from spatial_ref_sys")/$(q "$D" "select to_regclass('stray') is null")"
echo "NEXT=$(q "$D" "insert into s.a (h) values ('') returning id")"
echo "SUPER=$(q "$D" "select rolsuper from pg_roles where rolname = current_user")"
psql -q -h "$S" -U postgres -c "CREATE DATABASE other"
sh /fx/upgrade.sh; echo "OTHER_RC=$?"
psql -q -h "$S" -U postgres -c "DROP DATABASE other"
psql -q -h "$S" -U postgres -d postgres -c "CREATE TABLE forgotten (id int)"
sh /fx/upgrade.sh; echo "MAINT_RC=$?"
psql -q -h "$S" -U postgres -d postgres -c "DROP TABLE forgotten"
UPGRADE_VOLUME_BYTES=1000 sh /fx/upgrade.sh; echo "DISK_RC=$?"
`)
	if err != nil {
		t.Fatalf("upgrade run: %v\n%s", err, out)
	}
	for _, want := range []string{
		"FIRST_RC=0", "UPGRADE_RESULT tables=2 rows=47", "FROZEN_RC=0", "UPGRADE_RESULT tables=2 rows=52",
		"ROWS=45/7/1,2000,2001/t", "NEXT=46", "SUPER=f",
		"UPGRADE_ERROR: the addon holds more databases (other)", "OTHER_RC=2",
		"UPGRADE_ERROR: the addon also holds tables in the database postgres", "MAINT_RC=2",
		"UPGRADE_ERROR: the data would fill more than 80%", "DISK_RC=2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "UPGRADE_DRIFT") {
		t.Errorf("a quiet source must compare equal:\n%s", out)
	}
}

// What outlives every table, function and type must not stop the second copy,
// which every switch makes. As the superuser, who can create all of it.
func TestUpgradeScriptRepeatsWithOtherObjects_Docker(t *testing.T) {
	t.Parallel()
	l := newPGLab(t)
	l.server("src", 16)
	l.server("dst", 17)
	l.write("upgrade.sh", UpgradeScript())
	out, err := l.run("run", "--rm", "--network", l.id, "-v", l.dir+":/fx:ro", "-e", "S="+l.id+"-src", "-e", "D="+l.id+"-dst",
		"--entrypoint", "bash", testsh.BackupImage(t, l.docker), "-c", pgLabInit+`
init "$S"; init "$D"
psql -q -h "$S" -U postgres -c "ALTER ROLE kuso SUPERUSER"; psql -q -h "$D" -U postgres -c "ALTER ROLE kuso SUPERUSER"
`+pgLabData+`
psql -q -v ON_ERROR_STOP=1 -h "$S" -U kuso -d app <<'SQL'
CREATE PUBLICATION pub FOR TABLE s.a;
CREATE SUBSCRIPTION sub CONNECTION 'host=192.0.2.1 dbname=x' PUBLICATION p WITH (connect = false, slot_name = 'theirs');
CREATE COLLATION ci (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
CREATE TABLE named (n text COLLATE ci);
CREATE TEXT SEARCH DICTIONARY "My Dict" (template = simple);
CREATE TEXT SEARCH CONFIGURATION bg (copy = simple);
ALTER TEXT SEARCH CONFIGURATION bg ALTER MAPPING FOR word WITH "My Dict";
CREATE EXTENSION postgres_fdw;
CREATE SERVER "Far" FOREIGN DATA WRAPPER postgres_fdw OPTIONS (host 'h');
CREATE USER MAPPING FOR kuso SERVER "Far" OPTIONS (user 'u');
CREATE FOREIGN TABLE far (i int) SERVER "Far";
CREATE FOREIGN DATA WRAPPER bare;
CREATE OPERATOR === (leftarg = text, rightarg = text, function = texteq);
CREATE OPERATOR FAMILY fam USING btree;
CREATE OPERATOR CLASS cls FOR TYPE int USING btree FAMILY fam AS OPERATOR 1 <, OPERATOR 2 <=, OPERATOR 3 =, OPERATOR 4 >=, OPERATOR 5 >, FUNCTION 1 btint4cmp(int, int);
CREATE CAST (int AS bit varying) WITH INOUT;
CREATE CONVERSION conv FOR 'LATIN1' TO 'UTF8' FROM iso8859_1_to_utf8;
CREATE ACCESS METHOD am2 TYPE TABLE HANDLER heap_tableam_handler;
CREATE FUNCTION et() RETURNS event_trigger LANGUAGE plpgsql AS 'BEGIN END';
CREATE EVENT TRIGGER ev ON ddl_command_end EXECUTE FUNCTION et();
SQL
export SRC_HOST="$S" SRC_USER=kuso SRC_DB=app SRC_PASSWORD=pw DST_HOST="$D" DST_USER=kuso DST_DB=app DST_PASSWORD=pw
set +e
sh /fx/upgrade.sh; echo "FIRST_RC=$?"
UPGRADE_FROZEN=1 sh /fx/upgrade.sh; echo "FROZEN_RC=$?"
for h in "$S" "$D"; do
  /usr/libexec/postgresql17/pg_dump --no-owner --no-acl -h "$h" -U kuso app | grep -vE '^(--|SET transaction_timeout|.(un)?restrict )' > "/tmp/$h"
done
diff "/tmp/$S" "/tmp/$D"; echo "SAME_RC=$?"
`)
	if err != nil {
		t.Fatalf("upgrade run: %v\n%s", err, out)
	}
	if strings.Contains(out, "transaction in progress") {
		t.Errorf("the copy is not one transaction:\n%s", out)
	}
	for _, want := range []string{"FIRST_RC=0", "FROZEN_RC=0", "SAME_RC=0"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// A frozen copy that does not match is a failure, a live one only a report.
func TestUpgradeScriptMismatch_Docker(t *testing.T) {
	t.Parallel()
	l := newPGLab(t)
	l.server("src", 16)
	l.server("dst", 17)
	// The comparison runs against a source that moved after the dump.
	script := strings.Replace(UpgradeScript(), `echo "==> comparing"`, `src -c "INSERT INTO s.a (h) VALUES ('')"`, 1)
	l.write("upgrade.sh", script)
	out, err := l.run("run", "--rm", "--network", l.id, "-v", l.dir+":/fx:ro", "-e", "S="+l.id+"-src", "-e", "D="+l.id+"-dst",
		"--entrypoint", "bash", testsh.BackupImage(t, l.docker), "-c", pgLabInit+`
init "$S"; init "$D"
`+pgLabData+`
export SRC_HOST="$S" SRC_USER=kuso SRC_DB=app SRC_PASSWORD=pw DST_HOST="$D" DST_USER=kuso DST_DB=app DST_PASSWORD=pw DST_ADMIN_USER=postgres DST_ADMIN_PASSWORD=pw
set +e
sh /fx/upgrade.sh; echo "LIVE_RC=$?"
UPGRADE_FROZEN=1 sh /fx/upgrade.sh; echo "FROZEN_RC=$?"
`)
	if err != nil {
		t.Fatalf("upgrade run: %v\n%s", err, out)
	}
	for _, want := range []string{"LIVE_RC=0", "UPGRADE_DRIFT: ", "FROZEN_RC=2", "UPGRADE_ERROR: the copy does not match the source (source has: sequence s.a_id_seq "} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// An in-place restore of a database whose extension the app role can't drop.
func TestPostgresRestoreKeepsExtensions_Docker(t *testing.T) {
	t.Parallel()
	l := newPGLab(t)
	l.server("src", 16)
	l.write("restore.sh", postgresProducer{}.RestoreScript())
	l.write("aws", `#!/bin/bash
src=${@: -2:1}; dst=${@: -1}
case "$src" in *.manifest.json) printf '{"sha256":"%s"}' "$(sha256sum /tmp/in.gz | cut -d' ' -f1)" > "$dst" ;; *) cp /tmp/in.gz "$dst" ;; esac
`)
	out, err := l.run("run", "--rm", "--network", l.id, "-v", l.dir+":/fx:ro", "-e", "S="+l.id+"-src", "-e", "D="+l.id+"-src",
		"--entrypoint", "bash", testsh.BackupImage(t, l.docker), "-c", pgLabInit+`
init "$S"
`+pgLabData+`
mkdir -p /tmp/bin && cp /fx/aws /tmp/bin/aws && chmod +x /tmp/bin/aws && export PATH=/tmp/bin:$PATH
/usr/libexec/postgresql16/pg_dump --clean --if-exists -h "$S" -U kuso app | gzip > /tmp/in.gz
q "$S" "DELETE FROM s.a; UPDATE spatial_ref_sys SET name = 'changed' WHERE srid = 2000; INSERT INTO spatial_ref_sys VALUES (3000, 'later')"
export KEY=k BUCKET=b S3_ENDPOINT=e POSTGRES_HOST="$S" POSTGRES_USER=kuso POSTGRES_PASSWORD=pw POSTGRES_DB=app
set +e
sh /fx/restore.sh; echo "RC=$?"
echo "ROWS=$(q "$S" "select count(*) from s.a")/$(q "$S" "select string_agg(srid || name, ',' order by srid) from spatial_ref_sys")"
RESTORE_REPLACE=1 sh /fx/restore.sh; echo "REPLACE_RC=$?"
# A restore drill's scratch database: made from template1 by the superuser.
psql -q -h "$S" -U postgres -c "CREATE DATABASE drill OWNER kuso"
POSTGRES_DB=drill sh /fx/restore.sh; echo "DRILL_RC=$?"
`)
	if err != nil {
		t.Fatalf("restore run: %v\n%s", err, out)
	}
	for _, want := range []string{"RC=0", "ROWS=40/1shipped,2000custom", "REPLACE_RC=0", "DRILL_RC=0"} {
		if !strings.Contains(out, "\n"+want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
