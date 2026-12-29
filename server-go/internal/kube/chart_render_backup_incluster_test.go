package kube

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"kuso/server/internal/testsh"
)

// inClusterBackupScript renders the kusoaddon chart for a plain in-cluster
// postgres addon with a backup schedule and returns the dump script.
func inClusterBackupScript(t *testing.T) string {
	t.Helper()
	out := helmTemplateAddon(t, "postgres", "backup.schedule=0 3 * * *")
	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind: CronJob") || strings.Contains(doc, `kuso.sislelabs.com/external: "true"`) {
			continue
		}
		var cj struct {
			Spec struct {
				JobTemplate struct {
					Spec struct {
						Template struct {
							Spec struct {
								Containers []struct {
									Args []string `yaml:"args"`
								} `yaml:"containers"`
							} `yaml:"spec"`
						} `yaml:"template"`
					} `yaml:"spec"`
				} `yaml:"jobTemplate"`
			} `yaml:"spec"`
		}
		if err := yaml.Unmarshal([]byte(doc), &cj); err != nil {
			t.Fatalf("decode in-cluster backup CronJob: %v", err)
		}
		cs := cj.Spec.JobTemplate.Spec.Template.Spec.Containers
		if len(cs) == 0 || len(cs[0].Args) == 0 {
			t.Fatalf("in-cluster backup CronJob has no container args:\n%s", doc)
		}
		if !strings.Contains(cs[0].Args[0], "POSTGRES_HOST") {
			continue
		}
		return cs[0].Args[0]
	}
	t.Fatalf("no in-cluster postgres backup CronJob rendered:\n%s", out)
	return ""
}

// The in-cluster branch swallowed a failed version probe (`2>/dev/null ...
// || true`) and fell back to the newest pg_dump, whose SET
// transaction_timeout makes the dump unrestorable into PG16. Same contract
// as the external branch: fail loudly, never dump blind.
func TestInClusterPostgresBackup_VersionProbeGatesDump(t *testing.T) {
	t.Parallel()
	s := inClusterBackupScript(t)
	if wait, probe := strings.Index(s, `nc -z -w2 "${POSTGRES_HOST}" 5432`), strings.Index(s, "SHOW server_version_num"); wait < 0 || probe < 0 || wait > probe {
		t.Fatalf("reachability wait (at %d) must precede the version probe (at %d)", wait, probe)
	}
	cases := []struct {
		name       string
		nc         string
		psql       string
		wantDump   bool
		wantOutput string
	}{
		{"probe ok", "exit 0", `case "$*" in *server_version_num*) echo 160004;; esac`, true, "server major=16"},
		{"probe fails", "exit 0", `echo "psql: connection refused" >&2; exit 2`, false, "refusing to pick a pg_dump client"},
		{"probe garbage", "exit 0", `case "$*" in *server_version_num*) echo nope;; esac`, false, "unparseable server_version_num"},
		{"never reachable", "exit 1", "echo 160004", false, "unreachable after 60s"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, dumped, err := runInClusterBackup(t, s, tc.nc, tc.psql)
			if dumped != tc.wantDump {
				t.Errorf("pg_dump ran = %v, want %v:\n%s", dumped, tc.wantDump, out)
			}
			if tc.wantDump && err != nil {
				t.Errorf("run failed: %v\n%s", err, out)
			}
			if !tc.wantDump && err == nil {
				t.Errorf("run exited 0 without dumping:\n%s", out)
			}
			if !strings.Contains(out, tc.wantOutput) {
				t.Errorf("output missing %q:\n%s", tc.wantOutput, out)
			}
		})
	}
}

