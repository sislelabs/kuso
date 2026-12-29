package snapshot

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCache(t *testing.T) {
	t.Parallel()
	var now atomic.Int64
	c := &Cache[int]{Fresh: time.Minute, Max: time.Hour, Timeout: time.Minute, Now: func() time.Time { return time.Unix(now.Load(), 0) }}
	var builds atomic.Int32
	gate := make(chan struct{})
	build := func(context.Context) (int, error) { <-gate; return int(builds.Add(1)), nil }

	// Many viewers of a cold cache: one build, and a viewer who leaves
	// doesn't cancel it for the rest.
	gone, leave := context.WithCancel(t.Context())
	leave()
	if _, _, err := c.Get(gone, build); !errors.Is(err, context.Canceled) {
		t.Fatalf("left early: %v", err)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, _, err := c.Get(t.Context(), build); err != nil || v != 1 {
				t.Errorf("cold: %d %v", v, err)
			}
		}()
	}
	close(gate)
	wg.Wait()

	// Past Fresh: the old value at once, with its age, and one refresh.
	now.Add(120)
	gate = make(chan struct{})
	for range 5 {
		if v, at, err := c.Get(t.Context(), build); err != nil || v != 1 || at.Unix() != 0 {
			t.Errorf("stale: %d %v %v", v, at, err)
		}
	}
	close(gate)
	if v, at, err := c.Refresh(t.Context(), build); err != nil || v < 2 || at.Unix() != 120 {
		t.Errorf("refresh: %d %v %v", v, at, err)
	}

	// A failed refresh keeps the last good value; past Max it is an error.
	bad := func(context.Context) (int, error) { return 0, errors.New("down") }
	if _, _, err := c.Refresh(t.Context(), bad); err == nil {
		t.Error("failed refresh reported no error")
	}
	if v, _, err := c.Get(t.Context(), bad); err != nil || v < 2 {
		t.Errorf("after a failed refresh: %d %v", v, err)
	}
	now.Add(7200)
	if _, _, err := c.Get(t.Context(), bad); err == nil {
		t.Error("a two-hour-old value served as current")
	}

	// A panicking build fails its callers and doesn't wedge the next one.
	if _, _, err := c.Refresh(t.Context(), func(context.Context) (int, error) { panic("boom") }); err == nil {
		t.Error("panic reported no error")
	}
	if _, _, err := c.Refresh(t.Context(), build); err != nil {
		t.Errorf("after a panic: %v", err)
	}
}
