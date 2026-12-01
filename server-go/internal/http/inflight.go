package http

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"kuso/server/internal/httperr"
)

const (
	// inFlightSigned bounds the requests that carry a valid token.
	inFlightSigned = 100
	// inFlightPerCaller is how many of those one token may hold.
	inFlightPerCaller = 60
	// inFlightPublic bounds everything else: login, webhooks, static files.
	// Nobody without a token can take a slot from somebody with one.
	inFlightPublic = 100
	// A request older than slowAfter gives its slot back and counts against
	// inFlightSlow instead: downloads, uploads, drains and anything else that
	// mostly waits must not hold what short requests share.
	slowAfter    = 10 * time.Second
	inFlightSlow = 100
	// staticWriteWindow is how long a client may take over a static file.
	staticWriteWindow = 2 * time.Minute
)

type inFlightLimiter struct {
	// caller names the token a request carries, ok false for none. nil
	// treats every request as signed.
	caller    func(*http.Request) (key string, ok bool)
	signed    chan struct{}
	public    chan struct{}
	slow      chan struct{}
	perCaller int
	slowAfter time.Duration

	mu   sync.Mutex
	held map[string]int
}

func newInFlightLimiter(caller func(*http.Request) (string, bool)) *inFlightLimiter {
	return &inFlightLimiter{
		caller:    caller,
		signed:    make(chan struct{}, inFlightSigned),
		public:    make(chan struct{}, inFlightPublic),
		slow:      make(chan struct{}, inFlightSlow),
		perCaller: inFlightPerCaller,
		slowAfter: slowAfter,
		held:      map[string]int{},
	}
}

// middleware answers 503 with Retry-After when the caller's pool is full.
// Streams and the kubelet's probes bypass it: a burst of API calls must not
// read as a dead replica. An MCP call has its own cap, and each API request
// it makes takes a slot here.
func (l *inFlightLimiter) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if isStreamingPath(p) || p == mcpPath || p == "/healthz" || p == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		static := isStaticRequest(r)
		key, pool := "", l.public
		if !static {
			signed := l.caller == nil
			if l.caller != nil {
				key, signed = l.caller(r)
			}
			if signed {
				pool = l.signed
			}
		}
		release, ok := l.take(pool, key)
		if !ok {
			w.Header().Set("Retry-After", "1")
			httperr.Write(w, http.StatusServiceUnavailable, "server busy, retry shortly")
			return
		}
		defer release()
		if static {
			rc := http.NewResponseController(w)
			if rc.SetWriteDeadline(time.Now().Add(staticWriteWindow)) == nil {
				// The deadline belongs to the connection, which serves other
				// requests after this one.
				defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
			}
		}
		next.ServeHTTP(w, r)
	})
}

// take reserves a slot of pool; release gives back whatever the request
// holds by then.
func (l *inFlightLimiter) take(pool chan struct{}, key string) (release func(), ok bool) {
	if !l.add(key) {
		return nil, false
	}
	select {
	case pool <- struct{}{}:
	default:
		l.drop(key)
		return nil, false
	}
	var (
		mu   sync.Mutex
		done bool
	)
	cur := pool
	t := time.AfterFunc(l.slowAfter, func() {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		select {
		case l.slow <- struct{}{}:
			<-pool
			cur = l.slow
			l.drop(key)
			key = ""
		default:
		}
	})
	return func() {
		t.Stop()
		mu.Lock()
		defer mu.Unlock()
		done = true
		<-cur
		l.drop(key)
	}, true
}

func (l *inFlightLimiter) add(key string) bool {
	if key == "" {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held[key] >= l.perCaller {
		return false
	}
	l.held[key]++
	return true
}

func (l *inFlightLimiter) drop(key string) {
	if key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held[key]--; l.held[key] <= 0 {
		delete(l.held, key)
	}
}

// isStaticRequest is a read of the web bundle or an install script.
func isStaticRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	p := r.URL.Path
	return !strings.HasPrefix(p, "/api/") && !strings.HasPrefix(p, "/ws/") && p != mcpPath && p != "/metrics"
}
