package kusoCli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// tunnelRefusedError is a dial the server answered and won't answer
// differently next time.
type tunnelRefusedError struct {
	status int
	msg    string
}

func (e *tunnelRefusedError) Error() string { return e.msg }

// tunnelRetryDelays are the waits between dial attempts. Each local
// connection dials its own stream, so this is what carries an app through a
// kuso-server rollout or a dropped network: about 8s, inside the connect
// timeout of common drivers.
var tunnelRetryDelays = []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

// dialTunnel opens one tunnel stream, retrying what can recover.
func dialTunnel(ctx context.Context, wsURL, tok string) (*websocket.Conn, error) {
	for attempt := 0; ; attempt++ {
		ws, err := dialTunnelOnce(ctx, wsURL, tok)
		if err == nil {
			return ws, nil
		}
		var refused *tunnelRefusedError
		if errors.As(err, &refused) || attempt == len(tunnelRetryDelays) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(tunnelRetryDelays[attempt]):
		}
	}
}

func dialTunnelOnce(ctx context.Context, wsURL, tok string) (*websocket.Conn, error) {
	ws, resp, err := wsDialer([]string{"kuso.bearer", tok}).DialContext(ctx, wsURL, wsHeader())
	if err == nil {
		return ws, nil
	}
	if resp == nil {
		return nil, fmt.Errorf("tunnel dial: %w", err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := apiErrorMessage(resp.StatusCode, string(body))
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return nil, &tunnelRefusedError{resp.StatusCode, msg}
	}
	return nil, errors.New(msg)
}

// serveTunnel forwards every connection ln accepts through its own stream
// until ctx ends, then closes ln and the open connections. A stream that
// drops ends only its own connection; the next one dials afresh.
func serveTunnel(ctx context.Context, ln net.Listener, wsURL, tok string) error {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	report := newErrorReporter()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return fmt.Errorf("accept: %w", err)
		}
		wg.Go(func() {
			defer c.Close()
			if err := proxyOneConnection(ctx, c, wsURL, tok); err != nil && ctx.Err() == nil {
				report(err)
			}
		})
	}
}

// newErrorReporter prints tunnel errors, but not the same one more than
// every few seconds: a client pool retries in a tight loop.
func newErrorReporter() func(error) {
	var mu sync.Mutex
	var last string
	var at time.Time
	return func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if err.Error() == last && time.Since(at) < 10*time.Second {
			return
		}
		last, at = err.Error(), time.Now()
		fmt.Fprintf(os.Stderr, "[kuso] tunnel: %v\n", err)
	}
}
