package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// The server answers these removes with success whether or not the thing
// is there.
func TestRemovingWhatIsNotThereFails(t *testing.T) {
	bodies := map[string]string{
		"/api/projects/shop/services": `[{"metadata":{"name":"shop-web"}},{"metadata":{"name":"shop-api"}}]`,
		"/api/projects/shop/envs": `[
			{"metadata":{"name":"shop-web-staging-production","labels":{"kuso.sislelabs.com/env":"staging"},"annotations":{"kuso.sislelabs.com/env-group-source-service":"shop-web"}},
			 "spec":{"service":"shop-web-staging","additionalHosts":["a.example.com"],"wildcardDomains":[{"host":"*.w.example.com"}]}},
			{"metadata":{"name":"shop-web-solo","labels":{"kuso.sislelabs.com/env":"solo"}},"spec":{"service":"shop-web","additionalHosts":["s.example.com"]}}]`,
		"/api/groups/g1/members": `{"data":[{"id":"u-1","username":"ana"}]}`,
		"/api/users":             `[{"id":"u-1","username":"ana"},{"id":"u-2","username":"bob"}]`,
		"/api/projects/shop/services/web/errors/gone": `{"fingerprint":"gone","buckets":[],"occurrences":[]}`,
		"/api/projects/shop/services/web/errors/f1":   `{"fingerprint":"f1","buckets":[],"occurrences":[{"rawLine":"x"}]}`,
		"/api/instance-secrets":                       `{"keys":["TOKEN"]}`,
		"/api/instance-addons":                        `{"addons":[{"name":"pg"}]}`,
		"/api/projects/shop/notifications/mute":       `{"muted":false}`,
		"/api/projects/loud/notifications/mute":       `{"muted":true}`,
		"/api/projects/shop/staged":                   `{"changes":[{"service":"web","mine":true},{"service":"api","mine":false}]}`,
	}
	removed := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			removed++
			w.WriteHeader(http.StatusNoContent)
			return
		}
		body, ok := bodies[r.URL.Path]
		if !ok {
			t.Errorf("unexpected GET %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })

	for _, tc := range []struct{ missing, there string }{
		{"environment domain rm shop web staging no.example.com --yes", "environment domain rm shop web staging A.example.com --yes"},
		{"domains remove shop web no.example.com --env staging --yes", "domains remove shop web *.w.example.com --env staging --yes"},
		{"domains remove shop web a.example.com --env solo --yes", "domains remove shop web s.example.com --env solo --yes"},
		{"domains remove shop web a.example.com --env nope --yes", "environment domain rm shop web-staging staging a.example.com --yes"},
		{"group member rm g1 bob --yes", "group member rm g1 ana --yes"},
		{"service errors resolve shop web gone", "service errors resolve shop web f1"},
		{"instance-secret unset NOPE --yes", "instance-secret unset TOKEN --yes"},
		{"instance-addon unregister nope --yes", "instance-addon unregister pg --yes"},
		{"project unmute shop", "project unmute loud"},
		{"staged discard shop api", "staged discard shop web"},
	} {
		removed = 0
		out := captureStdout(t, func() {
			if _, err := runRoot(t, strings.Fields(tc.missing)...); err == nil {
				t.Errorf("%s: no error", tc.missing)
			}
		})
		if removed != 0 || out != "" {
			t.Errorf("%s: %d writes, printed %q", tc.missing, removed, out)
		}
		captureStdout(t, func() {
			if _, err := runRoot(t, strings.Fields(tc.there)...); err != nil || removed != 1 {
				t.Errorf("%s: err %v, %d writes", tc.there, err, removed)
			}
		})
	}
}
