package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// A cron added with --env staging belongs to web-staging. Running it as
// web's answers 404; the error names where it is.
func TestCronRunNamesTheEnvironmentThatHasIt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/projects/p/crons" {
			_, _ = io.WriteString(w, `[{"metadata":{"name":"p-web-staging-tick"},"spec":{"service":"p-web-staging"}},{"metadata":{"name":"p-api-tick"},"spec":{"service":"p-api"}}]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"cron p-web-tick not found","code":"not_found"}`)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })

	_, err := runParity(t, "cron", "run", "p", "web", "tick")
	if err == nil || !strings.Contains(err.Error(), "runs in web-staging: kuso cron run p web-staging tick") || strings.Contains(err.Error(), "api") {
		t.Fatalf("err = %v", err)
	}
	if _, err := fetchCronRuns("p", "web", "nightly"); err == nil || strings.Contains(err.Error(), "runs in") {
		t.Fatalf("a cron no environment has: %v", err)
	}
}
