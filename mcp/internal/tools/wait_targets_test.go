package tools

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// M3: an MCP agent waits for a certificate or an addon instead of polling.
func TestWaitForDomainAndAddon(t *testing.T) {
	fastWait(t)
	domain := func(tls, cause string) string {
		return `{"domains":[{"host":"shop.example.com","dns":{"status":"ok"},"tls":{"status":"` + tls + `","cause":"` + cause + `"}}]}`
	}
	addon := func(state string) string {
		return `[{"metadata":{"name":"shop-db"},"status":{"state":"` + state + `","stateDetail":"no node has enough memory"}}]`
	}
	for name, c := range map[string]struct {
		args    map[string]any
		answers []string
		want    string
	}{
		"certificate issued": {map[string]any{"service": "web", "domain": "shop.example.com"}, []string{domain("issuing", ""), domain("ready", "")}, "SERVING: shop.example.com"},
		"blocked by CAA":     {map[string]any{"service": "web", "domain": "shop.example.com"}, []string{domain("failed", "caa")}, "FAILED"},
		"still issuing":      {map[string]any{"service": "web", "domain": "shop.example.com", "timeoutSeconds": 1}, []string{domain("issuing", "")}, "STILL WAITING: shop.example.com: dns=ok tls=issuing"},
		"addon up":           {map[string]any{"addon": "db"}, []string{addon("provisioning"), addon("live")}, "SERVING: addon db is up"},
		"addon stuck":        {map[string]any{"addon": "db"}, []string{addon("stuck")}, "no node has enough memory"},
		"backup done":        {map[string]any{"addon": "db", "job": "shop-db-backup-1"}, []string{`{"name":"shop-db-backup-1","phase":"Running"}`, `{"name":"shop-db-backup-1","phase":"Succeeded"}`}, "SUCCEEDED: job shop-db-backup-1"},
		"restore failed":     {map[string]any{"addon": "db", "job": "shop-db-restore-1"}, []string{`{"name":"shop-db-restore-1","phase":"Failed","message":"pg_restore: role missing"}`}, "pg_restore: role missing"},
		"cron run done": {map[string]any{"service": "api", "cron": "nightly", "job": "j1"},
			[]string{`{"runs":[{"name":"j1","phase":"Running"}]}`, `{"runs":[{"name":"j0","phase":"Succeeded"},{"name":"j1","phase":"Succeeded","exitCode":0}]}`}, "SUCCEEDED: run j1 of cron nightly, exit code 0"},
		"cron run failed": {map[string]any{"service": "api", "cron": "nightly", "job": "j1"},
			[]string{`{"runs":[{"name":"j1","phase":"Failed","exitCode":3,"message":"boom"}]}`}, "FAILED: run j1 of cron nightly, exit code 3"},
	} {
		t.Run(name, func(t *testing.T) {
			n := 0
			sess, _ := fullSession(t, true, func(w http.ResponseWriter, r *http.Request) {
				if c.args["cron"] != nil && r.URL.Path != "/api/projects/shop/services/api/crons/nightly/runs" {
					http.Error(w, `{"error":"wrong path `+r.URL.Path+`"}`, http.StatusNotFound)
					return
				}
				_, _ = io.WriteString(w, c.answers[min(n, len(c.answers)-1)])
				n++
			})
			c.args["project"] = "shop"
			text, isErr, err := callText(t, sess, "wait", c.args)
			if err != nil || isErr != strings.HasPrefix(text, "FAILED") || !strings.Contains(text, c.want) {
				t.Errorf("%v %v %s", err, isErr, text)
			}
		})
	}
}
