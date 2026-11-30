package http

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A full limiter must not fail the kubelet's probes: that takes a busy
// but healthy replica out of the Service.
func TestInFlightLimitExemptsProbes(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	h := inFlightLimit(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/slow" {
			close(entered)
			<-release
		}
	}))
	get := func(path string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code
	}
	done := make(chan struct{})
	go func() { get("/api/slow"); close(done) }()
	<-entered
	for path, want := range map[string]int{"/healthz": 200, "/readyz": 200, "/api/projects": 503} {
		if got := get(path); got != want {
			t.Errorf("%s while full: %d, want %d", path, got, want)
		}
	}
	close(release)
	<-done
}
