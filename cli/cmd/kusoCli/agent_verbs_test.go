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

// M5: the DR adopt step composes the confirm string itself.
func TestAddonBackupAdopt(t *testing.T) {
	t.Cleanup(func() { backupAdoptYes, backupAdoptEnv = false, "" })
	reqs := routedServer(t, map[string]string{"POST /api/admin/backups/adopt": `{"prefix":"shop/shop-db/","previousUID":"u-old"}`})
	if _, err := runRoot(t, "addon-backup", "adopt", "shop", "db", "--yes"); err != nil {
		t.Fatal(err)
	}
	if want := `POST /api/admin/backups/adopt {"addon":"shop-db","confirm":"shop/shop-db","project":"shop"}`; !hasRequest(reqs(), want) {
		t.Errorf("requests = %v, want %s", reqs(), want)
	}
	if _, err := runRoot(t, "addon-backup", "adopt", "shop", "-", "--env", "shop-web-production", "--yes"); err != nil {
		t.Fatal(err)
	}
	if want := `POST /api/admin/backups/adopt {"confirm":"shop/shop-web-production","environment":"shop-web-production","project":"shop"}`; !hasRequest(reqs(), want) {
		t.Errorf("requests = %v, want %s", reqs(), want)
	}
}

// M6: what runs on a node, before removing it.
func TestNodeConsumers(t *testing.T) {
	routedServer(t, map[string]string{"GET /api/kubernetes/nodes/w2/consumers": `{"consumers":{"cpu":{"consumers":[{"kind":"service","project":"shop","name":"web","pods":2,"value":250}]},"memory":{},"disk":{}},"volumes":[{"kind":"addon","project":"shop","owner":"shop-db","size":"10Gi"}]}`})
	out, err := grabStdout(func() error { _, err := runRoot(t, "node", "consumers", "w2"); return err })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"250m", "web", "shop/shop-db 10Gi"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
