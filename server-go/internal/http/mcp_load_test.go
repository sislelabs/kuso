package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kuso/server/internal/auth"
	httphandlers "kuso/server/internal/http/handlers"
)

// An agent that waits holds nothing other agents need: with every API slot's
// worth of calls asleep, the next call still runs.
func TestMCPWaitersDoNotBlockOthers(t *testing.T) {
	httphandlers.SetRateLimiterDB(nil)
	iss, err := auth.NewIssuer(strings.Repeat("k", 48), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	asleep, wake := make(chan struct{}), make(chan struct{})
	m := &mcpServer{slots: make(chan struct{}, mcpConcurrent), open: map[string]int{}}
	m.tools = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("wait") {
			asleep <- struct{}{}
			<-wake
		}
	})
	h := iss.Middleware()(http.HandlerFunc(m.serve))
	toks := map[string]string{}
	for _, u := range []string{"a", "b"} {
		toks[u], _ = iss.Sign(auth.Claims{UserID: u})
	}
	post := func(path, user string) int {
		return mcpPost(h, path, toks[user], mcpList, nil).Code
	}
	var wg sync.WaitGroup
	for range mcpOpenPerToken {
		wg.Add(1)
		go func() { defer wg.Done(); post("/mcp?wait", "a") }()
		<-asleep
	}
	if got := post("/mcp", "a"); got != http.StatusTooManyRequests {
		t.Errorf("token over its own cap: %d", got)
	}
	if got := post("/mcp", "b"); got != 200 {
		t.Errorf("another token: %d", got)
	}
	close(wake)
	wg.Wait()
	if m.total != 0 || len(m.open) != 0 {
		t.Errorf("calls leaked: %d, %v", m.total, m.open)
	}
}

// The tools' API requests share the slots, queue for them and give them back.
func TestMCPRequestsShareSlots(t *testing.T) {
	slots := make(chan struct{}, 2)
	var now, peak atomic.Int32
	tr := &apiTransport{from: httptest.NewRequest("POST", "/mcp", nil), slots: slots, api: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := now.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		now.Add(-1)
	})}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(t.Context(), "GET", "http://kuso-server/api/x", nil)
			if _, err := tr.RoundTrip(req); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if peak.Load() != 2 || len(slots) != 0 {
		t.Errorf("peak %d, held %d", peak.Load(), len(slots))
	}
}
