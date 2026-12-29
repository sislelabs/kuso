package addons

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Turning archiving off resets the WAL cap kuso wrote and leaves one the
// user wrote, and the pg_hba line goes without disturbing the file.
func TestPITRCleanup_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	for name, tc := range map[string]struct{ setting, want string }{
		"kuso's": {"1024MB", "-1"},
		"user's": {"3GB", "3GB"},
	} {
		t.Run(name, func(t *testing.T) {
			c := fmt.Sprintf("kuso-pitrclean-%d", rand.Int64())
			run := func(args ...string) string {
				t.Helper()
				out, err := exec.Command("docker", args...).CombinedOutput()
				if err != nil {
					t.Fatalf("docker %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			run("run", "-d", "--name", c, "-e", "POSTGRES_USER=kuso", "-e", "POSTGRES_PASSWORD=x", "postgres:16")
			t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", c).Run() })
			for i := 0; exec.Command("docker", "exec", c, "pg_isready", "-h", "127.0.0.1", "-U", "kuso").Run() != nil; i++ {
				if i > 120 {
					t.Fatal("postgres never came up")
				}
				time.Sleep(500 * time.Millisecond)
			}
			sql := func(q string) string { return run("exec", c, "psql", "-X", "-U", "kuso", "-d", "postgres", "-tAc", q) }
			sql("CREATE ROLE kuso_pitr REPLICATION LOGIN")
			sql("COMMENT ON ROLE kuso_pitr IS 'kuso max_slot_wal_keep_size=1024MB'")
			sql("ALTER SYSTEM SET max_slot_wal_keep_size = '" + tc.setting + "'")
			sql("SELECT pg_reload_conf()")
			sql("SELECT pg_create_physical_replication_slot('kuso_pitr')")
			run("exec", c, "sh", "-c", `echo 'host replication kuso_pitr all scram-sha-256 # kuso-pitr' >> "$PGDATA/pg_hba.conf"`)
			mode := run("exec", c, "sh", "-c", `stat -c '%a %U' "$PGDATA/pg_hba.conf"`)
			for range 2 {
				run("exec", "-u", "postgres", c, "sh", "-c", pitrCleanupShell, "sh", "kuso")
			}
			time.Sleep(time.Second)
			if got := sql("SHOW max_slot_wal_keep_size"); got != tc.want {
				t.Errorf("max_slot_wal_keep_size = %s, want %s", got, tc.want)
			}
			if got := sql("SELECT (SELECT count(*) FROM pg_roles WHERE rolname = 'kuso_pitr') + (SELECT count(*) FROM pg_replication_slots)"); got != "0" {
				t.Errorf("%s leftovers", got)
			}
			if got := run("exec", c, "sh", "-c", `stat -c '%a %U' "$PGDATA/pg_hba.conf"; grep -c kuso-pitr "$PGDATA/pg_hba.conf" || true; grep -c 'host all all all' "$PGDATA/pg_hba.conf"`); got != mode+"\n0\n1" {
				t.Errorf("pg_hba.conf = %q, want %q", got, mode+"\n0\n1")
			}
		})
	}
}
