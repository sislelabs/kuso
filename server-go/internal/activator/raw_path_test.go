package activator

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The app decides what an odd path means; a sender of webhooks doesn't
// follow a redirect to a tidied one.
func TestHandlerPassesPathsAsSent(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, false)
	f.ready.Store(true)
	for _, p := range []string{"/api//webhook", "//api", "/a/../b", "/img/https://cdn.example.com/x.png", "/a/./b/"} {
		if rec := f.do(http.MethodPost, p, nil); rec.Code != 200 || rec.Body.String() != "page "+p {
			t.Errorf("POST %s: %d %q (Location %q)", p, rec.Code, rec.Body, rec.Header().Get("Location"))
		}
	}
	before := f.upstream.Load()
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodConnect, staleHost+":443", nil),
		{Method: http.MethodGet, RequestURI: "*", Host: staleHost, URL: httptest.NewRequest(http.MethodGet, "*", nil).URL},
	} {
		rec := httptest.NewRecorder()
		f.a.Handler().ServeHTTP(rec, r)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s: %d, want 400", r.Method, r.RequestURI, rec.Code)
		}
	}
	if f.upstream.Load() != before {
		t.Error("a request for no page reached the app")
	}
}
