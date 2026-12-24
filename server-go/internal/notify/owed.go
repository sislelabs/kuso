package notify

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/lib/pq"
)

const (
	owedRetry  = 5 * time.Second
	owedCap    = 500
	owedMaxAge = 6 * time.Hour
)

// owedEvent is one the database didn't take when it was emitted.
type owedEvent struct {
	e Event
	// hook: the event hook has yet to run for it.
	hook bool
}

// owe keeps an event for flushOwed. Past owedCap the oldest goes.
func (d *Dispatcher) owe(o *owedEvent) {
	if d.db == nil {
		return
	}
	d.owedMu.Lock()
	defer d.owedMu.Unlock()
	d.owed = append(d.owed, o)
	if over := len(d.owed) - owedCap; over > 0 {
		d.logger.Warn("notify: too many events wait for the database, dropping the oldest", "dropped", over)
		d.owed = slices.Delete(d.owed, 0, over)
	}
}

// flushOwed writes what is owed, in order, and stops at the first failure.
func (d *Dispatcher) flushOwed(ctx context.Context) error {
	if d.db == nil || d.owedLen() == 0 {
		return nil
	}
	asked := time.Now()
	d.flushMu.Lock()
	defer d.flushMu.Unlock()
	// Everyone who waited for a flush that failed shares its result, or
	// each would wait out the write timeout in turn.
	if d.flushedAt.After(asked) {
		return d.flushedErr
	}
	for {
		d.owedMu.Lock()
		if len(d.owed) == 0 {
			d.owedMu.Unlock()
			return nil
		}
		o := d.owed[0]
		d.owedMu.Unlock()

		if time.Since(o.e.Timestamp) < owedMaxAge {
			if err := d.record(ctx, sanitize(o.e)); err != nil && !unwritable(err) {
				d.flushedAt, d.flushedErr = time.Now(), err
				return err
			} else if err == nil && o.hook {
				d.accepted(sanitize(o.e))
			}
		}
		d.owedMu.Lock()
		// owe may have dropped the head meanwhile.
		if len(d.owed) > 0 && d.owed[0] == o {
			d.owed = slices.Delete(d.owed, 0, 1)
		}
		d.owedMu.Unlock()
	}
}

func (d *Dispatcher) owedLen() int {
	d.owedMu.Lock()
	defer d.owedMu.Unlock()
	return len(d.owed)
}

// unwritable: Postgres refuses this event's data and always will, so it must
// not hold up the ones behind it.
func unwritable(err error) bool {
	var pe *pq.Error
	return errors.As(err, &pe) && (pe.Code.Class() == "22" || pe.Code.Class() == "23")
}
