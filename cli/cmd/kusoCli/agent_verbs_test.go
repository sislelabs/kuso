package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"kuso/pkg/kusoApi"
)

// routedServer answers "METHOD /path" (query ignored) from routes, 404
// otherwise, and records each request as "METHOD /path?query body".
func routedServer(t *testing.T, routes map[string]string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(b)))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		body, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"not found","code":"not_found"}`)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })
	return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), seen...) }
}

func hasRequest(reqs []string, prefix string) bool {
	for _, r := range reqs {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}
	return false
}

// L3: without an id, build cancel stops the build in flight.
func TestBuildCancelDefaultsToTheRunningBuild(t *testing.T) {
	reqs := routedServer(t, map[string]string{
		"GET /api/projects/shop/services/web/builds":            `[{"id":"b3","status":"running"},{"id":"b2","status":"succeeded"}]`,
		"POST /api/projects/shop/services/web/builds/b3/cancel": `{}`,
	})
	if _, err := runRoot(t, "build", "cancel", "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if !hasRequest(reqs(), "POST /api/projects/shop/services/web/builds/b3/cancel") {
		t.Errorf("requests = %v", reqs())
	}
	reqs = routedServer(t, map[string]string{
		"GET /api/projects/shop/services/web/builds": `[{"id":"b2","status":"succeeded"}]`,
	})
	if _, err := runRoot(t, "build", "cancel", "shop", "web"); err == nil || !strings.Contains(err.Error(), "no build") {
		t.Errorf("nothing in flight: %v", err)
	}
	for _, r := range reqs() {
		if strings.HasPrefix(r, "POST") {
			t.Errorf("cancelled with nothing in flight: %s", r)
		}
	}
}
