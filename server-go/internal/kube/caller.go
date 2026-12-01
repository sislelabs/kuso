package kube

import (
	"context"
	"errors"
)

// ErrWriteRefused: policy refuses the request's caller this write, so nothing
// may make it on their behalf later.
var ErrWriteRefused = errors.New("write refused")

type valuesKey struct{}

type valuesFrom int

const (
	valuesServer valuesFrom = iota + 1
	valuesStored
)

// WithServerValues marks writes whose values the server produced or copied
// within the project (a provisioned database's credentials, an env-group
// clone, a rename): the request chose none of them, so
// internal/secretflow does not judge them as its caller's.
func WithServerValues(ctx context.Context) context.Context {
	return context.WithValue(ctx, valuesKey{}, valuesServer)
}

// WithStoredValues marks writes that bring back values kuso kept (an undo).
// Their caller chose which, but need not know them.
func WithStoredValues(ctx context.Context) context.Context {
	return context.WithValue(ctx, valuesKey{}, valuesStored)
}

// ServerValues reports a context of WithServerValues.
func ServerValues(ctx context.Context) bool { return ctx.Value(valuesKey{}) == valuesServer }

// StoredValues reports a context of WithStoredValues.
func StoredValues(ctx context.Context) bool { return ctx.Value(valuesKey{}) == valuesStored }

type recordedKey struct{}

// WithRecorded marks a write that only spells out what an object already
// means, such as a default made explicit.
func WithRecorded(ctx context.Context) context.Context {
	return context.WithValue(ctx, recordedKey{}, true)
}

// Recorded reports a context of WithRecorded.
func Recorded(ctx context.Context) bool { return ctx.Value(recordedKey{}) != nil }
