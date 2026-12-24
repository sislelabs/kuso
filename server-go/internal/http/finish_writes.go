package http

import (
	"context"
	"net/http"
	"regexp"
	"time"

	httphandlers "kuso/server/internal/http/handlers"
)

// writeCeiling bounds a write whose client has gone, on top of the handler's
// own timeout.
const writeCeiling = 30 * time.Minute

// finishWrites detaches a mutating request from its client's connection. Most
// writes are several API calls in a row; a closed tab or a proxy timeout must
// not stop one half-way.
func finishWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !mutates(r) {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), writeCeiling)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// mutates excludes reads sent as POST, where leaving is how a caller cancels,
// proxied addon UIs, whose requests aren't kuso's, and MCP calls: the API
// request a tool makes comes through here itself.
func mutates(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	p := r.URL.Path
	return !isStreamingPath(p) && p != "/mcp" && !readPostRE.MatchString(p) && !httphandlers.IsConsolePath(p)
}

var readPostRE = regexp.MustCompile(`^/api/projects/[^/]+/(?:export|addons/[^/]+/sql/query)$`)
