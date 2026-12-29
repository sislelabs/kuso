package db

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// The pooler image the kusoaddon chart runs.
const testPgBouncerImage = "edoburu/pgbouncer:v1.26.2-p0"

func TestDirectDSN(t *testing.T) {
	t.Setenv("KUSO_DB_DIRECT_DSN", "")
	cases := map[string]string{
		"postgres://u:p@kuso-pgbouncer:6432/kuso?sslmode=disable":          "postgres://u:p@kuso-postgres-rw:5432/kuso?sslmode=disable",
		"postgres://u:p@kuso-pgbouncer.kuso.svc:6432/kuso?sslmode=disable": "postgres://u:p@kuso-postgres-rw.kuso.svc:5432/kuso?sslmode=disable",
		"postgres://u:p@kuso-postgres-rw:5432/kuso?sslmode=disable":        "",
		"postgres://u:p@db.example.com:5432/kuso":                          "",
	}
	for in, want := range cases {
		if got := directDSN(in); got != want {
			t.Errorf("directDSN(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv("KUSO_DB_DIRECT_DSN", "postgres://override")
	if got := directDSN("postgres://u:p@db.example.com/kuso"); got != "postgres://override" {
		t.Errorf("env override ignored: %q", got)
	}
}

// pgbouncerDSNs returns a transaction-mode PgBouncer DSN and the direct DSN
// of the Postgres behind it, both as a NON-superuser app role (the role
// defaults must be settable by the app role itself).
func pgbouncerDSNs(t *testing.T) (pooled, direct string) {
	t.Helper()
	pooled, direct = os.Getenv("KUSO_TEST_PGBOUNCER_DSN"), os.Getenv("KUSO_TEST_PGBOUNCER_DIRECT_DSN")
	if pooled != "" && direct != "" {
		return pooled, direct
	}
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) or KUSO_TEST_PGBOUNCER_DSN / KUSO_TEST_PGBOUNCER_DIRECT_DSN to run it")
	}
	return startPgBouncer(t)
}

// startPgBouncer runs Postgres with database appdb owned by the non-superuser
// app, and a transaction-mode PgBouncer in front of it.
func startPgBouncer(t *testing.T) (pooled, direct string) {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("KUSO_TEST_DOCKER is set but docker is not on PATH")
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(docker, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	id := fmt.Sprintf("kuso-pooler-%d", rand.Int64())
	t.Cleanup(func() {
		_ = exec.Command(docker, "rm", "-fv", id+"-pg", id+"-pgb").Run()
		_ = exec.Command(docker, "network", "rm", id).Run()
	})
	run("network", "create", id)
	run("run", "-d", "--name", id+"-pg", "--network", id, "-p", "127.0.0.1::5432",
		"-e", "POSTGRES_PASSWORD=rootpw", "postgres:16-alpine")
	run("exec", id+"-pg", "sh", "-c", `for i in $(seq 1 60); do pg_isready -h 127.0.0.1 -U postgres -q && break; sleep 0.5; done
psql -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -c "CREATE ROLE app LOGIN PASSWORD 'apppw'" -c "CREATE DATABASE appdb OWNER app"`)
	run("run", "-d", "--name", id+"-pgb", "--network", id, "-p", "127.0.0.1::5432",
		"-e", "DB_HOST="+id+"-pg", "-e", "DB_USER=app", "-e", "DB_PASSWORD=apppw", "-e", "DB_NAME=appdb",
		"-e", "POOL_MODE=transaction", "-e", "AUTH_TYPE=scram-sha-256", testPgBouncerImage)
	port := func(name string) string {
		return strings.Split(run("port", name, "5432/tcp"), "\n")[0]
	}
	pooled = "postgres://app:apppw@" + port(id+"-pgb") + "/appdb?sslmode=disable"
	direct = "postgres://app:apppw@" + port(id+"-pg") + "/appdb?sslmode=disable"
	deadline := time.Now().Add(30 * time.Second)
	for {
		db, err := sql.Open("postgres", pooled)
		if err == nil {
			err = db.Ping()
			_ = db.Close()
		}
		if err == nil {
			return pooled, direct
		}
		if time.Now().After(deadline) {
			t.Fatalf("pgbouncer never accepted a connection: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// SC1: statement_timeout can't ride a startup parameter through PgBouncer,
// so it is a role default. New pooled backends must see it, SET LOCAL must
// still raise it inside one transaction, and re-applying changes nothing.
func TestRoleTimeouts_ThroughTransactionPooler_Docker(t *testing.T) {
	pooled, direct := pgbouncerDSNs(t)
	ctx := context.Background()
	t.Setenv("KUSO_DB_STATEMENT_TIMEOUT", "1500ms")
	t.Setenv("KUSO_DB_IDLE_TX_TIMEOUT", "")
	raw, err := sql.Open("postgres", pooled)
	if err != nil {
		t.Fatal(err)
	}
	d := &DB{DB: raw}
	t.Cleanup(func() {
		_, _ = raw.Exec(`ALTER ROLE CURRENT_USER IN DATABASE appdb RESET ALL`)
		_ = raw.Close()
	})
	if err := d.applyRoleTimeouts(ctx); err != nil {
		t.Fatalf("apply: %v", err)
	}
	// Existing pooled backends keep the old value until PgBouncer recycles
	// them; recycle them now so the next one starts with the new default.
	if dc, err := sql.Open("postgres", direct); err == nil {
		_, _ = dc.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = current_user AND pid <> pg_backend_pid()`)
		_ = dc.Close()
	}
	fresh, err := sql.Open("postgres", pooled)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	var st string
	if err := fresh.QueryRow(`SHOW statement_timeout`).Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st != "1500ms" {
		t.Fatalf("statement_timeout on a pooled backend = %q, want 1500ms (backend may predate the change; PgBouncer recycles them)", st)
	}
	if _, err := fresh.Exec(`SELECT pg_sleep(3)`); err == nil {
		t.Fatal("a 3s statement ran past the 1.5s role timeout")
	}
	tx, err := fresh.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SET LOCAL statement_timeout = '10s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`SELECT pg_sleep(2)`); err != nil {
		t.Fatalf("SET LOCAL did not lift the timeout inside the transaction: %v", err)
	}
	_ = tx.Commit()

	var n int
	if err := raw.QueryRow(`SELECT count(*) FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole WHERE r.rolname = current_user`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("role settings rows = %d (%v), want 1", n, err)
	}
	if err := d.applyRoleTimeouts(ctx); err != nil {
		t.Fatalf("re-apply: %v", err)
	}
	t.Setenv("KUSO_DB_STATEMENT_TIMEOUT", "0")
	if err := d.applyRoleTimeouts(ctx); err != nil {
		t.Fatalf("reset: %v", err)
	}
	var cfg sql.NullString
	_ = raw.QueryRow(`SELECT array_to_string(array(SELECT unnest(setconfig) ORDER BY 1), ',') FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole WHERE r.rolname = current_user`).Scan(&cfg)
	if cfg.String != "idle_in_transaction_session_timeout=300000,jit=off" {
		t.Fatalf("after reset: %q, want only the idle timeout and jit=off", cfg.String)
	}
}

// SC2: behind a transaction pooler the migration lock is per transaction.
// Two boots racing the same pending migration must both succeed and
// record it once.
func TestRunMigrationsXact_ThroughTransactionPooler_Docker(t *testing.T) {
	pooled, direct := pgbouncerDSNs(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	t.Setenv("KUSO_DB_DIRECT_DSN", direct)
	setup, err := Open(pooled)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_, _ = setup.ExecContext(ctx, `ALTER ROLE CURRENT_USER IN DATABASE appdb RESET ALL`)
	// Not idempotent on purpose: a second apply fails, so only the lock
	// plus the re-check under it lets every racer succeed.
	last := migration{version: 9999, name: "race_probe", body: `CREATE TABLE "lane_e_race_probe" ("id" int)`, checksum: "probe"}
	migs := []migration{last}
	cleanup := func() {
		_, _ = setup.ExecContext(context.Background(), `DROP TABLE IF EXISTS "lane_e_race_probe"`)
		_, _ = setup.ExecContext(context.Background(), `DELETE FROM "SchemaMigration" WHERE "version" = 9999`)
	}
	cleanup()
	defer func() { cleanup(); _ = setup.Close() }()

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			raw, err := sql.Open("postgres", pooled)
			if err != nil {
				errs[i] = err
				return
			}
			defer raw.Close()
			errs[i] = (&DB{DB: raw, pooledOnly: true}).runMigrationsXact(ctx, migs)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("runner %d: %v", i, err)
		}
	}
	check, _ := sql.Open("postgres", pooled)
	defer check.Close()
	var n int
	if err := check.QueryRowContext(ctx, `SELECT count(*) FROM "SchemaMigration" WHERE "version" = $1`, last.version).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration %d recorded %d times (%v), want 1", last.version, n, err)
	}
}

// Open through the pooler with the direct path available: maintenance work
// goes direct, with no statement timeout, and migrations take the session lock.
func TestOpen_UsesDirectMaintenancePool_Docker(t *testing.T) {
	pooled, direct := pgbouncerDSNs(t)
	t.Setenv("KUSO_DB_DIRECT_DSN", direct)
	d, err := Open(pooled)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()
	t.Cleanup(func() { _, _ = d.Exec(`ALTER ROLE CURRENT_USER IN DATABASE appdb RESET ALL`) })
	if d.maint == nil || d.pooledOnly {
		t.Fatalf("maint=%v pooledOnly=%v, want a direct maintenance pool", d.maint != nil, d.pooledOnly)
	}
	var st string
	if err := d.Maintenance().QueryRow(`SHOW statement_timeout`).Scan(&st); err != nil || st != "0" {
		t.Fatalf("maintenance statement_timeout = %q (%v), want 0", st, err)
	}
}
