// Package snapshot keeps the last result of an expensive read and refreshes
// it in the background, so many viewers cost one read and none of them waits
// for a sweep that is already known.
package snapshot

import (
	"context"
	"sync"
	"time"

	"kuso/server/internal/safego"
)

// Cache holds one value. The zero value needs Fresh, Max and Timeout set.
// Values are shared; callers must not mutate them.
type Cache[T any] struct {
	// Fresh is how long a value is served without a refresh.
	Fresh time.Duration
	// Max is how long it is served while a refresh runs in the background.
	// Past it, callers wait for the refresh.
	Max time.Duration
	// Timeout bounds one build, which outlives the request that started it.
	Timeout time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu     sync.Mutex
	val    T
	at     time.Time
	has    bool
	flight *flight[T]
}

type flight[T any] struct {
	done chan struct{}
	val  T
	at   time.Time
	err  error
}

func (c *Cache[T]) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Get returns the value and when it was taken.
func (c *Cache[T]) Get(ctx context.Context, build func(context.Context) (T, error)) (T, time.Time, error) {
	c.mu.Lock()
	age := c.now().Sub(c.at)
	if c.has && age < c.Fresh {
		defer c.mu.Unlock()
		return c.val, c.at, nil
	}
	f := c.start(ctx, build)
	if c.has && age < c.Max {
		defer c.mu.Unlock()
		return c.val, c.at, nil
	}
	c.mu.Unlock()
	return f.wait(ctx)
}

// Refresh waits for a build that starts now, or the one already running.
func (c *Cache[T]) Refresh(ctx context.Context, build func(context.Context) (T, error)) (T, time.Time, error) {
	c.mu.Lock()
	f := c.start(ctx, build)
	c.mu.Unlock()
	return f.wait(ctx)
}

// start joins the running build or begins one. c.mu is held.
func (c *Cache[T]) start(ctx context.Context, build func(context.Context) (T, error)) *flight[T] {
	if c.flight != nil {
		return c.flight
	}
	f := &flight[T]{done: make(chan struct{}), err: context.Canceled}
	c.flight = f
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.Timeout)
	safego.Go(nil, "snapshot-build", func() {
		defer cancel()
		defer func() {
			c.mu.Lock()
			if f.err == nil {
				c.val, c.at, c.has = f.val, f.at, true
			}
			c.flight = nil
			c.mu.Unlock()
			close(f.done)
		}()
		at := c.now()
		v, err := build(bctx)
		f.val, f.at, f.err = v, at, err
	})
	return f
}

func (f *flight[T]) wait(ctx context.Context) (T, time.Time, error) {
	select {
	case <-f.done:
		return f.val, f.at, f.err
	case <-ctx.Done():
		var zero T
		return zero, time.Time{}, ctx.Err()
	}
}
