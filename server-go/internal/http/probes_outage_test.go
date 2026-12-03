package http

import (
	"context"
	"database/sql"
	"net"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"kuso/server/internal/db"
	"kuso/server/internal/serverstate"
)

func unreachablePool(t *testing.T, kind string) *db.DB {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if kind == "refused" {
		_ = ln.Close()
	} else {
		t.Cleanup(func() { _ = ln.Close() }) // never accepts: dials time out
	}
	pool, err := sql.Open("postgres", "postgres://u:p@"+addr+"/x?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return &db.DB{DB: pool}
}

// The 5s database watch must mark Postgres down whether the dial times out
// or is refused, and a pool full of timing-out dials must not read as "busy"
// and bring a down database back up.
func TestPingDB_UnreachableDatabase(t *testing.T) {
	for _, kind := range []string{"timeout", "refused"} {
		t.Run(kind+"/idle pool", func(t *testing.T) {
			serverstate.SetDBUnavailable(false)
			t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if got := pingDB(ctx, Deps{DB: unreachablePool(t, kind)}); got != "unavailable" || !serverstate.DBUnavailable() {
				t.Fatalf("pingDB = %q, down = %v", got, serverstate.DBUnavailable())
			}
		})
	}
	t.Run("timeout/pool full of dials", func(t *testing.T) {
		d := unreachablePool(t, "timeout")
		d.DB.SetMaxOpenConns(2)
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		for range 6 {
			go func() {
				for ctx.Err() == nil {
					_, _ = d.DB.ExecContext(ctx, "SELECT 1")
				}
			}()
		}
		time.Sleep(200 * time.Millisecond)
		serverstate.SetDBUnavailable(true)
		t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
		pctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		got := pingDB(pctx, Deps{DB: d})
		if !poolSaturated(d.DB.Stats()) {
			t.Fatal("setup: pool not saturated")
		}
		if got != "unavailable" || !serverstate.DBUnavailable() {
			t.Fatalf("pingDB = %q, down = %v; a full pool of failing dials cleared the outage", got, serverstate.DBUnavailable())
		}
	})
}
