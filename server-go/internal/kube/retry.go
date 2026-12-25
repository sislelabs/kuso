package kube

import (
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
)

// RetryOnError is client-go's retry.OnError, except that it always returns
// what the last call of fn returned. client-go's takes a deadline or a
// cancellation in fn's error for its own backoff running out, and then
// returns the last retriable error: nil when there was none, so a write that
// never happened looks like one that worked.
func RetryOnError(backoff wait.Backoff, retriable func(error) bool, fn func() error) error {
	var last error
	_ = retry.OnError(backoff, retriable, func() error {
		last = fn()
		return last
	})
	return last
}

// RetryOnConflict is RetryOnError for write conflicts.
func RetryOnConflict(backoff wait.Backoff, fn func() error) error {
	return RetryOnError(backoff, apierrors.IsConflict, fn)
}

// Retry timings, so callers don't need client-go's retry package.
var (
	DefaultRetry   = retry.DefaultRetry
	DefaultBackoff = retry.DefaultBackoff
)
