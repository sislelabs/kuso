package kusoCli

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWaitVerdicts(t *testing.T) {
	const since = "2026-11-15T11:59:50Z"
	row := func(state, extra string) string {
		return `{"id":1,"service":"web","environment":"production","servingSince":"` + since + `","windowEndsAt":"2026-11-15T12:01:50Z","state":"` + state + `"` + extra + `}`
	}
	other := `{"id":0,"servingSince":"2026-11-15T10:00:00Z","windowEndsAt":"2026-11-15T10:02:00Z","state":"healthy"}`
	for name, c := range map[string]struct {
		script []scriptedResp
		state  string // "" = no error
		out    string
	}{
		"healthy": {script: []scriptedResp{
			{200, "[" + other + "]"},
			{200, "[" + row("watching", "") + "]"},
			{200, "[" + row("healthy", `,"summary":"no new errors or restarts; 300 requests"`) + "]"},
		}, out: "healthy: no new errors or restarts"},
		"quiet app stops once it serves": {script: []scriptedResp{{200, "[" + row("watching", `,"signals":{"expectLowTraffic":true}`) + "]"}},
			out: "web (production): live; not enough traffic to verify errors"},
		"too quiet": {script: []scriptedResp{{200, "[" + row("inconclusive", `,"summary":"only 3 requests in 2m0s"`) + "]"}}, out: "not verified: only 3 requests"},
		"regressed": {script: []scriptedResp{{200, "[" + row("regressed",
			`,"summary":"9 new errors","image":"r:2","previousImage":"r:1","evidence":[{"kind":"new_errors","regressed":true,"summary":"9 new errors"},{"kind":"latency","summary":"note"}]`) + "]"}},
			state: "regressed", out: "roll back: kuso build rollback p web --previous --yes"},
		"regressed, guard went back": {script: []scriptedResp{{200, "[" + row("regressed",
			`,"summary":"restarted","guard":"reverted","guardDetail":"went back to build b1","evidence":[]`) + "]"}},
			state: "regressed", out: "kuso went back to build b1"},
		"older server":  {script: []scriptedResp{{404, `{"error":"not found"}`}}},
		"no check made": {script: []scriptedResp{{200, "[" + other + "]"}}},
	} {
		t.Run(name, func(t *testing.T) {
			fakeClock(t)
			scriptedServer(t, c.script)
			lastRollout = []rolloutResult{{Service: "web", Environment: "production", State: "running", ServingSince: since}}
			t.Cleanup(func() { lastRollout = nil })
			var err error
			out := captureStdout(t, func() { err = waitVerdicts("p", time.Time{}) })
			var re *rolloutError
			switch {
			case c.state == "" && err != nil:
				t.Fatalf("err = %v", err)
			case c.state != "" && (!errors.As(err, &re) || re.state != c.state):
				t.Fatalf("err = %v, want %s", err, c.state)
			}
			if err != nil {
				out += err.Error()
			}
			if !strings.Contains(out, c.out) {
				t.Errorf("output %q lacks %q", out, c.out)
			}
			if c.state == "regressed" && strings.Contains(out, "note") {
				t.Errorf("a note was listed as a regression: %q", out)
			}
		})
	}
}

func TestWaitVerdictsNamesACopyByItsBase(t *testing.T) {
	const since = "2026-11-15T11:59:50Z"
	fakeClock(t)
	scriptedServer(t, []scriptedResp{{200, `[{"id":1,"service":"web-staging","environment":"staging","servingSince":"` + since +
		`","windowEndsAt":"2026-11-15T12:01:50Z","state":"watching","summary":"live, 40 requests"}]`}})
	lastRollout = []rolloutResult{{Service: "web-staging", base: "web", Environment: "staging", State: "running", ServingSince: since}}
	t.Cleanup(func() { lastRollout = nil })
	var err error
	out := captureStdout(t, func() { err = waitVerdicts("p", time.Now().Add(-time.Second)) })
	if err != nil {
		out += err.Error()
	}
	if !strings.Contains(out, "web (staging)") || !strings.Contains(out, "kuso service verdicts p web --env staging") || strings.Contains(out, "web-staging") {
		t.Errorf("output %q", out)
	}
}
