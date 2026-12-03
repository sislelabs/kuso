package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"

	"kuso/server/internal/serverstate"
)

type flakyConnector struct{ calls int }

func (c *flakyConnector) Connect(context.Context) (driver.Conn, error) {
	c.calls++
	if c.calls == 1 {
		return nil, ErrUnavailable
	}
	return probeConn{}, nil
}
func (c *flakyConnector) Driver() driver.Driver { return nil }

type probeConn struct{}

func (probeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (probeConn) Close() error                        { return nil }
func (probeConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (probeConn) Ping(context.Context) error          { return nil }

// The pool can answer the check with another dial's ErrUnavailable while the
// database is marked down; Probe must still dial and see it is back.
func TestProbeDialsPastAPoolAnswer(t *testing.T) {
	serverstate.SetDBUnavailable(true)
	t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
	oc := outageConnector{&flakyConnector{}}
	pool := sql.OpenDB(oc)
	connectors.Store(pool, oc)
	t.Cleanup(func() { connectors.Delete(pool); _ = pool.Close() })

	if err := Probe(context.Background(), pool); err != nil {
		t.Fatalf("Probe = %v; want the database seen back", err)
	}
	if serverstate.DBUnavailable() {
		t.Fatal("a successful probe dial did not mark the database up")
	}
}
