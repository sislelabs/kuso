package handlers

import (
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/backup"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"

	"kuso/server/internal/testsh"
)

func TestParseDrillLog(t *testing.T) {
	t.Parallel()
	st := DrillStatus{Phase: "Succeeded"}
	parseDrillLog("==> restoring k\n==> done\nDRILL_RESULT tables=4 rows=1200\n", &st)
	if st.Tables == nil || *st.Tables != 4 || *st.Rows != 1200 || st.Message != "" {
		t.Errorf("success: %+v", st)
	}
	st = DrillStatus{Phase: "Failed"}
	parseDrillLog("DRILL_UNSUPPORTED: role app cannot CREATE DATABASE, so there is nowhere\n", &st)
	if st.Tables != nil || !strings.Contains(st.Message, "cannot CREATE DATABASE") {
		t.Errorf("unsupported: %+v", st)
	}
	st = DrillStatus{Phase: "Failed", Job: "j"}
	parseDrillLog("==> checksum MISMATCH: manifest=a actual=b — aborting\n", &st)
	if !strings.Contains(st.Message, "MISMATCH") {
		t.Errorf("mismatch: %+v", st)
	}
}

func TestNewestPrimaryDump(t *testing.T) {
	t.Parallel()
	items := []BackupObject{
		{Key: "p/a/20261102T030000Z.db-other.sql.gz"},
		{Key: "p/a/20261101T030000Z.sql.gz"},
		{Key: "p/a/20261031T030000Z.sql.gz"},
	}
	if got := newestPrimaryDump(items); got != "p/a/20261101T030000Z.sql.gz" {
		t.Errorf("got %q", got)
	}
}

func TestPreRestoreDumpsMarkedAndNotDrilled(t *testing.T) {
	t.Parallel()
	items := []BackupObject{
		{Key: "p/a/20261105T120001Z.db-other.sql.gz"},
		{Key: "p/a/20261105T120001Z.sql.gz"},
		{Key: "p/a/20261104T030000Z.sql.gz"},
		{Key: "p/a/20261103T030000Z.sql.gz"},
		{Key: "p/a/20261101T090000Z.sql.gz"},
	}
	snaps := []db.PreRestoreSnapshot{
		// Its run stamped one second after the restore started it.
		{Since: time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC), RestoredKey: "p/a/20261103T030000Z.sql.gz", RestoredBy: "sam"},
		// A snapshot that never landed: the next dump, hours later, is a nightly.
		{Since: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), RestoredKey: "p/a/x.sql.gz"},
	}
	applyPreRestoreMarks(items, snaps)
	for i, want := range []string{preRestoreKind, preRestoreKind, "", "", ""} {
		if items[i].Kind != want {
			t.Errorf("%s: kind %q, want %q", items[i].Key, items[i].Kind, want)
		}
	}
	if items[1].RestoredKey != "p/a/20261103T030000Z.sql.gz" || items[1].RestoredBy != "sam" {
		t.Errorf("marked item = %+v", items[1])
	}
	if got := newestPrimaryDump(items); got != "p/a/20261104T030000Z.sql.gz" {
		t.Errorf("drill picked %q, want the newest scheduled dump", got)
	}
}

func TestAddonVolumeBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		spec kube.KusoAddonSpec
		want int64
	}{
		{kube.KusoAddonSpec{}, 5 << 30},
		{kube.KusoAddonSpec{Size: "medium"}, 20 << 30},
		{kube.KusoAddonSpec{Size: "small", StorageSize: "50Gi"}, 50 << 30},
	} {
		if got := addonVolumeBytes(&kube.KusoAddon{Spec: tc.spec}); got != tc.want {
			t.Errorf("%+v: %d, want %d", tc.spec, got, tc.want)
		}
	}
}

