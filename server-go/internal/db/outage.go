package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"net"
	"syscall"

	"github.com/lib/pq"

	"kuso/server/internal/serverstate"
)

// ErrUnavailable is returned without touching Postgres while this
// replica's database watch says it is down.
var ErrUnavailable = errors.New("control-plane database unavailable")

// IsOutage reports whether err means Postgres couldn't be reached or
// answered, as opposed to answering with "no such row" or a query error.
// Only an outage may be papered over with a stale cached answer.
func IsOutage(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrUnavailable) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch {
		case pqErr.Code.Class() == "08": // connection exception (PgBouncer's own errors too)
			return true
		case pqErr.Code == "57P01", pqErr.Code == "57P02", pqErr.Code == "57P03", pqErr.Code == "53300":
			// admin/crash shutdown, cannot connect now, too many connections
			return true
		}
	}
	return false
}

// knownDown is the fail-fast check: while the watch has the database
// down, each probe would otherwise sit out the connect timeout.
func knownDown() bool { return serverstate.DBUnavailable() }

type probeKey struct{}

// WithProbe marks ctx as the database check's own: its dials go out while
// the database is marked down, which is how the check sees it come back.
func WithProbe(ctx context.Context) context.Context {
	return context.WithValue(ctx, probeKey{}, true)
}

func isProbe(ctx context.Context) bool {
	v, _ := ctx.Value(probeKey{}).(bool)
	return v
}

// outageConnector makes the pool the first to know about an outage. A dial
// that can't reach Postgres marks it down at once, rather than at the next
// database check, and while it is down every other dial fails at once:
// otherwise each waits out connect_timeout holding a pool slot, background
// loops fill the pool with such dials, and a request queues behind them for
// minutes with no deadline of its own.
type outageConnector struct{ driver.Connector }

func (c outageConnector) Connect(ctx context.Context) (driver.Conn, error) {
	if knownDown() && !isProbe(ctx) {
		return nil, ErrUnavailable
	}
	conn, err := c.Connector.Connect(ctx)
	switch {
	case err == nil:
		serverstate.SetDBUnavailable(false)
	case ctx.Err() == nil && IsOutage(err):
		if !serverstate.DBUnavailable() {
			slog.Default().Warn("control-plane database unreachable", "err", err)
		}
		serverstate.SetDBUnavailable(true)
	}
	return conn, err
}

// openPool opens a lib/pq pool whose dials go through outageConnector.
func openPool(dsn string) (*sql.DB, error) {
	c, err := pq.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(outageConnector{c}), nil
}
