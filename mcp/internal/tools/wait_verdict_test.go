package tools

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestWaitGivesTheDeployCheck(t *testing.T) {
	fastWait(t)
	since := time.Now().UTC().Add(-10 * time.Second).Truncate(time.Second).Format(time.RFC3339)
	envs := `[{"metadata":{"name":"shop-api-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"shop-api","kind":"production"},"status":{"state":"running","rolloutCompletedAt":"` + since + `"}}]`
	row := func(state, extra string) string {
		return `{"environment":"production","servingSince":"` + since + `","windowEndsAt":"2026-12-01T12:02:00Z","state":"` + state + `"` + extra + `}`
	}
	for name, c := range map[string]struct {
		checks []string
		args   map[string]any
		want   string
	}{
		"healthy":        {checks: []string{"[]", "[" + row("watching", "") + "]", "[" + row("healthy", `,"summary":"no new errors or restarts"`) + "]"}, want: "HEALTHY: shop/api (production): no new errors or restarts"},
		"too quiet":      {checks: []string{"[" + row("inconclusive", `,"summary":"only 2 requests"`) + "]"}, want: "SERVING, NOT VERIFIED: shop/api (production): only 2 requests"},
		"regressed":      {checks: []string{"[" + row("regressed", `,"summary":"9 new errors","build":"b2","previousBuild":"b1","image":"r:2","previousImage":"r:1","evidence":[{"kind":"new_errors","regressed":true,"summary":"9 new errors"}]`) + "]"}, want: "rollback project=shop service=api env=production build=b1 confirm=true"},
		"guard reverted": {checks: []string{"[" + row("regressed", `,"summary":"restarts","guard":"reverted","guardDetail":"went back to build b1"`) + "]"}, want: "The guard went back to build b1."},
		"still checking": {checks: []string{"[" + row("watching", "") + "]"}, args: map[string]any{"timeoutSeconds": 1}, want: "SERVING: shop/api (production); production serves the change; the deploy check watches it until 12:02:00 UTC"},
		"skipped":        {checks: []string{"[" + row("watching", "") + "]"}, args: map[string]any{"skipCheck": true}, want: "SERVING: shop/api (production)"},
		"older server":   {checks: []string{"404"}, want: "SERVING: shop/api (production)"},
	} {
		t.Run(name, func(t *testing.T) {
			n := 0
			sess, _ := fullSession(t, true, func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/deploy-checks") {
					_, _ = io.WriteString(w, envs)
					return
				}
				body := c.checks[min(n, len(c.checks)-1)]
				n++
				if body == "404" {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"error":"not found"}`)
					return
				}
				_, _ = io.WriteString(w, body)
			})
			args := map[string]any{"project": "shop", "service": "api"}
			for k, v := range c.args {
				args[k] = v
			}
			text, isErr, err := callText(t, sess, "wait", args)
			if err != nil || isErr != strings.HasPrefix(text, "REGRESSED") || !strings.Contains(text, c.want) {
				t.Errorf("err=%v isErr=%v\n%s\nwant %q", err, isErr, text, c.want)
			}
		})
	}
}
