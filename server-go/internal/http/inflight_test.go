package http

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testLimiter(signed, perCaller int, slowAfter time.Duration) *inFlightLimiter {
	l := newInFlightLimiter(func(r *http.Request) (string, bool) {
		k := r.Header.Get("X-Tok")
		return k, k != ""
	})
	l.signed, l.public, l.slow = make(chan struct{}, signed), make(chan struct{}, 1), make(chan struct{}, 1)
	l.perCaller, l.slowAfter = perCaller, slowAfter
	return l
}

type limiterRig struct {
	h       http.Handler
	entered chan struct{}
	release chan struct{}
}

func newLimiterRig(l *inFlightLimiter) *limiterRig {
	g := &limiterRig{entered: make(chan struct{}), release: make(chan struct{})}
	g.h = l.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("hold") {
			g.entered <- struct{}{}
			<-g.release
		}
	}))
	return g
}

func (g *limiterRig) get(path, tok string) int {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	if tok != "" {
		r.Header.Set("X-Tok", tok)
	}
	g.h.ServeHTTP(w, r)
	return w.Code
}

func (g *limiterRig) hold(path, tok string) {
	go g.get(path, tok)
	<-g.entered
}

// A full limiter must not fail the kubelet's probes: that takes a busy
// but healthy replica out of the Service.
func TestInFlightLimitExemptsProbes(t *testing.T) {
	t.Parallel()
	g := newLimiterRig(testLimiter(1, 1, time.Hour))
	defer close(g.release)
	g.hold("/api/slow?hold", "a")
	for path, want := range map[string]int{"/healthz": 200, "/readyz": 200, "/api/projects": 503} {
		if got := g.get(path, "b"); got != want {
			t.Errorf("%s while full: %d, want %d", path, got, want)
		}
	}
}

// A client without a token, or one slowly reading a static file, leaves the
// signed-in pool alone.
func TestInFlightPublicPoolIsSeparate(t *testing.T) {
	g := newLimiterRig(testLimiter(1, 1, time.Hour))
	defer close(g.release)
	g.hold("/_next/static/a.js?hold", "a")
	if got := g.get("/api/auth/login", ""); got != 503 {
		t.Errorf("second public request: %d", got)
	}
	if got := g.get("/api/projects", "a"); got != 200 {
		t.Errorf("signed request while public is full: %d", got)
	}
}

// One token can't take every slot.
func TestInFlightPerCaller(t *testing.T) {
	t.Parallel()
	g := newLimiterRig(testLimiter(3, 2, time.Hour))
	defer close(g.release)
	g.hold("/api/x?hold", "a")
	g.hold("/api/x?hold", "a")
	if got := g.get("/api/projects", "a"); got != 503 {
		t.Errorf("third request of one token: %d", got)
	}
	if got := g.get("/api/projects", "b"); got != 200 {
		t.Errorf("another token: %d", got)
	}
}

// No handler keeps a shared slot for long, whatever it does.
func TestInFlightSlowRequestGivesItsSlotBack(t *testing.T) {
	t.Parallel()
	l := testLimiter(1, 1, 10*time.Millisecond)
	g := newLimiterRig(l)
	g.hold("/api/download?hold", "a")
	deadline := time.Now().Add(5 * time.Second)
	for g.get("/api/projects", "a") != 200 {
		if time.Now().After(deadline) {
			t.Fatal("a slow request still holds the shared slot")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The slow pool is bounded too: the next one stays where it is.
	g.hold("/api/download?hold", "a")
	time.Sleep(50 * time.Millisecond)
	if got := g.get("/api/projects", "b"); got != 503 {
		t.Errorf("slow pool full: %d, want 503", got)
	}
	close(g.release)
	for {
		l.mu.Lock()
		held := len(l.held)
		l.mu.Unlock()
		if len(l.signed)+len(l.slow)+held == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slots leaked: %d signed, %d slow, %d callers", len(l.signed), len(l.slow), held)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Handlers move their own connection's deadlines (long uploads, static
// files); every wrapper in the chain has to let them.
func TestResponseControllerReachesTheConnection(t *testing.T) {
	t.Parallel()
	var read, write error
	h := slogRequest(slog.New(slog.DiscardHandler))(compressJSON()(metricsMW(newInFlightLimiter(nil).middleware(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rc := http.NewResponseController(w)
			read, write = rc.SetReadDeadline(time.Now().Add(time.Minute)), rc.SetWriteDeadline(time.Now().Add(time.Minute))
		})))))
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/admin/restore")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if read != nil || write != nil {
		t.Errorf("deadlines not set: read %v, write %v", read, write)
	}
}
