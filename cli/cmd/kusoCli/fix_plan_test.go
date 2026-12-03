package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// C7-3: the run sends back the planId of the dry run it confirmed.
func TestFixSendsThePlanIDItShowed(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		_, _ = w.Write([]byte(`{"title":"Roll back","plan":"Roll web back from build b2 to build b1.","planId":"p1"}`))
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil; fixYes = false })

	captureStdout(t, func() {
		if _, err := runRoot(t, "fix", "rollback", "shop", "web", "--yes"); err != nil {
			t.Fatal(err)
		}
	})
	if len(bodies) != 2 || strings.Contains(bodies[0], "planId") || !strings.Contains(bodies[1], `"planId":"p1"`) {
		t.Errorf("sent %q, want a dry run then a run with planId p1", bodies)
	}
}
