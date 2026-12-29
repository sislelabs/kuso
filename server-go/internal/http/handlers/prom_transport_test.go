package handlers

import (
	"errors"
	"net"
	"net/http"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An unreachable Prometheus is asked once per promFailTTL, not once per
// query of every handler.
func TestPromTransportRemembersAnUnreachablePrometheus(t *testing.T) {
	t.Parallel()
	calls := 0
	next := error(&net.OpError{Op: "dial", Err: errors.New("no such host")})
	tr := newPromTransport()
	tr.next = roundTrip(func(*http.Request) (*http.Response, error) {
		calls++
		if next != nil {
			return nil, next
		}
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	get := func(url string) error {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	for range 3 {
		if get("http://prom-a/x") == nil {
			t.Fatal("want the dial error")
		}
	}
	if calls != 1 {
		t.Fatalf("%d dials, want 1", calls)
	}
	next = nil
	if err := get("http://prom-b/x"); err != nil {
		t.Fatalf("another host must not be affected: %v", err)
	}
	// A slow or failed query says nothing about reachability.
	next = errors.New("read: connection reset")
	_ = get("http://prom-b/x")
	next = nil
	if err := get("http://prom-b/x"); err != nil {
		t.Fatalf("a non-dial error must not be remembered: %v", err)
	}
}
