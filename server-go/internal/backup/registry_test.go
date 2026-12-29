package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

func TestRegistryResolvesKinds(t *testing.T) {
	t.Parallel()
	r := NewDefaultRegistry()
	for kind, wantPayload := range map[string]string{
		"postgres": "pg_dump",
		"redis":    "redis_rdb",
		"mongodb":  "mongodump",
		"mysql":    "mysqldump",
	} {
		p, ok := r.For(kind)
		if !ok {
			t.Fatalf("For(%q) not found", kind)
		}
		if p.PayloadKind() != wantPayload {
			t.Errorf("For(%q).PayloadKind() = %q, want %q", kind, p.PayloadKind(), wantPayload)
		}
	}
	if p, _ := r.For("mysql"); p.ArtifactExt() != "sql.gz" {
		t.Errorf("mysql ArtifactExt = %q, want sql.gz", p.ArtifactExt())
	}
	if _, ok := r.For("nats"); ok {
		t.Error("nats should not be backable yet")
	}
}

func TestRestoreScripts_Contain(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, kind string
		want       []string
	}{
		{"PostgresUnchangedContract", "postgres", []string{"gunzip -c /tmp/dump.sql.gz", "psql", "manifest.json", "sha256sum", "MISMATCH"}},
		// PostgresIsAtomicAndFailLoud pins the P1 fix: the restore must
		// pipe into psql with ON_ERROR_STOP=1 (no silent partial apply) and
		// one BEGIN/COMMIT (all-or-nothing). Without these a
		// broken/incompatible dump onto a populated DB would silently no-op
		// or duplicate rows. The apply must still gunzip the artifact and
		// target the addon's DB.
		{"PostgresIsAtomicAndFailLoud", "postgres", []string{"ON_ERROR_STOP=1", "one_transaction restore_sql", `"${POSTGRES_DB}"`}},
		// The dump's own `SET lock_timeout = 0;` would cancel the handler's
		// PGOPTIONS lock_timeout and let a blocked restore wait for hours.
		{"PostgresStripsDumpLockTimeout", "postgres", []string{"idle_session_timeout|lock_timeout)", "| strip_preamble_gucs"}},
		{"Mongo", "mongodb", []string{"mongorestore", "--archive", "--gzip", "MONGO_URL", "manifest.json", "MISMATCH"}},
		{"Mysql", "mysql", []string{"mysql", "MYSQL_HOST", "manifest.json", "MISMATCH", "gunzip"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := NewDefaultRegistry().For(tc.kind)
			if !ok {
				t.Fatalf("%s not registered", tc.kind)
			}
			s := p.RestoreScript()
			for _, want := range tc.want {
				if !strings.Contains(s, want) {
					t.Errorf("%s restore script missing %q", tc.kind, want)
				}
			}
		})
	}
}

// A fresh restore pod in a project namespace is network-isolated for
// ~5-20s until kube-router syncs the netpol for its IP, and the Job runs
// with BackoffLimit 0. Every restore kind must retry the artifact download,
// and postgres must wait for the server before psql.
func TestRestoreScripts_RetryDownloadBeforeFirstUse(t *testing.T) {
	t.Parallel()
	r := NewDefaultRegistry()
	for _, kind := range []string{"postgres", "redis", "mongodb", "mysql"} {
		p, _ := r.For(kind)
		s := p.RestoreScript()
		def := strings.Index(s, "s3_fetch() {")
		if def < 0 {
			t.Errorf("%s: no s3_fetch retry helper", kind)
			continue
		}
		if !strings.Contains(s[def:], "until aws s3 cp") {
			t.Errorf("%s: s3_fetch does not retry aws s3 cp", kind)
		}
		if first := strings.Index(s, `aws s3 cp --endpoint-url "${S3_ENDPOINT}" "s3://${BUCKET}/${KEY}" `); first >= 0 {
			t.Errorf("%s: artifact downloaded with a bare aws s3 cp (no retry) at %d", kind, first)
		}
		if !strings.Contains(s, `s3_fetch "s3://${BUCKET}/${KEY}" /tmp/dump.`) {
			t.Errorf("%s: artifact download does not go through s3_fetch", kind)
		}
	}
}

