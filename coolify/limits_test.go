package coolify

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// stub serves lists for n apps and detail for everything below them.
func stub(t *testing.T, n int, detail func(path string) string) (*Client, *atomic.Int64) {
	t.Helper()
	var details atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := strings.TrimPrefix(r.URL.Path, "/api/v1"); p {
		case "/projects", "/services", "/databases":
			_, _ = w.Write([]byte("[]"))
		case "/version":
		case "/applications":
			var apps []string
			for i := range n {
				apps = append(apps, fmt.Sprintf(`{"uuid":"a%d","build_pack":"nixpacks","git_repository":"acme/web","ports_exposes":"3000"}`, i))
			}
			_, _ = w.Write([]byte("[" + strings.Join(apps, ",") + "]"))
		default:
			details.Add(1)
			_, _ = w.Write([]byte(detail(p)))
		}
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, "t"), &details
}

func dropped(t *testing.T, c *Client) []string {
	t.Helper()
	inv, err := Snapshot(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range inv.Items {
		out = append(out, strings.Join(PlanService(it.App).Dropped, "\n"))
	}
	return out
}

func TestSnapshot_LimitsWhatOneAppHolds(t *testing.T) {
	c, _ := stub(t, 1, func(p string) string {
		if strings.HasSuffix(p, "/storages") {
			return `{"persistent_storages":[` + strings.Repeat(`{"name":"v","mount_path":"/a"},`, maxPerApp+4) + `{"name":"v","mount_path":"/a"}]}`
		}
		return `[` + strings.Repeat(`{"name":"t"},`, maxPerApp) + `{"name":"last","command":"` + strings.Repeat("y", 5000) + `"}]`
	})
	got := dropped(t, c)[0]
	if n := strings.Count(got, "volume v at /a"); n != maxPerApp {
		t.Errorf("%d volumes reported, want %d", n, maxPerApp)
	}
	if !strings.Contains(got, "5 more volumes") || !strings.Contains(got, "1 more scheduled task ") {
		t.Errorf("the report doesn't say what was left out:\n%s", got[len(got)-300:])
	}
}

func TestSnapshot_LimitsTheDetailsOfAllApps(t *testing.T) {
	const apps = 120
	body := `{"note":"` + strings.Repeat("x", maxDetailBytes-100) + `"}`
	c, requests := stub(t, apps, func(p string) string {
		if strings.HasSuffix(p, "/storages") {
			return body
		}
		return "[]"
	})
	skipped := 0
	for _, d := range dropped(t, c) {
		if strings.Contains(d, "could not be read") {
			skipped++
		}
	}
	most := int64(2 * (maxDetailTotal/maxDetailBytes + detailWorkers + 1))
	if skipped == 0 || requests.Load() > most {
		t.Errorf("%d apps reported as not read after %d requests, want some and at most %d", skipped, requests.Load(), most)
	}
}

func TestSnapshot_RefusesAnEndlessList(t *testing.T) {
	c, _ := stub(t, maxListItems+1, func(string) string { return "[]" })
	if _, err := Snapshot(context.Background(), c); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("err = %v", err)
	}
}

// Only the answer about one project may carry environments.
func TestListProjects_IgnoresNestedEnvironments(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"uuid":"p1","name":"shop","environments":[{"id":1},{"id":2}]}]`))
	}))
	defer srv.Close()
	got, err := New(srv.URL, "t").ListProjects(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "shop" || got[0].Environments != nil {
		t.Errorf("projects = %+v", got)
	}
}

func TestSnapshot_AnOversizedDetailAnswerIsNotKept(t *testing.T) {
	c, _ := stub(t, 1, func(p string) string {
		if strings.HasSuffix(p, "/storages") {
			return `{"persistent_storages":[{"name":"` + strings.Repeat("x", maxDetailBytes) + `","mount_path":"/a"}]}`
		}
		return "[]"
	})
	got := dropped(t, c)[0]
	if !strings.Contains(got, "persistent storage could not be read") || len(got) > 1000 {
		t.Errorf("%d bytes: %.300s", len(got), got)
	}
}
