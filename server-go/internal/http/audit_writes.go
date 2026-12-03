package http

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
)

// auditWrites gives every change a signed-in caller makes an audit row: one
// whose handler wrote none of its own gets a row naming the route, so a new
// handler can't leave a change out of the trail. Values stay out of it, so
// the query string does too.
func auditWrites(a *audit.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if a == nil || !mutates(r) || personal(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			ctx, logged := audit.MarkRequest(r.Context())
			sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
			next.ServeHTTP(sw, r.WithContext(ctx))
			if sw.code >= http.StatusMultipleChoices || logged() {
				return
			}
			var user, pattern string
			if c, ok := auth.ClaimsFromContext(ctx); ok && c != nil {
				user = c.UserID
			}
			if rc := chi.RouteContext(ctx); rc != nil {
				pattern = rc.RoutePattern()
			}
			if q := oaDryRun[r.Method+" "+pattern]; q != "" && strings.Contains("&"+r.URL.RawQuery+"&", "&"+q+"&") {
				return // a preview changed nothing
			}
			if probes[r.Method+" "+pattern] {
				return
			}
			a.Log(ctx, audit.Entry{
				User:     user,
				Severity: "info",
				Action:   "api " + r.Method + " " + pattern,
				Pipeline: chi.URLParam(r, "project"),
				App:      chi.URLParam(r, "service"),
				Phase:    chi.URLParam(r, "env"),
				Resource: "api",
				Message:  r.Method + " " + r.URL.Path,
			})
		})
	}
}

// probes are POSTs that only look: the Settings tab sends one to find a
// health path just by being opened, which buried real changes in the trail.
var probes = map[string]bool{
	"POST /api/projects/{project}/services/{service}/healthcheck/test": true,
}

// personal: what a caller keeps for themselves (a WebSocket ticket, their
// dashboard preferences, their notification feed) changes nothing of the
// platform's.
func personal(path string) bool {
	return path == "/api/ws/ticket" || strings.HasPrefix(path, "/api/me/") || strings.HasPrefix(path, "/api/notifications/feed")
}

// statusWriter records the status a handler answered with.
type statusWriter struct {
	http.ResponseWriter
	code  int
	wrote bool
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote && code >= http.StatusOK {
		w.code, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