func TestPostgresRestore_WaitsForServerBeforePsql(t *testing.T) {
	t.Parallel()
	p, _ := NewDefaultRegistry().For("postgres")
	s := p.RestoreScript()
	wait := strings.Index(s, `pg_isready -h "${POSTGRES_HOST}"`)
	apply := strings.Index(s, `psql -v ON_ERROR_STOP=1`)
	if wait < 0 || apply < 0 || wait > apply {
		t.Fatalf("pg_isready wait (at %d) must precede the psql apply (at %d)", wait, apply)
	}
	if !strings.Contains(s[:apply], "exit 1") {
		t.Error("wait loop is not bounded (no exit 1 before the apply)")
	}
}

// The download proves egress works, not that the database's ingress policy
// has admitted the fresh restore pod. mongo and mysql went straight from the
// download to mongorestore/mysql, so a restore racing kube-router failed on
// the first refused connect (BackoffLimit 0). They must wait, bounded.
func TestMongoMysqlRestore_WaitForServerBeforeApply(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind, env, apply, wantNC string
	}{
		{"mongodb", "MONGO_URL=mongodb://u:p@mongo-host:27018/app?authSource=admin", "mongorestore", "mongo-host 27018"},
		{"mysql", "MYSQL_HOST=mysql-host", "mysql", "mysql-host 3306"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.kind, func(t *testing.T) {
			t.Parallel()
			p, _ := NewDefaultRegistry().For(tc.kind)
			s := p.RestoreScript()
			if out, err := testsh.Command(t, s, "-n").CombinedOutput(); err != nil {
				t.Fatalf("restore script does not parse: %v\n%s", err, out)
			}
			wait := strings.Index(s, "nc -z")
			apply := strings.LastIndex(s, tc.apply+" ")
			if wait < 0 || apply < 0 || wait > apply {
				t.Fatalf("nc -z wait (at %d) must precede %s (at %d)", wait, tc.apply, apply)
			}

			out, applied, ncArgs, err := runRestoreScript(t, s, tc.apply, "exit 0", tc.env)
			if err != nil || !applied {
				t.Fatalf("reachable server: applied=%v err=%v\n%s", applied, err, out)
			}
			if !strings.Contains(ncArgs, tc.wantNC) {
				t.Errorf("nc probed %q, want host/port %q", ncArgs, tc.wantNC)
			}

			out, applied, _, err = runRestoreScript(t, s, tc.apply, "exit 1", tc.env)
			if applied || err == nil {
				t.Errorf("unreachable server: applied=%v err=%v\n%s", applied, err, out)
			}
			if !strings.Contains(out, "unreachable after 60s") {
				t.Errorf("output missing unreachable message:\n%s", out)
			}
		})
	}
}

// data-2: a per-database mysql dump creates its database, as the admin, on a
// server without it, and leaves an existing one's grants alone.
func TestMySQLRestore_CreatesMissingDatabase(t *testing.T) {
	t.Parallel()
	p, _ := NewDefaultRegistry().For("mysql")
	run := func(dbs, admin string) (string, string, error) {
		log := filepath.Join(t.TempDir(), "sql")
		stub := `case "$*" in
  *"-u root"*) [ "` + admin + `" = ok ] || exit 1 ;;
  *"-e SELECT 1"*) exit 1 ;;
esac
case "$*" in
  *"SHOW DATABASES"*) printf '` + dbs + `' ;;
  *max_allowed_packet\\) echo 1073741824 ;;
  *-e*) echo "$*" | sed 's/.* -e //' >> ` + log + ` ;;
  *) cat > /dev/null; echo replay >> ` + log + ` ;;
esac
exit 0`
		out, _, _, err := runRestoreScriptWith(t, p.RestoreScript(), "mysql", "exit 0", "MYSQL_HOST=h", "",
			"ALLOW_UNVERIFIED=1", "MYSQL_DB=crm_eu", "RESTORE_CREATE_DB=1", "MYSQL_ADMIN_USER=root", "MYSQL_ADMIN_PASSWORD=r", "MYSQL_STUB="+stub)
		sql, _ := os.ReadFile(log)
		return string(sql), out, err
	}
	want := "CREATE DATABASE `crm_eu`\nGRANT ALL ON `crm\\_eu`.* TO `u`@`%`\nreplay\n"
	if sql, out, err := run("mysql\\nshop\\n", "ok"); err != nil || sql != want {
		t.Errorf("missing database: err=%v ran:\n%s\nwant:\n%s\n%s", err, sql, want, out)
	}
	if sql, out, err := run("mysql\\ncrm_eu\\n", "ok"); err != nil || sql != "replay\n" {
		t.Errorf("existing database: err=%v ran:\n%s\n%s", err, sql, out)
	}
	if sql, out, err := run("", "denied"); err == nil || sql != "" || !strings.Contains(out, "create it first") {
		t.Errorf("no admin: err=%v ran:\n%s\n%s", err, sql, out)
	}
}

