package notify

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// However many workers there are, one of them polls; a claimed row frees the
// next worker before it is delivered.
func TestOutboxOneWorkerPollsAtATime(t *testing.T) {
	t.Parallel()
	var polling, peak, polls atomic.Int32
	turn := make(chan struct{}, 1)
	turn <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	d := &Dispatcher{logger: slog.New(slog.DiscardHandler)}
	// A follower polls nothing, but still takes its turn.
	d.isLeader = func() bool {
		polls.Add(1)
		if n := polling.Add(1); n > peak.Load() {
			peak.Store(n)
		}
		time.Sleep(time.Millisecond)
		polling.Add(-1)
		return false
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Add(1)
		go func() { defer wg.Done(); d.outboxWorker(ctx, i, turn) }()
	}
	wg.Wait()
	if peak.Load() != 1 || polls.Load() > 2 {
		t.Errorf("peak %d workers, %d polls in 300ms", peak.Load(), polls.Load())
	}
}
