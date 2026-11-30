package handlers

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

// promDialTimeout: Prometheus is in the cluster, so a dial that takes
// longer is not going to succeed.
const promDialTimeout = 2 * time.Second

// promTransport remembers for promFailTTL that a Prometheus could not be
// reached. An install without one (or with one that is down) otherwise
// waits out the dial on every query of every handler: the metrics export
// alone makes three and took 14-20s.
type promTransport struct {
	next http.RoundTripper

	mu   sync.Mutex
	down map[string]promDown // by host
}

type promDown struct {
	at  time.Time
	err error
}

func newPromTransport() *promTransport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: promDialTimeout, KeepAlive: 30 * time.Second}).DialContext
	return &promTransport{next: tr, down: map[string]promDown{}}
}

func (t *promTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Host
	t.mu.Lock()
	d, ok := t.down[host]
	t.mu.Unlock()
	if ok && time.Since(d.at) < promFailTTL {
		return nil, d.err
	}
	resp, err := t.next.RoundTrip(req)
	var op *net.OpError
	switch {
	case err == nil:
		t.mu.Lock()
		delete(t.down, host)
		t.mu.Unlock()
	case errors.As(err, &op) && op.Op == "dial" && !errors.Is(req.Context().Err(), context.Canceled):
		t.mu.Lock()
		t.down[host] = promDown{at: time.Now(), err: err}
		t.mu.Unlock()
	}
	return resp, err
}