// runRestoreScript runs a restore script with stubbed aws/nc/sleep/gunzip
// and a stubbed apply binary that records whether it ran. /tmp paths are
// redirected into a temp dir so runs don't share files.
func runRestoreScript(t *testing.T, script, apply, ncBody, connEnv string) (string, bool, string, error) {
	t.Helper()
	return runRestoreScriptWith(t, script, apply, ncBody, connEnv, "", "ALLOW_UNVERIFIED=1")
}

// The manifest is mandatory: a missing one used to restore unverified.
// Legacy (pre-manifest) backups stay restorable through the named override.
func TestRestoreScripts_ManifestRequired(t *testing.T) {
	t.Parallel()
	const emptySHA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	p, _ := NewDefaultRegistry().For("mongodb")
	s := p.RestoreScript()
	env := "MONGO_URL=mongodb://u:p@mongo:27017/db"
	cases := []struct {
		name, manifest string
		extra          []string
		wantApplied    bool
		wantOut        string
	}{
		{"no manifest", "", nil, false, "allowUnverified"},
		{"no manifest, override", "", []string{"ALLOW_UNVERIFIED=1"}, true, "NOT verified"},
		{"manifest without sha256", `{"schemaVersion":1}`, nil, false, "allowUnverified"},
		{"checksum mismatch, override ignored", `{"sha256":"deadbeef"}`, []string{"ALLOW_UNVERIFIED=1"}, false, "MISMATCH"},
		{"checksum ok", `{"sha256":"` + emptySHA + `"}`, nil, true, "checksum OK"},
	}
	for _, c := range cases {
		out, applied, _, err := runRestoreScriptWith(t, s, "mongorestore", "exit 0", env, c.manifest, c.extra...)
		if applied != c.wantApplied || (err == nil) != c.wantApplied {
			t.Errorf("%s: applied=%v err=%v, want applied=%v\n%s", c.name, applied, err, c.wantApplied, out)
		}
		if !strings.Contains(out, c.wantOut) {
			t.Errorf("%s: output missing %q:\n%s", c.name, c.wantOut, out)
		}
	}
}

func runRestoreScriptWith(t *testing.T, script, apply, ncBody, connEnv, manifest string, extraEnv ...string) (string, bool, string, error) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "applied")
	ncLog := filepath.Join(dir, "nc.log")
	stubs := map[string]string{
		// aws s3 cp --endpoint-url E src dst: the manifest is $MANIFEST
		// (absent when empty); the artifact "downloads" as an empty file.
		"aws":    `case "$5" in *.manifest.json) [ -n "$MANIFEST" ] || exit 1; printf '%s' "$MANIFEST" > "$6";; *) : > "$6";; esac`,
		"nc":     `echo "$@" >> ` + ncLog + "\n" + ncBody,
		"sleep":  "exit 0",
		"gunzip": "echo 'select 1;'",
		apply:    `[ -z "${MYSQL_STUB:-}" ] || eval "${MYSQL_STUB}"` + "\ncat > /dev/null; touch " + marker,
	}
	for name, body := range stubs {
		testsh.Stub(t, filepath.Join(bin, name), "#!/bin/sh\n"+body+"\n")
	}
	script = strings.ReplaceAll(script, "/tmp/", dir+"/")
	cmd := testsh.Command(t, script)
	cmd.Env = []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"BUCKET=b", "S3_ENDPOINT=e", "KEY=p/a/k", connEnv,
		"MYSQL_USER=u", "MYSQL_DB=d", "MYSQL_PASSWORD=pw",
		"MANIFEST=" + manifest,
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	_, statErr := os.Stat(marker)
	nc, _ := os.ReadFile(ncLog)
	return string(out), statErr == nil, string(nc), err
}
