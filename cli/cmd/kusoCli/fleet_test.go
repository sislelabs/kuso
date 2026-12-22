package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestFleetCommands(t *testing.T) {
	failed := `[]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.String() {
		case "/api/uptime":
			_, _ = io.WriteString(w, `{"enabled":true,"projects":{"shop":[{"service":"web","env":"e","state":"down","url":"u"}],"blog":[]}}`)
		case "/api/domains/status":
			_, _ = io.WriteString(w, `{"checkedAt":"2026-01-01T00:00:00Z","expectedIPs":["203.0.113.10"],"projects":{"shop":[{"service":"web","env":"shop-web-production","domains":[{"host":"shop.example.com","kind":"custom","dns":{"status":"unresolved"},"tls":{"status":"missing"}}]}],"blog":[]}}`)
		case "/api/vulns":
			_, _ = io.WriteString(w, `{"mode":"report","images":[{"ownerKind":"service","project":"shop","service":"web","env":"production","imageRef":"r@d","digest":"d"}]}`)
		case "/api/errors/summary?since=6h":
			_, _ = io.WriteString(w, `{"since":"2026-01-01T00:00:00Z","projects":{"shop":{"web":{"occurrences":7,"groups":2,"lastSeen":"2026-01-01T00:00:00Z"}},"blog":{}},"failed":`+failed+`}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()

	run := func(args ...string) (out string, err error) {
		out = captureStdout(t, func() { _, err = runRoot(t, args...) })
		return out, err
	}
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"uptime", "status"}, []string{"shop", "web", "down"}},
		{[]string{"domains", "status"}, []string{"shop", "shop.example.com", "Waiting for DNS"}},
		{[]string{"vulns", "list"}, []string{"PROJECT", "shop", "service web/production"}},
		{[]string{"service", "errors", "summary", "--since", "6h"}, []string{"shop", "web", "7", "2"}},
	} {
		out, err := run(c.args...)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("%v: output has no %q:\n%s", c.args, w, out)
			}
		}
	}

	failed = `["crm"]`
	if out, err := run("service", "errors", "summary", "--since", "6h"); err == nil || !strings.Contains(err.Error(), "crm") || !strings.Contains(out, "shop") {
		t.Errorf("partial summary: err=%v out=%s, want the counts and an error naming crm", err, out)
	}
}
