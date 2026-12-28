package handlers

import (
	"context"
	"net/http"
	"time"
)

// readTimeout bounds a read that waits on the cluster, so that a hung kube
// API answers with an error instead of holding the request.
var readTimeout = 30 * time.Second

// timed is h with readTimeout on its context.
func timed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readTimeout)
		defer cancel()
		h(w, r.WithContext(ctx))
	}
}
