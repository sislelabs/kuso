package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// The web dialog says an app can be claimed by its first visitor or ships
// with a known login; the CLI deployed it to a public hostname in silence.
func TestMarketplaceDeployWarnsAboutLogins(t *testing.T) {
	for name, c := range map[string]struct{ manifest, want string }{
		"first visitor": {`{"firstRunSetup":true}`, "first visitor creates the admin account"},
		"default login": {`{"defaultCredentials":"admin/umami"}`, "default login admin/umami"},
		"neither":       {`{}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/marketplace/app" {
					_, _ = io.WriteString(w, c.manifest)
					return
				}
				_, _ = io.WriteString(w, `{"yaml":"project: app\n"}`)
			}))
			defer srv.Close()
			prev := api
			t.Cleanup(func() { api = prev })
			api = new(kusoApi.KusoClient)
			api.Init(srv.URL, "")
			_, stderr, err := grabOutput(func() error {
				_, err := runRoot(t, "marketplace", "deploy", "app")
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" && strings.Contains(stderr, "warning") || !strings.Contains(stderr, c.want) {
				t.Errorf("stderr %q, want %q", stderr, c.want)
			}
		})
	}
}

func TestMarketplaceDeployNamesTheMissingAnswerFlag(t *testing.T) {
	scriptedServer(t, []scriptedResp{{400, `{"error":"marketplace: render: missing required answer \"host\""}`}})
	if _, err := runRoot(t, "marketplace", "deploy", "n8n"); err == nil || !strings.Contains(err.Error(), "--set key=value") {
		t.Errorf("err = %v", err)
	}
}
