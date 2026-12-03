package db

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"kuso/server/internal/serverstate"
)

// unreachableDSNs are the two shapes of "Postgres is gone": a Service with
// no endpoints or a dead node (the dial times out), and a closed port
// (refused at once).
func unreachableDSNs(t *testing.T) map[string]string {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // never accepts: the startup read times out
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := closed.Addr().String()
	_ = closed.Close()
	return map[string]string{
		"timeout": "postgres://u:p@" + ln.Addr().String() + "/x?sslmode=disable&connect_timeout=1",
		"refused": "postgres://u:p@" + refused + "/x?sslmode=disable&connect_timeout=1",
	}
}

// A request with no deadline of its own, behind background loops that keep
// the pool full of dials to a dead Postgres, must fail fast with the outage
// instead of queueing until the database comes back (65s+ live).
func TestPool_OutageFailsFastBehindBusyLoops(t *testing.T) {
	for kind, dsn := range unreachableDSNs(t) {
		t.Run(kind, func(t *testing.T) {
			serverstate.SetDBUnavailable(false)
			t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
			pool, err := openPool(dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pool.Close() })
			pool.SetMaxOpenConns(4)

			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			for range 8 {
				go func() {
					for ctx.Err() == nil {
						c, cancel := context.WithTimeout(ctx, 10*time.Second)
						_, _ = pool.ExecContext(c, "SELECT 1")
						cancel()
					}
				}()
			}
			time.Sleep(1500 * time.Millisecond)

			if !serverstate.DBUnavailable() {
				t.Fatal("a failed dial did not mark the database down")
			}
			done := make(chan error, 1)
			start := time.Now()
			go func() { _, err := pool.ExecContext(context.Background(), "SELECT 1"); done <- err }()
			select {
			case err := <-done:
				if !IsOutage(err) {
					t.Fatalf("request error %v is not an outage", err)
				}
				t.Logf("request failed after %s: %v", time.Since(start).Round(time.Millisecond), err)
			case <-time.After(5 * time.Second):
				t.Fatal("request still waiting on the pool after 5s")
			}

			// The database check must still reach Postgres to see it return.
			pctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := pool.PingContext(WithProbe(pctx)); err == nil || errors.Is(err, ErrUnavailable) {
				t.Fatalf("probe ping = %v; want a real dial error", err)
			}
		})
	}
}
