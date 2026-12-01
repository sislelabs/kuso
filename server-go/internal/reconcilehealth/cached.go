package reconcilehealth

import (
	"context"
	"sync"
	"time"

	"kuso/server/internal/snapshot"
)

// CachedScanner serves the report endpoint. Every open Settings → Health
// tab polls every 30s, and each poll used to run a full scan. Polls share
// one scan, which no closed tab can cancel. A failed scan keeps the last
// report until that is too old to show.
//
// Only the read-only report goes through this. Remediation re-scans with
// the plain Scanner so it always acts on current state.
type CachedScanner struct {
	Scanner *Scanner
	TTL     time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu   sync.Mutex
	byNS map[string]*snapshot.Cache[*Report]
}

// cachedScanBudget bounds one shared scan, and cachedScanMax how old a report
// may be while the next one runs.
const (
	cachedScanBudget = time.Minute
	cachedScanMax    = 4
)

// Scan returns the last report for namespace, refreshing it in the
// background past TTL and waiting for a new one past cachedScanMax TTLs. The
// returned Report is shared; callers must not mutate it.
func (c *CachedScanner) Scan(ctx context.Context, namespace string) (*Report, error) {
	c.mu.Lock()
	sc := c.byNS[namespace]
	if sc == nil {
		if c.byNS == nil {
			c.byNS = map[string]*snapshot.Cache[*Report]{}
		}
		sc = &snapshot.Cache[*Report]{Fresh: c.TTL, Max: cachedScanMax * c.TTL, Timeout: cachedScanBudget, Now: c.Now}
		c.byNS[namespace] = sc
	}
	c.mu.Unlock()
	rep, _, err := sc.Get(ctx, func(ctx context.Context) (*Report, error) {
		rep, err := c.Scanner.Scan(ctx, namespace)
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		return rep, err
	})
	return rep, err
}
