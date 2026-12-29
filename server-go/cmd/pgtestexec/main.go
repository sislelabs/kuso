// Command pgtestexec is a `go test -exec` wrapper that gives every test
// binary (one per package) its own Postgres database, so the packages whose
// tests truncate shared tables can run in parallel instead of under -p 1.
//
//	go build -o /tmp/pgtestexec ./cmd/pgtestexec
//	KUSO_TEST_PG_DSN=postgres://... go test -race -exec /tmp/pgtestexec ./...
//
// With KUSO_TEST_PG_DSN set it creates <db>_<pid>_<n> on the same server
// (a superuser DSN), points KUSO_TEST_PG_DSN at it for the child, and drops
// it afterwards. The template that internal/db/pgtest clones for each test is
// shared by the whole run; the next run drops it, and whatever a killed run
// left. Without the DSN it just runs the binary. Test-only: nothing in the server depends on it.
package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/lib/pq"

	"kuso/server/internal/db/pgtest"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: pgtestexec <test binary> [args...]")
		os.Exit(2)
	}
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		os.Exit(run(os.Args[1:], nil))
	}
	// One go test is one parent process.
	shared := fmt.Sprintf("KUSO_TEST_PG_SHARED=%s_run%d %s", parentDB(dsn), os.Getppid(), dsn)
	child, drop, err := createDB(dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtestexec: %v\n", err)
		os.Exit(1)
	}
	code := run(os.Args[1:], []string{"KUSO_TEST_PG_DSN=" + child, shared})
	if err := drop(); err != nil {
		fmt.Fprintf(os.Stderr, "pgtestexec: %v\n", err)
	}
	os.Exit(code)
}

func parentDB(dsn string) string {
	if u, err := url.Parse(dsn); err == nil && len(u.Path) > 1 {
		return u.Path[1:]
	}
	return "kuso_test"
}

func createDB(dsn string) (string, func() error, error) {
	u, err := url.Parse(dsn)
	if err != nil {
		return "", nil, fmt.Errorf("parse KUSO_TEST_PG_DSN: %w", err)
	}
	// A dead server otherwise hangs every test binary until go test's timeout.
	q := u.Query()
	if q.Get("connect_timeout") == "" {
		q.Set("connect_timeout", "10")
		u.RawQuery = q.Encode()
		dsn = u.String()
	}
	var b [3]byte
	_, _ = rand.Read(b[:])
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		return "", nil, err
	}
	pgtest.Sweep(admin, dsn, parentDB(dsn))
	name := fmt.Sprintf("%s_%d_%s", parentDB(dsn), os.Getpid(), hex.EncodeToString(b[:]))
	if _, err := admin.Exec(`CREATE DATABASE ` + pq.QuoteIdentifier(name)); err != nil {
		_ = admin.Close()
		return "", nil, fmt.Errorf("create database %s: %w", name, err)
	}
	u.Path = "/" + name
	drop := func() error {
		defer admin.Close()
		// internal/db/pgtest names its clones after this database.
		rows, err := admin.Query(`SELECT datname FROM pg_database WHERE datname = $1 OR starts_with(datname, $1 || '_')`, name)
		if err != nil {
			return fmt.Errorf("drop database %s: %w", name, err)
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				return err
			}
			names = append(names, n)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, n := range names {
			if _, err := admin.Exec(`DROP DATABASE IF EXISTS ` + pq.QuoteIdentifier(n) + ` WITH (FORCE)`); err != nil {
				return fmt.Errorf("drop database %s: %w", n, err)
			}
		}
		return nil
	}
	return u.String(), drop, nil
}

// run executes the test binary with extra env and returns its exit code.
// SIGINT/SIGTERM are forwarded to the child rather than killing the wrapper,
// so it can still drop the database once the child exits.
func run(argv, env []string) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), env...)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "pgtestexec: %v\n", err)
		return 1
	}
	go func() {
		for s := range sigs {
			_ = cmd.Process.Signal(s)
		}
	}()
	if err := cmd.Wait(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				return 128 + int(ws.Signal())
			}
			return ee.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "pgtestexec: %v\n", err)
		return 1
	}
	return 0
}
