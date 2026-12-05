package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// A 409 "shadowed" names --force, and --force reaches the server.
func TestEnvSet_AddonShadowNamesForce(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(string(b), `"force":true`) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"shop/web takes DATABASE_URL from addon db; a service value of the same name would replace it in the pods. Pass --force (API: \"force\": true) if you mean to override it","code":"shadowed"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()

	_, err := runRoot(t, "env", "set", "shop", "web", "DATABASE_URL=postgres://x")
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v", err)
	}
	if _, err := runRoot(t, "env", "set", "shop", "web", "DATABASE_URL=postgres://x", "--force"); err != nil {
		t.Fatalf("--force: %v (bodies %q)", err, bodies)
	}
}
