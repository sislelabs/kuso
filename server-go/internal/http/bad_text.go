package http

import (
	"net/http"
	"strings"
	"unicode/utf8"

	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/httperr"
)

// refuseBadText answers 400 for a path or query value with a NUL byte or
// broken UTF-8. Nothing kuso stores can hold either, so Postgres refused them
// deep inside a handler and the caller saw a 500. An addon console's requests
// are passed on as they are.
func refuseBadText(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") && !httphandlers.IsConsolePath(r.URL.Path) && !validText(r) {
			httperr.Write(w, http.StatusBadRequest, "the address contains a NUL or a character that is not valid UTF-8")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func validText(r *http.Request) bool {
	ok := func(s string) bool { return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0 }
	if !ok(r.URL.Path) {
		return false
	}
	if !strings.Contains(r.URL.RawQuery, "%") {
		return ok(r.URL.RawQuery)
	}
	for k, vs := range r.URL.Query() {
		if !ok(k) {
			return false
		}
		for _, v := range vs {
			if !ok(v) {
				return false
			}
		}
	}
	return true
}
