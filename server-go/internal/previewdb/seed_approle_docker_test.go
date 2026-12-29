package previewdb

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/testsh"
)

// The seed, run for real: a source whose app role is not a superuser is
// copied into a clone whose app role isn't either, with trusted and
// untrusted extensions, twice (a resync replays --clean over its own copy).
func TestSeedScript_AppRoleClone_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("KUSO_TEST_DOCKER is set but docker is not on PATH")
	}
	run := func(args ...string) (string, error) {
		out, err := exec.Command(docker, args...).CombinedOutput()
		return string(out), err
	}
	id := fmt.Sprintf("kuso-seed-%d", time.Now().UnixNano())
	if out, err := run("network", "create", id); err != nil {
		t.Fatalf("network: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_, _ = run("rm", "-fv", id+"-pg")
		_, _ = run("network", "rm", id)
	})
	if out, err := run("run", "-d", "--name", id+"-pg", "--network", id,
		"-e", "POSTGRES_USER=postgres", "-e", "POSTGRES_PASSWORD=pw", "postgres:16-alpine"); err != nil {
		t.Fatalf("start postgres: %v\n%s", err, out)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "seed.sh"), []byte(seedScript), 0o644); err != nil {
		t.Fatal(err)
	}
	setup := `set -e
export PGPASSWORD=pw
for i in $(seq 1 60); do psql -h "$H" -U postgres -c 'select 1' >/dev/null 2>&1 && break; sleep 1; done
for db in src dst; do
  psql -q -h "$H" -U postgres -c "CREATE DATABASE $db"
  # What the chart's 10-kuso-app-role.sh does.
  psql -q -h "$H" -U postgres -d $db -c "CREATE ROLE app_$db LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD 'pw'" \
    -c "ALTER DATABASE $db OWNER TO app_$db" -c "ALTER SCHEMA public OWNER TO app_$db"
done
psql -q -v ON_ERROR_STOP=1 -h "$H" -U app_src -d src <<'SQL'
CREATE EXTENSION pgcrypto; CREATE EXTENSION citext; CREATE EXTENSION hstore; CREATE EXTENSION "uuid-ossp"; CREATE EXTENSION pg_trgm;
CREATE SCHEMA app;
CREATE TABLE app.users (id bigserial PRIMARY KEY, email citext UNIQUE, tok uuid DEFAULT gen_random_uuid(), body text);
INSERT INTO app.users (email, body) SELECT 'u'||g||'@x', E'DROP EXTENSION IF EXISTS earthdistance;' FROM generate_series(1,50) g;
CREATE INDEX ON app.users USING gin (body gin_trgm_ops);
CREATE FUNCTION app.f() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END';
CREATE TRIGGER tr BEFORE INSERT ON app.users FOR EACH ROW EXECUTE FUNCTION app.f();
CREATE VIEW public.v AS SELECT count(*) FROM app.users;
CREATE MATERIALIZED VIEW public.mv AS SELECT count(*) AS n FROM app.users;
SELECT lo_from_bytea(0, 'blob');
SQL
cat > /tmp/seed_env <<'ENV'
export SRC_HOST="$H" SRC_USER=app_src SRC_DB=src SRC_PASSWORD=pw DST_HOST="$H" DST_USER=app_dst DST_DB=dst DST_PASSWORD=pw
ENV
. /tmp/seed_env
count() { psql -qAt -h "$H" -U app_dst -d dst -c "select (select n from public.mv)||'/'||(select count(*) from app.users)"; }
set +e
sh /fx/seed.sh; echo "TRUSTED_RC=$?"; echo "TRUSTED=$(count)"
# An admin added untrusted extensions to the source.
psql -q -h "$H" -U postgres -d src -c "CREATE EXTENSION cube" -c "CREATE EXTENSION earthdistance" -c "CREATE EXTENSION pg_stat_statements"
psql -q -h "$H" -U app_src -d src -c "CREATE TABLE app.places (id int, p earth); INSERT INTO app.places VALUES (1, ll_to_earth(42,23))"
export DST_ADMIN_USER=postgres DST_ADMIN_PASSWORD=pw
sh /fx/seed.sh; echo "UNTRUSTED_RC=$?"; echo "UNTRUSTED=$(count)"
sh /fx/seed.sh; echo "RESYNC_RC=$?"; echo "RESYNC=$(count)"
echo "PLACES=$(psql -qAt -h "$H" -U app_dst -d dst -c "select count(*) from app.places")"
echo "BODY=$(psql -qAt -h "$H" -U app_dst -d dst -c "select body from app.users where id=1")"
echo "SUPER=$(psql -qAt -h "$H" -U app_dst -d dst -c "select rolsuper from pg_roles where rolname=current_user")"
psql -h "$H" -U app_dst -d dst -c "COPY app.places FROM PROGRAM 'echo 1'" 2>&1 | sed 's/^/COPY: /'
`
	image := testsh.BackupImage(t, docker)
	out, err := run("run", "--rm", "--network", id, "-v", dir+":/fx:ro",
		"-e", "H="+id+"-pg", "--entrypoint", "sh", image, "-c", setup)
	if err != nil {
		t.Fatalf("seed run: %v\n%s", err, out)
	}
	for _, want := range []string{
		"TRUSTED_RC=0", "TRUSTED=50/50",
		"UNTRUSTED_RC=0", "UNTRUSTED=50/50",
		"RESYNC_RC=0", "RESYNC=50/50",
		"PLACES=1", "BODY=DROP EXTENSION IF EXISTS earthdistance;",
		"SUPER=f", "COPY: ERROR:  permission denied to COPY to or from an external program",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
