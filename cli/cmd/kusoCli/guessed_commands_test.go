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

// pathRecorder answers every request with body and records "METHOD path".
func pathRecorder(t *testing.T, body func(path string) string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body(r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	orig := outputFormat
	t.Cleanup(func() { api = nil; outputFormat = orig })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func TestGuessedCommandsRunTheRealOnes(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"projects"}, "GET /api/projects"},
		{[]string{"project", "list"}, "GET /api/projects"},
		{[]string{"builds", "shop", "web"}, "GET /api/projects/shop/services/web/builds"},
		{[]string{"service", "list", "shop"}, "GET /api/projects/shop/services"},
		{[]string{"service", "get", "shop", "web", "-o", "json"}, "GET /api/projects/shop/services"},
		{[]string{"addon", "pods", "shop", "db"}, "GET /api/projects/shop/addons/db/pods"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			seen := pathRecorder(t, func(string) string { return `[{"metadata":{"name":"shop-web"},"spec":{}}]` })
			captureStdout(t, func() { _, _ = runRoot(t, tc.args...) })
			got := seen()
			if len(got) == 0 || got[0] != tc.want {
				t.Fatalf("kuso %s sent %v, want first request %q", strings.Join(tc.args, " "), got, tc.want)
			}
		})
	}
}

func TestServiceGetShowsOneService(t *testing.T) {
	pathRecorder(t, func(p string) string {
		if strings.HasSuffix(p, "/services") {
			return `[{"metadata":{"name":"shop-api"},"spec":{"runtime":"nixpacks"}},{"metadata":{"name":"shop-web"},"spec":{"runtime":"dockerfile"}}]`
		}
		return `[]`
	})
	out := captureStdout(t, func() {
		if _, err := runRoot(t, "service", "get", "shop", "web", "-o", "json"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, `"shop-web"`) || strings.Contains(out, "shop-api") || strings.HasPrefix(strings.TrimSpace(out), "[") {
		t.Fatalf("want the one web object, got %s", out)
	}
	_, err := runRoot(t, "service", "get", "shop", "nope")
	if err == nil || !strings.Contains(err.Error(), "services: api, web") {
		t.Fatalf("unknown service should list the real ones, got %v", err)
	}
}

func TestUsageWithProjectNamesTheCommands(t *testing.T) {
	_, err := runRoot(t, "usage", "shop")
	if err == nil || !strings.Contains(err.Error(), "kuso project metrics shop") || !strings.Contains(err.Error(), "kuso cost shop") {
		t.Fatalf("want the per-project commands, got %v", err)
	}
}

func TestGuessedAliasesStayOutOfTheIndex(t *testing.T) {
	_, _ = runRoot(t, "commands")
	for _, c := range rootCmd.Commands() {
		if (c.Name() == "projects" || c.Name() == "builds" || c.Name() == "addon") && !c.Hidden {
			t.Errorf("kuso %s should be hidden", c.Name())
		}
	}
}
