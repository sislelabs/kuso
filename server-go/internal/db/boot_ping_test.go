package db

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"kuso/server/internal/serverstate"
)

// A recovering Postgres refuses connections for a while; boot must wait it
// out instead of exiting after the first few seconds.
func TestPingWithBackoff_WaitsForRecovery(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		ping := func(context.Context) error {
			calls++
			if calls < 3 {
				return errors.New("the database system is in recovery mode")
			}
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := pingWithBackoff(ctx, ping, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
			t.Fatalf("want success after recovery, got %v", err)
		}
		if calls != 3 {
			t.Fatalf("calls = %d, want 3", calls)
		}
	})
}

func TestPingWithBackoff_GivesUpAtDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		want := errors.New("connection refused")
		ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := pingWithBackoff(ctx, func(context.Context) error { return want }, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if !errors.Is(err, want) {
			t.Fatalf("err = %v, want the last ping error", err)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("did not stop at the context deadline")
		}
	})
}

// OpenWaiting keeps trying until its context ends and reports every try,
// so kuso-server's boot handler can tell a wait from a wedged process.
//
// Not parallel: a refused dial marks the database down for the whole process.
func TestOpenWaiting_ReportsEachTryUntilCancelled(t *testing.T) {
	t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	var tries int
	_, err := OpenWaiting(ctx, "postgres://u:p@127.0.0.1:1/kuso?sslmode=disable", func(err error) {
		if err == nil {
			t.Error("a closed port answered")
		}
		tries++
	})
	if err == nil || tries < 2 {
		t.Fatalf("err = %v after %d tries, want an error after several", err, tries)
	}
}
