// Package handlers — IP rate limiter for the auth surface.
//
// State lives in Postgres (LoginAttempt table). The previous in-
// process sync.Map version reset on every pod restart and didn't
// share state across replicas, so the effective cap was
// maxAttempts × replicas with a fresh window every roll. With the
// DB-backed limiter, restart and replica fan-out are no longer
// bypass vectors.
//
// The check is one atomic INSERT-on-conflict (see
// db.AllowLoginAttempt). If that query fails the check falls back to
// counting in this process, so a DB blip neither locks everyone out
// nor lifts the cap.
package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"kuso/server/internal/db"
)

// rateLimitMax / rateLimitWindow define the per-bucket cap that gates
// the login + invite-redeem + review + bootstrap + OAuth-start paths.
// Each surface has its own bucket (key prefix in LoginAttempt."ip").
const (
	rateLimitMax    = 10
	rateLimitWindow = 30 * time.Second
)

// limiterDB is the Postgres handle the limiter writes through. Set
// once at boot via SetRateLimiterDB; nil = every request allowed (a server
// without a database).
var (
	limiterDBMu sync.RWMutex
	limiterDB   *db.DB
)

// SetRateLimiterDB wires the limiter to a Postgres handle. Call once
// during router construction. Idempotent so tests can swap handles.
func SetRateLimiterDB(d *db.DB) {
	limiterDBMu.Lock()
	limiterDB = d
	limiterDBMu.Unlock()
}

// Login gets two buckets: (ip, username) at rateLimitMax so a password
// guesser is capped per account, plus a looser per-IP cap so one IP
// can't spray unlimited usernames. Keying on the pair means one noisy
// source (or a proxy we failed to see through) can no longer lock
// every user out of /login.
const loginPerIPMax = 60

// loginPerAccountMax caps guesses at one account from every address
// together. Attempts from the address the account last signed in from
// don't count, so a distributed guesser can't lock its owner out.
const (
	loginPerAccountMax    = 50
	loginPerAccountWindow = 15 * time.Minute
)

// allowAttemptFn is the bucket check; swapped in tests so the keying
// can be exercised without Postgres.
var allowAttemptFn = allowAttempt

// allowAttempt returns (true, 0) when key is under max, (false,
// retryAfter) when over.
func allowAttempt(ctx context.Context, key string, max int) (bool, time.Duration) {
	return allowIn(ctx, key, max, rateLimitWindow)
}

func allowIn(ctx context.Context, key string, max int, window time.Duration) (bool, time.Duration) {
	limiterDBMu.RLock()
	d := limiterDB
	limiterDBMu.RUnlock()
	if d == nil {
		return true, 0
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	res, err := d.AllowLoginAttempt(ctx, key, max, window)
	if err != nil {
		return limiterFallback.allow(key, max, window, time.Now())
	}
	return res.Allowed, res.RetryAfter
}

// localLimiter counts in this process while Postgres can't.
type localLimiter struct {
	mu      sync.Mutex
	buckets map[string]localBucket
}

type localBucket struct {
	count   int
	resetAt time.Time
}

var limiterFallback = &localLimiter{buckets: map[string]localBucket{}}

func (l *localLimiter) allow(key string, max int, window time.Duration, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buckets) > 10_000 {
		for k, b := range l.buckets {
			if !now.Before(b.resetAt) {
				delete(l.buckets, k)
			}
		}
	}
	b := l.buckets[key]
	if !now.Before(b.resetAt) {
		b = localBucket{resetAt: now.Add(window)}
	}
	b.count++
	l.buckets[key] = b
	if b.count > max {
		return false, b.resetAt.Sub(now)
	}
	return true, 0
}

// ipBucket is the limiter key for an address: one IPv6 client controls a
// whole /64, so the /64 is the unit.
func ipBucket(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	if a = a.Unmap().WithZone(""); a.Is4() {
		return a.String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

// allowAccountLogin applies the per-account cap; user is nil when the name
// matched nobody. On false the response is written.
func allowAccountLogin(ctx context.Context, w http.ResponseWriter, r *http.Request, name string, user *db.User) bool {
	key := "login-user:" + strings.ToLower(strings.TrimSpace(name))
	if user != nil {
		key = "login-user:" + user.ID
		if user.LastIP.String != "" && ipBucket(user.LastIP.String) == ipBucket(clientIP(r)) {
			return true
		}
	}
	if ok, retryAfter := allowIn(ctx, key, loginPerAccountMax, loginPerAccountWindow); !ok {
		writeTooMany(w, retryAfter)
		return false
	}
	return true
}

// AllowRequest counts one request against key and answers 429 once max is
// reached within window.
func AllowRequest(ctx context.Context, w http.ResponseWriter, key string, max int, window time.Duration) bool {
	ok, retryAfter := allowIn(ctx, key, max, window)
	if !ok {
		writeTooMany(w, retryAfter)
	}
	return ok
}

func writeTooMany(w http.ResponseWriter, retryAfter time.Duration) {
	seconds := int(retryAfter.Seconds())
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", itoaShort(seconds))
	writeErr(w, http.StatusTooManyRequests, "too many requests")
}

// withRateLimit wraps the handler with a per-IP bucket in its own
// scope, so exhausting one public surface (e.g. review-token probing)
// doesn't 429 the others.
func withRateLimit(scope string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, retryAfter := allowAttemptFn(r.Context(), scope+":"+ipBucket(clientIP(r)), rateLimitMax); !ok {
			writeTooMany(w, retryAfter)
			return
		}
		next(w, r)
	}
}

// loginUsername peeks the JSON body for the username and restores the
// body for the handler. Unparseable bodies bucket under "" — the
// handler rejects them anyway.
func loginUsername(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	var body struct {
		Username string `json:"username"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(body.Username))
}

// RateLimitedLogin gates the login endpoint with the per-(ip, username)
// and per-IP login buckets.
func RateLimitedLogin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := ipBucket(clientIP(r))
		if ok, retryAfter := allowAttemptFn(r.Context(), "login-ip:"+ip, loginPerIPMax); !ok {
			writeTooMany(w, retryAfter)
			return
		}
		if ok, retryAfter := allowAttemptFn(r.Context(), "login:"+ip+"|"+loginUsername(r), rateLimitMax); !ok {
			writeTooMany(w, retryAfter)
			return
		}
		next(w, r)
	}
}

// RateLimitedInvite is the wrapper for invite lookup/redemption.
func RateLimitedInvite(next http.HandlerFunc) http.HandlerFunc {
	return withRateLimit("invite", next)
}

// RateLimitedBootstrap is the wrapper for the node-bootstrap script and
// register endpoints.
func RateLimitedBootstrap(next http.HandlerFunc) http.HandlerFunc {
	return withRateLimit("bootstrap", next)
}

// RateLimitedReview gates the public, unauthenticated reviewer-page
// endpoints. The 32-char token is the only credential; without a limit
// an attacker could brute-force the token space at full request rate.
func RateLimitedReview(next http.HandlerFunc) http.HandlerFunc {
	return withRateLimit("review", next)
}

// RateLimitedOAuthStart caps OAuth-init requests. Without this, an
// attacker can abuse the start endpoint to burn through OAuthState
// rows / spam the Postgres write path / hit the upstream provider's
// rate limits with our IP.
func RateLimitedOAuthStart(next http.HandlerFunc) http.HandlerFunc {
	return withRateLimit("oauth", next)
}

// itoaShort avoids strconv.Itoa to keep imports small. Inputs are
// always small positive seconds.
func itoaShort(n int) string {
	if n == 0 {
		return "0"
	}
	digits := make([]byte, 0, 4)
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
