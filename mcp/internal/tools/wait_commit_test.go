package tools

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// wait commit= is `kuso build wait --commit` for an MCP agent after git
// push: the commit's build, then its rollout, and a clear end when no
// build of it ever shows up.
func TestWaitCommit(t *testing.T) {
	fastWait(t)
	const sha = "1a2b3c4d5e6f7a8b9c0d1a2b3c4d5e6f7a8b9c0d"
	crash := `[{"metadata":{"name":"shop-api-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"shop-api","kind":"production"},"status":{"state":"rollout_failing","stateDetail":"exit code 1","rollout":{"kind":"crash"}}},` +
		`{"metadata":{"name":"shop-api-staging","labels":{"kuso.sislelabs.com/env":"staging"}},"spec":{"service":"shop-api","kind":"custom"},"status":{"state":"running"}}]`
	other := `{"id":"old","status":"succeeded","liveEnvs":["production"],"commitSha":"ffffffffffffffffffffffffffffffffffffffff"}`
	for name, c := range map[string]struct {
		args   map[string]any
		builds string
		appear time.Duration
		want   string
		errors bool
	}{
		"then its rollout":            {map[string]any{"commit": sha[:7]}, `{"id":"b2","status":"succeeded","liveEnvs":["production"],"commitSha":"` + sha + `"},` + other, time.Hour, "FAILED: shop/api (production)", false},
		"a newer staging build of it": {map[string]any{"commit": sha[:7]}, `{"id":"stg","status":"succeeded","liveEnvs":["staging"],"commitSha":"` + sha + `"},{"id":"b2","status":"succeeded","liveEnvs":["production"],"commitSha":"` + sha + `"},` + other, time.Hour, "FAILED: shop/api (production)", false},
		"built for staging only":      {map[string]any{"commit": sha[:7], "skipCheck": true}, `{"id":"stg","status":"succeeded","liveEnvs":["staging"],"commitSha":"` + sha + `"},` + other, time.Hour, "(staging)", false},
		"its build fails":             {map[string]any{"commit": strings.ToUpper(sha)}, `{"id":"b2","status":"failed","errorMessage":"tsc broke","commitSha":"` + sha + `"},` + other, time.Hour, "tsc broke", false},
		"not there yet":               {map[string]any{"commit": sha[:8], "timeoutSeconds": 1}, other, time.Hour, "STILL WAITING: no build of 1a2b3c4d yet", false},
		"never appears":               {map[string]any{"commit": sha[:9]}, other, 0, "FAILED: no build of 1a2b3c4d5", false},
		"not a sha":                   {map[string]any{"commit": "main"}, other, time.Hour, "at least 7 hex", true},
		"with a build":                {map[string]any{"commit": sha, "build": "b2"}, other, time.Hour, "goes without build", true},
	} {
		t.Run(name, func(t *testing.T) {
			appear := commitAppear
			commitAppear = c.appear
			t.Cleanup(func() { commitAppear = appear })
			sess, _ := fullSession(t, true, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/builds"):
					_, _ = io.WriteString(w, "["+c.builds+"]")
				case strings.HasSuffix(r.URL.Path, "/services"):
					_, _ = io.WriteString(w, "[]")
				default:
					_, _ = io.WriteString(w, crash)
				}
			})
			args := map[string]any{"project": "shop", "service": "api"}
			for k, v := range c.args {
				args[k] = v
			}
			text, isErr, err := callText(t, sess, "wait", args)
			if err != nil || isErr != (c.errors || strings.HasPrefix(text, "FAILED")) || !strings.Contains(text, c.want) {
				t.Errorf("err=%v isErr=%v\n%s\nwant %q", err, isErr, text, c.want)
			}
		})
	}
}
