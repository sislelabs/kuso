package verdict

import (
	"encoding/json"
	"strings"
	"testing"

	"kuso/server/internal/db"
)

func TestReportBody(t *testing.T) {
	sig, _ := json.Marshal(Signals{
		Baseline:  Traffic{Requests: 300, P95Ms: 100},
		Current:   Traffic{Requests: 200, P95Ms: 340},
		NewErrors: []db.NewErrorGroup{{Message: "TypeError: cart | is undefined", Count: 9}},
	})
	body := ReportBody(7, []ReportRow{
		{
			Verdict: db.DeployVerdict{Service: "web", Build: "b2", State: StateRegressed, Summary: "1 new error never seen before this deploy",
				Signals: sig, Guard: GuardReverted, GuardDetail: "went back to build b1"},
			PreviewURL: "https://pr-7.shop.example.com", ReleaseHook: true, VulnGate: "passed",
			Commit: "0123456789abcdef",
		},
		{Verdict: db.DeployVerdict{Service: "api", State: StateInconclusive, Summary: "only 3 requests in 2m0s", Signals: []byte(`{}`)}},
	})
	for _, want := range []string{
		ReportMarker,
		"### kuso deploy report · #7",
		"**web** · ❌ regressed",
		"| Preview | https://pr-7.shop.example.com |",
		"| Commit | `0123456` (build b2) |",
		"| Migration | release hook passed |",
		"| Vulnerabilities | gate passed |",
		"| Deploy check | 1 new error never seen before this deploy; went back to build b1 |",
		"| New errors | 9x `TypeError: cart \\| is undefined` |",
		"| p95 latency | 340 ms (+240 ms against the version before) |",
		"**api** · ⚪ not enough traffic to judge",
		"| New errors | none |",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("report lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body[strings.Index(body, "**api**"):], "Migration") {
		t.Error("a service without a release hook got a migration row")
	}
}
