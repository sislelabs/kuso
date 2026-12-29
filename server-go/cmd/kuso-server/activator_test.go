package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
)

// An anonymous client must not be able to park ~1 MiB of headers per
// request in the activator (hostile-1): Go's default limit is 1 MiB.
func TestActivatorServer_RefusesLargeHeaders(t *testing.T) {
	t.Parallel()
	srv := newActivatorServer("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	status := func(headerBytes int) int {
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var b strings.Builder
		for b.Len() < headerBytes {
			fmt.Fprintf(&b, "X-A: %s\r\n", strings.Repeat("a", 4000))
		}
		fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: app.example.com\r\n%s\r\n", b.String())
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := status(16 << 10); got != http.StatusOK {
		t.Errorf("16 KiB of headers: status %d, want 200", got)
	}
	if got := status(256 << 10); got != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("256 KiB of headers: status %d, want 431", got)
	}
}
