package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"kuso/pkg/kusoApi"
)

// recordAPI points api at a server that answers {} and records each
// request's method, path and query.
func recordAPI(t *testing.T) *[]string {
	t.Helper()
	var mu sync.Mutex
	seen := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	old := api
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")
	t.Cleanup(func() { api = old; srv.Close() })
	return &seen
}

func TestProjectAsArgument(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"needs", "shop"}, "GET /api/needs?project=shop"},
		{[]string{"audit", "shop"}, "GET /api/audit?limit=30&project=shop"},
		{[]string{"audit", "shop", "web"}, "GET /api/audit/app/shop/production/web?limit=30"},
		{[]string{"audit", "--app", "shop/web"}, "GET /api/audit/app/shop/production/web?limit=30"},
		{[]string{"deploy", "image", "shop", "web", "--tag", "v1"}, "PUT /api/projects/shop/services/web/envs/production/image"},
		{[]string{"request", "approve", "cr1", "--yes"}, "POST /api/change-requests/cr1/approve"},
		{[]string{"build", "logs", "shop", "web", "b1", "--lines", "5"}, "GET /api/projects/shop/services/web/logs?env=build%3Ab1&lines=5"},
		{[]string{"cron", "run", "shop", "web", "nightly", "-f"}, "POST /api/projects/shop/services/web/crons/nightly/run"},
	}
	for _, c := range cases {
		seen := recordAPI(t)
		_, _ = runRoot(t, c.args...)
		if len(*seen) == 0 || !strings.HasPrefix((*seen)[0], c.want) {
			t.Errorf("kuso %s: requests %v, want %s", strings.Join(c.args, " "), *seen, c.want)
		}
	}
}

// env set takes KEY=VALUE, secret set KEY VALUE; the mix-up must not echo
// the value or reach the server.
func TestSecretSetRefusesKeyEqualsValue(t *testing.T) {
	seen := recordAPI(t)
	_, err := runRoot(t, "secret", "set", "shop", "api", "STRIPE_KEY=sk_live_1")
	if err == nil || !strings.Contains(err.Error(), "kuso secret set shop api STRIPE_KEY -") || strings.Contains(err.Error(), "sk_live_1") || len(*seen) != 0 {
		t.Errorf("err %v, requests %v", err, *seen)
	}
}

// `kuso run status p r` used to start a run in a project called "status".
func TestSubcommandWordIsNotAProject(t *testing.T) {
	for _, args := range [][]string{
		{"run", "status", "p", "r1"},
		{"run", "logs", "p", "web", "--", "true"},
		{"run", "cancle", "p", "r1"},
		{"needs", "dismis"},
		{"audit", "verfy"},
	} {
		seen := recordAPI(t)
		_, err := runRoot(t, args...)
		if err == nil || !strings.Contains(err.Error(), "unknown command") || len(*seen) != 0 {
			t.Errorf("kuso %s: err %v, requests %v; want an unknown-command refusal and no request", strings.Join(args, " "), err, *seen)
		}
	}
	seen := recordAPI(t)
	_, _ = runRoot(t, "run", "shop", "web", "--", "true")
	if len(*seen) == 0 {
		t.Error("kuso run shop web -- true sent no request")
	}
}
