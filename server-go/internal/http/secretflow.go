package http

import (
	"context"
	"net/http"
	"strings"

	"kuso/server/internal/db"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/httperr"
	"kuso/server/internal/secretflow"
)

// judgeWrites makes every cluster write of a mutating request one of its
// caller's (secretflow). A refused write answers 403 whatever the handler
// made of the error.
func judgeWrites(d *db.DB, productionAddons func(context.Context, string) (map[string]bool, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c := httphandlers.SecretFlowCaller(d, productionAddons)
			r = r.WithContext(secretflow.WithCaller(r.Context(), c))
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			if strings.Contains(r.URL.Path, "/webui") {
				next.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(&refusalWriter{ResponseWriter: w, caller: c}, r)
		})
	}
}

type refusalWriter struct {
	http.ResponseWriter
	caller          *secretflow.Caller
	wrote, replaced bool
}

func (w *refusalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *refusalWriter) WriteHeader(code int) {
	if w.wrote {
		return
	}
	if code < http.StatusOK {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.wrote = true
	if ref := w.caller.Refused(); ref != nil {
		w.replaced = true
		w.Header().Del("Content-Length")
		w.Header().Set(httphandlers.RefusedMidwayHeader, "1")
		code := httperr.Code(http.StatusForbidden)
		if ref.Production != nil {
			code = httphandlers.ProductionAccessCode
		}
		httperr.WriteExtra(w.ResponseWriter, http.StatusForbidden, ref.Error(), code, nil)
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *refusalWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if w.replaced {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}
