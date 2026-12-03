package db

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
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
