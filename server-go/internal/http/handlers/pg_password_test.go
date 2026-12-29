package handlers

import (
	"slices"
	"strings"
	"testing"
)

func TestPGCommand_KeepsThePasswordOutOfArgv(t *testing.T) {
	t.Parallel()
	const pw = `p@ s'\w`
	for _, tc := range []struct{ dsn, conn string }{
		{`postgres://kuso:p%40%20s%27%5Cw@db:5432/app?sslmode=disable`, `postgres://kuso@db:5432/app?sslmode=disable`},
		{`postgresql://kuso@db/app?password=p%40+s%27%5Cw&sslmode=require`, `postgresql://kuso@db/app?sslmode=require`},
		{`host=db user=kuso password='p@ s\'\\w' dbname=app`, `host=db user=kuso  dbname=app`},
		{`password = p@\ s\'\\w host=db`, `host=db`},
	} {
		cmd := pgCommand(t.Context(), "pg_dump", tc.dsn, "--clean")
		if got := cmd.Args[len(cmd.Args)-1]; got != tc.conn {
			t.Errorf("%s: connection %q, want %q", tc.dsn, got, tc.conn)
		}
		if !slices.Contains(cmd.Env, "PGPASSWORD="+pw) {
			t.Errorf("%s: PGPASSWORD not set", tc.dsn)
		}
	}
	if cmd := pgCommand(t.Context(), "psql", "postgres://kuso@db/app"); cmd.Env != nil || !strings.HasSuffix(cmd.String(), "postgres://kuso@db/app") {
		t.Errorf("no password: %v %v", cmd, cmd.Env)
	}
}