func runInClusterBackup(t *testing.T, script, nc, psql string, replace ...string) (string, bool, error) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "dumped")
	stubs := map[string]string{
		"nc":      nc,
		"psql":    psql,
		"pg_dump": "touch " + marker + "; echo 'select 1;'",
		"aws":     "exit 0",
		"sleep":   "exit 0",
	}
	for name, body := range stubs {
		testsh.Stub(t, filepath.Join(bin, name), "#!/bin/sh\n"+body+"\n")
	}
	// The script stages the dump in /tmp; parallel runs would race on it. One
	// pass: on Linux the caller's own replacements hold /tmp/ paths too.
	cmd := pipefailShell(t, strings.NewReplacer(append(replace, "/tmp/", dir+"/")...).Replace(script))
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"BUCKET=b", "S3_ENDPOINT=e", "PROJECT=alpha", "ADDON=alpha-postgres",
		"POSTGRES_HOST=alpha-postgres", "POSTGRES_USER=kuso", "POSTGRES_DB=alpha",
		"POSTGRES_PASSWORD=pw", "RETENTION_DAYS=14",
	}
	out, err := cmd.CombinedOutput()
	_, statErr := os.Stat(marker)
	return string(out), statErr == nil, err
}

// data-4: the nightly run drops a killed drill's day-old scratch copy and
// dumps neither it nor one that may still be in use.
func TestInClusterPostgresBackup_DrillDatabases(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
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
	s := inClusterBackupScript(t)
	from, to := strings.Index(s, `FAILED_DBS=""; DBLIST_OK=1`), strings.Index(s, "# The maintenance database")
	if from < 0 || to < from {
		t.Fatal("database listing not found in the backup script")
	}
	now := time.Now().Unix()
	old, recent, app := fmt.Sprintf("kuso_drill_%d", now-86500), fmt.Sprintf("kuso_drill_%d", now-60), fmt.Sprintf("kuso_drill_x%d", now)
	sql := func(q string) {
		t.Helper()
		if out, err := exec.Command(psql, "-X", "-q", raw, "-c", q).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", q, err, out)
		}
	}
	for _, d := range []string{old, recent, app} {
		sql("CREATE DATABASE " + d)
		t.Cleanup(func() { sql("DROP DATABASE IF EXISTS " + d) })
	}
	// An app that may create in public must not get its code run by the admin.
	sql(`CREATE FUNCTION public.kuso_trap(bigint, numeric) RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'ran the app''s operator'; END $$;
		CREATE OPERATOR public.< (LEFTARG = bigint, RIGHTARG = numeric, FUNCTION = public.kuso_trap)`)
	t.Cleanup(func() { sql(`DROP FUNCTION public.kuso_trap CASCADE`) })
	pin := s[strings.Index(s, "export PGOPTIONS="):]
	pin, _, _ = strings.Cut(pin, "\n")
	cmd := pipefailShell(t, "set -euo pipefail\n"+pin+"\n"+s[from:to]+`
echo "PATH: $(PGPASSWORD="${POSTGRES_PASSWORD}" "${PSQL}" -h "${POSTGRES_HOST}" -U "${POSTGRES_USER}" -d "${POSTGRES_DB}" -tAc "SHOW search_path")"
echo "DUMPED: "${ALL_DBS}
echo "EXIST: "$(PGPASSWORD="${POSTGRES_PASSWORD}" psql -h "${POSTGRES_HOST}" -U "${POSTGRES_USER}" -d "${POSTGRES_DB}" -tAc "SELECT datname FROM pg_database")
`)
	cmd.Env = append(os.Environ(), "PSQL=psql", "ADDON=a", "POSTGRES_HOST="+dsn.Hostname(), "PGPORT="+dsn.Port(),
		"POSTGRES_USER="+dsn.User.Username(), "POSTGRES_PASSWORD="+pw, "POSTGRES_DB="+live)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(string(out), "PATH: pg_catalog\n") {
		t.Errorf("the admin session searches more than pg_catalog:\n%s", out)
	}
	_, res, _ := strings.Cut(string(out), "DUMPED: ")
	dumped, exist, _ := strings.Cut(res, "EXIST: ")
	if strings.Contains(dumped, old) || strings.Contains(dumped, recent) || !strings.Contains(dumped, app) || !strings.Contains(dumped, live) {
		t.Errorf("dumped %q", dumped)
	}
	if strings.Contains(exist, old) || !strings.Contains(exist, recent) || !strings.Contains(exist, app) {
		t.Errorf("databases after the run: %q", exist)
	}
}
