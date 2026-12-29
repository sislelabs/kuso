package main

import (
	"context"
	"testing"
	"time"
)

// LOOP-20: after a lease flap the previous tenure's cleanup goroutine can
// run after the new tenure started. It must then do nothing, or it turns
// leaderActive off and unregisters the new tenure's loops.
func TestLeaseTenureStaleCleanupIsNoop(t *testing.T) {
	t.Parallel()
	var lt leaseTenure
	active := false
	old := lt.begin(func() { active = true })
	cur := lt.begin(func() { active = true })

	lt.end(old, func() { active = false })
	if !active {
		t.Fatal("stale tenure cleanup cleared the current tenure's state")
	}
	lt.end(cur, func() { active = false })
	if active {
		t.Fatal("current tenure's own cleanup did not run")
	}
}

func TestLeaseLostDuringStartIsCleanedUpAfterIt(t *testing.T) {
	t.Parallel()
	var lt leaseTenure
	ctx, lose := context.WithCancel(context.Background())
	gen := lt.begin(nil)
	registered := []string{"early"}
	lose()
	registered = append(registered, "late")
	cleaned := make(chan int, 1)
	lt.endWith(ctx, gen, func() { cleaned <- len(registered) })
	select {
	case n := <-cleaned:
		if n != 2 {
			t.Fatalf("cleanup saw %d loops, want 2", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a tenure that ended while starting was never cleaned up")
	}
}
