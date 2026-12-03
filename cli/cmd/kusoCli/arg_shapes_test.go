package kusoCli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestNaturalArgShapesHitTheRightEndpoint(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"db", "columns", "shop", "db", "users"}, "GET /api/projects/shop/addons/db/sql/columns"},
		{[]string{"db", "rows", "shop", "db", "users"}, "GET /api/projects/shop/addons/db/sql/rows"},
		{[]string{"project", "addon", "list", "shop"}, "GET /api/projects/shop/addons"},
		{[]string{"run", "cancel", "shop", "web", "run-abc"}, "POST /api/projects/shop/runs/run-abc/cancel"},
		{[]string{"run", "cancel", "shop", "run-abc"}, "POST /api/projects/shop/runs/run-abc/cancel"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			seen := pathRecorder(t, func(string) string { return `{}` })
			captureStdout(t, func() {
				if _, err := runRoot(t, tc.args...); err != nil && !strings.Contains(err.Error(), "decode") {
					t.Fatalf("kuso %s: %v", strings.Join(tc.args, " "), err)
				}
			})
			if got := seen(); len(got) == 0 || got[0] != tc.want {
				t.Fatalf("sent %v, want %q", got, tc.want)
			}
		})
	}
}

func TestDBTableGivenTwiceDisagreeing(t *testing.T) {
	pathRecorder(t, func(string) string { return `{}` })
	_, err := runRoot(t, "db", "columns", "shop", "db", "users", "--table", "orders")
	if err == nil || !strings.Contains(err.Error(), "table given twice") {
		t.Fatalf("want a conflict error, got %v", err)
	}
	_, err = runRoot(t, "db", "columns", "shop", "db")
	if err == nil || !strings.Contains(err.Error(), "kuso db columns shop db <table>") {
		t.Fatalf("want the exact command, got %v", err)
	}
}

func TestLogsTailAndSearchShortQ(t *testing.T) {
	seen := pathRecorder(t, func(string) string { return `{"lines":[]}` })
	captureStdout(t, func() {
		_, _ = runRoot(t, "logs", "shop", "web", "--tail", "7")
		_, _ = runRoot(t, "logs", "search", "shop", "-q", "boom")
	})
	got := strings.Join(seen(), "\n")
	if !strings.Contains(got, "/api/projects/shop/services/web/logs") {
		t.Fatalf("logs --tail sent %v", got)
	}
	if !strings.Contains(got, "/api/projects/shop/logs/search") {
		t.Fatalf("logs search -q sent %v", got)
	}
}

func TestLogsTailSetsLines(t *testing.T) {
	pathRecorder(t, func(string) string { return `{"lines":[]}` })
	captureStdout(t, func() { _, _ = runRoot(t, "logs", "shop", "web", "--tail", "7") })
	if logsLines != 7 {
		t.Fatalf("--tail 7 left lines at %d", logsLines)
	}
}

func TestEnvListProjectGroupsByService(t *testing.T) {
	pathRecorder(t, func(p string) string {
		switch {
		case p == "/api/projects/shop/services":
			return `[{"metadata":{"name":"shop-web"}},{"metadata":{"name":"shop-api"}}]`
		case strings.HasSuffix(p, "/web/env"):
			return `{"envVars":[{"name":"WEB_KEY","value":"1"}]}`
		case strings.HasSuffix(p, "/api/env"):
			return `{"envVars":[{"name":"API_KEY","value":"2"}]}`
		}
		return `{}`
	})
	out := captureStdout(t, func() {
		if _, err := runRoot(t, "env", "list", "shop", "-o", "json"); err != nil {
			t.Fatal(err)
		}
	})
	var got map[string]struct {
		EnvVars []struct{ Name string } `json:"envVars"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if len(got["web"].EnvVars) != 1 || got["web"].EnvVars[0].Name != "WEB_KEY" || len(got["api"].EnvVars) != 1 || got["api"].EnvVars[0].Name != "API_KEY" {
		t.Fatalf("want each service's vars under its name, got %s", out)
	}
	table := captureStdout(t, func() {
		if _, err := runRoot(t, "env", "list", "shop"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(table, "== api ==") || !strings.Contains(table, "== web ==") || strings.Index(table, "API_KEY") > strings.Index(table, "== web ==") {
		t.Fatalf("want grouped tables, got:\n%s", table)
	}
}

func TestLogsSearchSendsEveryQ(t *testing.T) {
	var raw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw = r.URL.RawQuery
		_, _ = io.WriteString(w, `{"terms":["a"],"lines":[]}`)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")
	t.Cleanup(func() { api = nil })
	captureStdout(t, func() {
		if _, err := runRoot(t, "logs", "search", "shop", "web", "-q", "OOMKilled", "--q", "cron/export"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(raw, "q=OOMKilled") || !strings.Contains(raw, "q=cron%2Fexport") {
		t.Fatalf("query %q lacks a term", raw)
	}
}

// A server that reads only the first q answers without terms; two --q must
// not quietly search one.
func TestLogsSearchOldServerRefusesSeveralQ(t *testing.T) {
	pathRecorder(t, func(string) string { return `{"q":"a","lines":[]}` })
	var err error
	captureStdout(t, func() { _, err = runRoot(t, "logs", "search", "shop", "-q", "aaa", "-q", "bbb") })
	if err == nil || !strings.Contains(err.Error(), "searches only the first --q") {
		t.Fatalf("want a refusal, got %v", err)
	}
}