// data-4: a killed drill's scratch copy is dropped by the next drill, does
// not block an upgrade, and no database that could be a live drill's (or
// isn't a drill's) goes.
func TestDrill_DropsDeadScratchDatabases(t *testing.T) {
	t.Parallel()
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Skip("no psql")
	}
	raw := os.Getenv("KUSO_TEST_PG_DSN")
	if raw == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	dsn, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := dsn.User.Password()
	live := strings.TrimPrefix(dsn.Path, "/")
	sql := func(q string) string {
		t.Helper()
		out, err := exec.Command(psql, "-X", "-qAt", "-v", "ON_ERROR_STOP=1", raw, "-c", q).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", q, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	now := time.Now().Unix()
	old, finished, other, next := now-90000, now-600, now-300, now
	name := func(stamp int64) string { return fmt.Sprintf("kuso_drill_%d", stamp) }
	keep := fmt.Sprintf("kuso_drill_app_%d", now)
	all := []string{name(old), name(finished), name(other), keep}
	t.Cleanup(func() {
		for _, d := range append(all, name(next)) {
			sql(`DROP DATABASE IF EXISTS "` + d + `"`)
		}
	})
	for _, d := range all {
		sql(`CREATE DATABASE "` + d + `"`)
	}
	// An app that may create in public must not get its code run by the admin.
	sql(`CREATE FUNCTION public.kuso_trap(bigint, numeric) RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'ran the app''s operator'; END $$;
		CREATE OPERATOR public.< (LEFTARG = bigint, RIGHTARG = numeric, FUNCTION = public.kuso_trap)`)
	t.Cleanup(func() { sql(`DROP FUNCTION public.kuso_trap CASCADE`) })
	env := append(os.Environ(), "POSTGRES_HOST="+dsn.Hostname(), "PGPORT="+dsn.Port(), "POSTGRES_USER="+dsn.User.Username(), "POSTGRES_PASSWORD="+pw,
		"POSTGRES_DB="+live, "SRC_DB="+live, "KEY=k", "DRILL_DB="+name(next), "DRILL_DEAD="+name(finished)+" "+keep+" postgres")
	sh := func(script string) string {
		t.Helper()
		cmd := testsh.Command(t, script)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return string(out)
	}

	_, line, _ := strings.Cut(backup.UpgradeScript(), "\nOTHERS=")
	line, _, _ = strings.Cut(line, "\n")
	others := sh(`src() { psql -X -qAt "` + raw + `" "$@"; }` + "\nOTHERS=" + line + "\necho \"${OTHERS}\"")
	if strings.Contains(others, name(old)) || !strings.Contains(others, keep) {
		t.Errorf("upgrade check lists %q; want %s and no drill copy", others, keep)
	}

	out := sh(drillScriptPrelude + `echo "PATH: $(pg_admin "${LIVE_DB}" -c "SHOW search_path")"`)
	if !strings.Contains(out, "PATH: pg_catalog\n") {
		t.Errorf("the admin session searches more than pg_catalog:\n%s", out)
	}
	left := sql(`SELECT string_agg(datname, ' ' ORDER BY datname) FROM pg_database WHERE datname IN ('` + strings.Join(append(all, name(next)), "','") + `')`)
	if want := name(other) + " " + keep; left != want {
		t.Errorf("left %q, want %q\n%s", left, want, out)
	}
}

