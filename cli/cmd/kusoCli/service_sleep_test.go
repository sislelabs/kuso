package kusoCli

import (
	"encoding/json"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestParseSleepAfter(t *testing.T) {
	t.Parallel()
	ok := map[string]int{"30m": 30, "1h": 60, "90m": 90, "45": 45, "1h30m": 90}
	for in, want := range ok {
		got, err := parseSleepAfter(in)
		if err != nil || got != want {
			t.Errorf("parseSleepAfter(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0", "0m", "-5m", "30s", "90s", "abc", "1.5"} {
		if _, err := parseSleepAfter(bad); err == nil {
			t.Errorf("parseSleepAfter(%q) should fail", bad)
		}
	}
}

func TestBuildSleepPatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, state, after, nonProd, serveStale string
		exclude                                 []string
		clearExclude                            bool
		want                                    string
		wantErr                                 bool
	}{
		{"on", "on", "", "", "", nil, false, `{"sleep":{"enabled":true}}`, false},
		{"off", "off", "", "", "", nil, false, `{"sleep":{"enabled":false}}`, false},
		{"on with window", "on", "15m", "", "", nil, false, `{"sleep":{"enabled":true,"afterMinutes":15}}`, false},
		{"non-prod only", "", "", "off", "", nil, false, `{"sleep":{"nonProduction":"off"}}`, false},
		{"everything", "off", "1h", "on", "", nil, false, `{"sleep":{"enabled":false,"afterMinutes":60,"nonProduction":"on"}}`, false},
		{"bad state", "maybe", "", "", "", nil, false, "", true},
		{"bad non-prod", "on", "", "sometimes", "", nil, false, "", true},
		{"bad window", "on", "10s", "", "", nil, false, "", true},
		{"nothing to change", "", "", "", "", nil, false, "", true},
		{"exclude paths", "", "", "", "", []string{"/webhooks/stripe", " /api/epay "}, false, `{"sleep":{"wakeOn":{"excludePaths":["/webhooks/stripe","/api/epay"]}}}`, false},
		{"exclude clear", "", "", "", "", nil, true, `{"sleep":{"wakeOn":{"clear":true}}}`, false},
		{"exclude and clear", "", "", "", "", []string{"/x"}, true, "", true},
		{"serve stale on", "", "", "", "on", nil, false, `{"sleep":{"serveStale":true}}`, false},
		{"serve stale off", "on", "", "", "off", nil, false, `{"sleep":{"enabled":true,"serveStale":false}}`, false},
		{"bad serve stale", "", "", "", "yes", nil, false, "", true},
		{"blank exclude path", "", "", "", "", []string{" "}, false, "", true},
	}
	for _, c := range cases {
		req, err := buildSleepPatch(c.state, c.after, c.nonProd, c.serveStale, c.exclude, c.clearExclude)
		if c.wantErr {
			if err == nil {
				t.Errorf("%s: want error, got %+v", c.name, req)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		b, _ := json.Marshal(kusoApi.PatchSleepBody{Sleep: req})
		if string(b) != c.want {
			t.Errorf("%s: body = %s, want %s", c.name, b, c.want)
		}
	}
}

func TestDescribeSleep_SaysAShortWindowTakesLonger(t *testing.T) {
	if got := describeSleep(sleepWire{Enabled: true, AfterMinutes: 1}); !strings.Contains(got, "after=1m (in practice 5 to 7 minutes)") {
		t.Errorf("1m: %q", got)
	}
	if got := describeSleep(sleepWire{Enabled: true, AfterMinutes: 6}); strings.Contains(got, "in practice") {
		t.Errorf("6m: %q", got)
	}
}
