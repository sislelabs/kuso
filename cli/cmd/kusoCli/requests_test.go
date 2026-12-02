package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

func TestRequestsCommandQuery(t *testing.T) {
	var got []string
	var q url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/projects/shop/services" {
			_, _ = w.Write([]byte(`[]`)) // the env copy lookup
			return
		}
		got = append(got, r.URL.Path)
		q = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"requests":[],"collection":{"enabled":false,"reason":"access-log-off"}}`))
	}))
	defer srv.Close()
	prevAPI, prev := api, requestsFlags
	defer func() { api, requestsFlags = prevAPI, prev }()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "tok")
	f := &requestsFlags
	f.status, f.method, f.path, f.env, f.since, f.output = "5xx,404", "POST", "/a b&c", "staging", "1h", "table"
	f.min, f.max, f.limit, f.before = 500*time.Millisecond, 2*time.Second, 10, 42
	if err := requestsCmd.RunE(requestsCmd, []string{"shop", "api"}); err != nil {
		t.Fatal(err)
	}
	if err := requestsCmd.RunE(requestsCmd, []string{"shop"}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != "/api/projects/shop/services/api/requests /api/projects/shop/requests" {
		t.Errorf("paths %v", got)
	}
	for k, want := range map[string]string{"status": "5xx,404", "method": "POST", "path": "/a b&c", "env": "staging", "minMs": "500", "maxMs": "2000", "limit": "10", "beforeId": "42"} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	if since, err := time.Parse(time.RFC3339, q.Get("since")); err != nil || time.Since(since) < 59*time.Minute {
		t.Errorf("since = %q", q.Get("since"))
	}
	f.output = "yaml"
	if err := requestsCmd.RunE(requestsCmd, []string{"shop"}); err == nil {
		t.Error("unknown output format accepted")
	}
}

func TestRequestRowLine(t *testing.T) {
	r := requestRow{Ts: time.Unix(0, 0), Service: "shop-api", Env: "staging", Host: "h.io", Method: "GET", Path: "/x", Status: 502, DurationMs: 1500, Sampled: true}
	if got := r.line(true); got != "1970-01-01T00:00:00Z  502     1.5s  GET    h.io/x  [shop-api]  env=staging  sampled" {
		t.Errorf("line = %q", got)
	}
}
