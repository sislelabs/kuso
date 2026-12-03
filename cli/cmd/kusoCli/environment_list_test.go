package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// An env group's copy is listed as service web in staging, not by its CR
// name p-web-staging-production.
func TestEnvironmentList_CopyShowsServiceAndGroup(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"metadata":{"name":"p-web-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"p-web","kind":"production"}},
			{"metadata":{"name":"p-web-staging-production","labels":{"kuso.sislelabs.com/env":"staging"},"annotations":{"kuso.sislelabs.com/env-group-source-service":"p-web"}},"spec":{"service":"p-web-staging","kind":"production"}}]`))
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })

	for _, args := range [][]string{{"environment", "list", "p"}, {"get", "envs", "p"}} {
		out := captureStdout(t, func() {
			if _, err := runRoot(t, args...); err != nil {
				t.Fatal(err)
			}
		})
		if strings.Contains(out, "web-staging") || !strings.Contains(out, "p-web-production") {
			t.Errorf("%v:\n%s", args, out)
		}
	}
}
