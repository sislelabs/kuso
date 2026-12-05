package kusoclient

import (
	"context"
	"net/http"
	"sync/atomic"
)

// DBUnavailableNote starts a tool result when an answer behind it was
// served while kuso's database was down.
const DBUnavailableNote = "note: kuso's database is unavailable: lists may be empty or stale"

// DBState records whether any answer within one tool call carried
// X-Kuso-Db: unavailable. kuso-server still answers what it reads from the
// cluster then, and answers [] for what it couldn't read from the database.
type DBState struct{ down atomic.Bool }

// Unavailable reports whether an answer said the database was down.
func (s *DBState) Unavailable() bool { return s.down.Load() }

type dbStateKey struct{}

// WithDBState makes the requests of ctx record the database state.
func WithDBState(ctx context.Context) (context.Context, *DBState) {
	s := &DBState{}
	return context.WithValue(ctx, dbStateKey{}, s), s
}

func noteDBState(ctx context.Context, h http.Header) {
	if s, _ := ctx.Value(dbStateKey{}).(*DBState); s != nil && h.Get("X-Kuso-Db") == "unavailable" {
		s.down.Store(true)
	}
}
