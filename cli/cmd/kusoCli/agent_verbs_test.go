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

// M3: domains add --wait blocks until the certificate is issued, and stops
// at once on a cause waiting can't fix.
// M4: --dry-run asks the server for a preview and writes nothing.
func TestDryRunsOnlyPreview(t *testing.T) {
	t.Cleanup(func() { envSetDryRun, envUnsetDryRun, serviceSetDryRun, addonUpdateDryRun = false, false, false, false })
	preview := `{"dryRun":true,"env":[{"name":"A","action":"add"}],"patch":{"before":{"port":8080},"after":{"port":9090}},"rollsOut":true}`
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"env", "set", "shop", "web", "A=1", "B=2", "--dry-run"}, `POST /api/projects/shop/services/web/changes?dryRun=true {"envSet":[{"name":"A","value":"1"},{"name":"B","value":"2"}]}`},
		{[]string{"env", "unset", "shop", "web", "A", "--dry-run"}, `POST /api/projects/shop/services/web/changes?dryRun=true {"envUnset":["A"]}`},
		{[]string{"service", "set", "shop", "web", "--port", "9090", "--dry-run"}, `POST /api/projects/shop/services/web/changes?dryRun=true {"patch":{"port":9090}}`},
		{[]string{"service", "apply-changes", "shop", "web", "--unset", "A", "--dry-run"}, `POST /api/projects/shop/services/web/changes?dryRun=true {"envUnset":["A"]}`},
		{[]string{"project", "addon", "update", "shop", "db", "--size", "medium", "--dry-run"}, `PATCH /api/projects/shop/addons/db?dryRun=true {"size":"medium"}`},
	} {
		reqs := routedServer(t, map[string]string{
			"POST /api/projects/shop/services/web/changes": preview,
			"PATCH /api/projects/shop/addons/db":           `{"dryRun":true,"changes":[{"field":"size","from":"small","to":"medium"}],"restarts":true}`,
			"GET /api/projects/shop/services/web":          `{"metadata":{"name":"shop-web"},"spec":{"port":8080}}`,
		})
		out, err := grabStdout(func() error { _, err := runRoot(t, c.args...); return err })
		if err != nil {
			t.Errorf("%v: %v", c.args, err)
			continue
		}
		if !hasRequest(reqs(), c.want) || !strings.Contains(out, "dry run") {
			t.Errorf("%v: requests %v\n%s", c.args, reqs(), out)
		}
		for _, r := range reqs() {
			if !strings.HasPrefix(r, "GET") && !strings.Contains(r, "dryRun=true") {
				t.Errorf("%v wrote: %s", c.args, r)
			}
		}
	}
}

// addon add leaves the size to the server's per-kind default unless --size
// names one.
func TestAddonAddSizeDefaultIsTheServers(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"project", "addon", "add", "shop", "db", "--kind", "postgres"}, `POST /api/projects/shop/addons {"name":"db","kind":"postgres"}`},
		{[]string{"project", "addon", "add", "shop", "db", "--kind", "postgres", "--size", "small"}, `POST /api/projects/shop/addons {"name":"db","kind":"postgres","size":"small"}`},
	} {
		reqs := routedServer(t, map[string]string{"POST /api/projects/shop/addons": `{"metadata":{"name":"shop-db"}}`})
		if _, err := grabStdout(func() error { _, err := runRoot(t, c.args...); return err }); err != nil {
			t.Errorf("%v: %v", c.args, err)
			continue
		}
		if !hasRequest(reqs(), c.want) {
			t.Errorf("%v: requests %v, want %s", c.args, reqs(), c.want)
		}
	}
}

func TestDomainsAddWait(t *testing.T) {
	fakeClock(t)
	t.Cleanup(func() { domainsAddWait = false })
	status := func(tls, cause string) string {
		return `{"domains":[{"host":"shop.example.com","dns":{"status":"ok"},"tls":{"status":"` + tls + `","cause":"` + cause + `"}}]}`
	}
	calls := scriptedServer(t, []scriptedResp{{201, `{}`}, {200, `{}`}, {200, status("issuing", "")}, {200, status("issuing", "")}, {200, status("ready", "")}})
	if _, err := runRoot(t, "domains", "add", "shop", "web", "shop.example.com", "--wait"); err != nil {
		t.Fatal(err)
	}
	if *calls != 5 {
		t.Errorf("%d requests: the wait didn't poll until ready", *calls)
	}
	scriptedServer(t, []scriptedResp{{201, `{}`}, {200, `{}`}, {200, status("failed", "caa")}})
	_, err := runRoot(t, "domains", "add", "shop", "web", "shop.example.com", "--wait")
	if err == nil || errorCode(err) != "domain_blocked" || !strings.Contains(err.Error(), "CAA") {
		t.Errorf("CAA: %v", err)
	}
}

// M3: addon update --wait doesn't take the old pods' "live" for the result.
func TestAddonUpdateWaitSettles(t *testing.T) {
	fakeClock(t)
	t.Cleanup(func() { addonWait = false })
	live := `[{"metadata":{"name":"shop-db"},"status":{"state":"live"}}]`
	calls := scriptedServer(t, []scriptedResp{{200, `{}`}, {200, live}})
	if _, err := runRoot(t, "project", "addon", "update", "shop", "db", "--size", "medium", "--wait"); err != nil {
		t.Fatal(err)
	}
	if polls := *calls - 1; polls < 6 {
		t.Errorf("only %d polls: the wait ended before the restart could begin", polls)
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
