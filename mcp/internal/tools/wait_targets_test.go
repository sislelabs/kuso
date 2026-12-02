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
	} {
		t.Run(name, func(t *testing.T) {
			n := 0
			sess, _ := fullSession(t, true, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, c.answers[min(n, len(c.answers)-1)])
				n++
			})
			c.args["project"] = "shop"
			text, isErr, err := callText(t, sess, "wait", c.args)
			if err != nil || isErr || !strings.Contains(text, c.want) {
				t.Errorf("%v %v %s", err, isErr, text)
			}
		})
	}
}
