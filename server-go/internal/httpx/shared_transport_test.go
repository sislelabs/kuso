package httpx

import (
	"net/http"
	"testing"
	"time"
)

// S4-06: a client per call must not be a connection pool per call.
func TestClientsShareATransport(t *testing.T) {
	t.Parallel()
	a, b := SSRFSafeClient(time.Second), SSRFSafeClient(0)
	c := SSRFSafeNoRedirectClient(time.Second)
	if a.Transport != b.Transport || a.Transport != c.Transport {
		t.Error("clients have transports of their own")
	}
	if a.Transport.(*http.Transport).IdleConnTimeout <= 0 {
		t.Error("idle connections are never closed")
	}
}
