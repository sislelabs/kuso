package handlers

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// errorSummaryTTL: every open home page and canvas polls the summary, and
// it aggregates the whole window's errors each time. Well under the 60s
// poll, so a badge lags by at most one poll.
const errorSummaryTTL = 30 * time.Second

// errorSummaryTimeout bounds the shared query. It is detached from the
// request: the answer is for everyone waiting on it.
const errorSummaryTimeout = 10 * time.Second

type errorSummaries = map[string]map[string]errorSummaryServiceResponse

type errorSummaryEntry struct {
	at  time.Time
	val errorSummaries
}

// errorSummaryCache holds recent summaries. Entries are shared; callers
// must not mutate them.
type errorSummaryCache struct {
	mu  sync.Mutex
	gen int // bumped by reset, so a query started before it isn't stored
	m   map[string]errorSummaryEntry
	sf  singleflight.Group
}

// reset drops everything, so a group resolved on this replica leaves its
// badge at once.
func (c *errorSummaryCache) reset() {
	c.mu.Lock()
	c.gen++
	c.m = nil
	c.mu.Unlock()
}

func (c *errorSummaryCache) get(key string) (errorSummaries, int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[key]
	return e.val, c.gen, ok && time.Since(e.at) < errorSummaryTTL
}

func (c *errorSummaryCache) put(key string, gen int, v errorSummaries) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return
	}
	for k, e := range c.m {
		if time.Since(e.at) >= errorSummaryTTL {
			delete(c.m, k)
		}
	}
	if c.m == nil {
		c.m = map[string]errorSummaryEntry{}
	}
	c.m[key] = errorSummaryEntry{at: time.Now(), val: v}
}

// summarizeCached is summarize with a short cache, one query at a time per
// distinct question.
func (h *ErrorsHandler) summarizeCached(ctx context.Context, projects []string, env string, window time.Duration) (errorSummaries, error) {
	key := strings.Join(projects, ",") + "|" + env + "|" + window.String()
	v, gen, ok := h.summaries.get(key)
	if ok {
		return v, nil
	}
	ch := h.summaries.sf.DoChan(fmt.Sprintf("%d|%s", gen, key), func() (any, error) {
		if v, _, ok := h.summaries.get(key); ok {
			return v, nil
		}
		qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), errorSummaryTimeout)
		defer cancel()
		v, err := h.summarize(qctx, projects, env, time.Now().Add(-window))
		if err != nil {
			return nil, err
		}
		h.summaries.put(key, gen, v)
		return v, nil
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return nil, r.Err
		}
		return r.Val.(errorSummaries), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
