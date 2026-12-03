package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// SEC7-1: show prints the query and body the approval replays.
func TestChangeRequestShowPrintsRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"changeRequest":{"id":"c1","project":"shop","method":"DELETE","path":"/api/projects/shop/addons/db","query":"confirm=db","body":"{\"x\":1}","status":"pending","createdAt":"2026-12-01T00:00:00Z"}}`))
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })

	out := captureStdout(t, func() {
		if _, err := runRoot(t, "request", "show", "c1"); err != nil {
			t.Fatal(err)
		}
	})
	for _, want := range []string{"DELETE /api/projects/shop/addons/db?confirm=db", `{"x":1}`} {
		if !strings.Contains(out, want) {
			t.Errorf("show output lacks %q:\n%s", want, out)
		}
	}
}