// The drill, run for real in the backup image against a real postgres:
// the dump restores into a scratch database through the production
// restore script, counts come back, the scratch database is dropped and
// the live one is untouched; a role without CREATEDB is refused.
func TestRestoreDrill_RoundTrip_Docker(t *testing.T) {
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
	id := fmt.Sprintf("kuso-drill-%d", rand.Int64())
	if out, err := run("network", "create", id); err != nil {
		t.Fatalf("network: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_, _ = run("rm", "-fv", id+"-pg")
		_, _ = run("network", "rm", id)
	})
	if out, err := run("run", "-d", "--name", id+"-pg", "--network", id,
		"-e", "POSTGRES_USER=kuso", "-e", "POSTGRES_PASSWORD=pw", "-e", "POSTGRES_DB=app", "postgres:16-alpine"); err != nil {
		t.Fatalf("start postgres: %v\n%s", err, out)
	}

	script, err := drillScript()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "drill.sh"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	setup := `set -e
export PGPASSWORD=pw
for i in $(seq 1 60); do pg_isready -h "$H" -U kuso -q && psql -h "$H" -U kuso -d app -c 'select 1' >/dev/null 2>&1 && break; sleep 1; done
psql -q -h "$H" -U kuso -d app -c "CREATE TABLE IF NOT EXISTS t (id int); TRUNCATE t; INSERT INTO t SELECT generate_series(1,3);"
psql -q -h "$H" -U kuso -d app -c "DO \$\$BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='weak') THEN CREATE ROLE weak LOGIN PASSWORD 'pw'; END IF; END\$\$;"
mkdir -p /tmp/fx /tmp/bin
/usr/libexec/postgresql16/pg_dump --clean --if-exists -h "$H" -U kuso app | gzip > /tmp/fx/dump.sql.gz
printf '{"artifacts":[{"sha256":"%s"}]}' "$(sha256sum /tmp/fx/dump.sql.gz | cut -d' ' -f1)" > /tmp/fx/manifest.json
printf '#!/bin/sh\ncase "$5" in *.manifest.json) cp /tmp/fx/manifest.json "$6" ;; *) cp /tmp/fx/dump.sql.gz "$6" ;; esac\n' > /tmp/bin/aws
chmod +x /tmp/bin/aws
export PATH=/tmp/bin:$PATH
export POSTGRES_HOST="$H" POSTGRES_DB=app POSTGRES_PASSWORD=pw BUCKET=b S3_ENDPOINT=http://s3 KEY=p/a/20261101T030000Z.sql.gz
export DRILL_DB=kuso_drill_1 DRILL_SIZE_DB=app DRILL_VOLUME_BYTES=0
set +e
POSTGRES_USER=weak sh /fx/drill.sh; echo "WEAK_RC=$?"
POSTGRES_USER=kuso sh /fx/drill.sh; echo "DRILL_RC=$?"
DRILL_VOLUME_BYTES=1 POSTGRES_USER=kuso sh /fx/drill.sh; echo "FULL_RC=$?"
# appRole: the dump replays as the conn role, never the admin that made
# the scratch database; the guard fails any replay run as superuser.
{ /usr/libexec/postgresql16/pg_dump --clean --if-exists --no-owner -h "$H" -U kuso app
  echo "DO \$\$BEGIN IF (SELECT rolsuper FROM pg_roles WHERE rolname = current_user) THEN RAISE EXCEPTION 'replayed as superuser'; END IF; END\$\$;"
} | gzip > /tmp/fx/dump.sql.gz
printf '{"artifacts":[{"sha256":"%s"}]}' "$(sha256sum /tmp/fx/dump.sql.gz | cut -d' ' -f1)" > /tmp/fx/manifest.json
DRILL_ADMIN_USER=kuso DRILL_ADMIN_PASSWORD=pw POSTGRES_USER=weak sh /fx/drill.sh; echo "APPROLE_RC=$?"
POSTGRES_USER=kuso sh /fx/drill.sh; echo "SUPER_RC=$?"
echo "LEFT=$(psql -qAt -h "$H" -U kuso -d app -c "select count(*) from pg_database where datname like 'kuso_drill_%'")"
echo "LIVE=$(psql -qAt -h "$H" -U kuso -d app -c "select count(*) from t")"
`
	image := testsh.BackupImage(t, docker)
	out, err := run("run", "--rm", "--network", id, "-v", dir+":/fx:ro",
		"-e", "H="+id+"-pg", "--entrypoint", "sh", image, "-c", setup)
	if err != nil {
		t.Fatalf("drill run: %v\n%s", err, out)
	}
	for _, want := range []string{
		"DRILL_UNSUPPORTED: role weak cannot CREATE DATABASE", "WEAK_RC=2",
		"DRILL_RESULT tables=1 rows=3", "DRILL_RC=0",
		"would push the addon volume past 85%", "FULL_RC=2",
		"APPROLE_RC=0", "replayed as superuser",
		"LEFT=0", "LIVE=3",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "SUPER_RC=0") {
		t.Errorf("the superuser guard never fired, so APPROLE_RC proves nothing:\n%s", out)
	}
}
