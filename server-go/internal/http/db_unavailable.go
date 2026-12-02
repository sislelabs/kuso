package http

import (
	"net/http"
	"strings"

	"kuso/server/internal/httperr"
	"kuso/server/internal/serverstate"
)

// dbUnavailableMW turns a server error on /api into the envelope
// {"error":"control-plane database unavailable","code":"db_unavailable"}
// while this replica's database check is failing. Handlers keep their own
// error paths: the ones that need the database fail, and this says why;
// the ones served from the informer cache never see the outage.
func dbUnavailableMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") || isStreamingPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if serverstate.DBUnavailable() {
			w.Header().Set(dbStateHeader, "unavailable")
		}
		next.ServeHTTP(&dbOutageWriter{ResponseWriter: w}, r)
	})
}

// dbStateHeader is set on every /api answer while the database is down, so
// the web can show its banner from any response, a cached read included.
const dbStateHeader = "X-Kuso-Db"

type dbOutageWriter struct {
	http.ResponseWriter
	wrote, replaced bool
}

func (w *dbOutageWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	if code >= 500 && code != http.StatusServiceUnavailable && serverstate.DBUnavailable() {
		w.replaced = true
		w.Header().Del("Content-Length")
		httperr.WriteDBUnavailable(w.ResponseWriter)
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *dbOutageWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.replaced {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func (w *dbOutageWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *dbOutageWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok && !w.replaced {
		f.Flush()
	}
}
