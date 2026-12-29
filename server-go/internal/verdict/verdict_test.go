package verdict

import (
	"strings"
	"testing"
	"time"

	"kuso/server/internal/db"
)

func traffic(req, errs float64, p95 int64) Traffic {
	return Traffic{Requests: req, Errors5xx: errs, P95Ms: p95, Stored: int(req)}
}

func TestDecide(t *testing.T) {
	t.Parallel()
	steady := Signals{RequestLog: true, Window: 2 * time.Minute, Baseline: traffic(600, 1, 120), Current: traffic(200, 0, 130)}
	with := func(f func(*Signals)) Signals {
		s := steady
		f(&s)
		return s
	}
	for name, c := range map[string]struct {
		s      Signals
		checks []CheckResult
		want   string
		kind   string
		in     string
	}{
		"steady":                   {s: steady, want: StateHealthy, in: "p95 130 ms (was 120 ms)"},
		"5xx jump":                 {s: with(func(s *Signals) { s.Current = traffic(200, 20, 130) }), want: StateRegressed, kind: KindErrorRate, in: "10.0% of requests answered 5xx (was 0.2%)"},
		"5xx as before":            {s: with(func(s *Signals) { s.Baseline, s.Current = traffic(600, 30, 120), traffic(200, 10, 130) }), want: StateHealthy},
		"two 5xx are noise":        {s: with(func(s *Signals) { s.Current = traffic(40, 2, 130) }), want: StateHealthy},
		"no baseline, 5xx at 10%":  {s: with(func(s *Signals) { s.Baseline, s.Current = Traffic{}, traffic(100, 10, 90) }), want: StateRegressed, kind: KindErrorRate, in: "no earlier traffic"},
		"no baseline, 5xx at 3%":   {s: with(func(s *Signals) { s.Baseline, s.Current = Traffic{}, traffic(100, 3, 90) }), want: StateHealthy},
		"p95 doubled":              {s: with(func(s *Signals) { s.Current = traffic(200, 0, 900) }), want: StateRegressed, kind: KindLatency, in: "p95 latency 900 ms, was 120 ms"},
		"p95 doubled but tiny":     {s: with(func(s *Signals) { s.Baseline, s.Current = traffic(600, 0, 20), traffic(200, 0, 60) }), want: StateHealthy},
		"restarts":                 {s: with(func(s *Signals) { s.Restarts = 2 }), want: StateRegressed, kind: KindRestarts, in: "restarted 2 times"},
		"not ready":                {s: with(func(s *Signals) { s.NotReady = 1 }), want: StateRegressed, kind: KindNotReady},
		"new errors":               {s: with(func(s *Signals) { s.NewErrors = []db.NewErrorGroup{{Message: "TypeError: x is undefined", Count: 7}} }), want: StateRegressed, kind: KindNewErrors, in: `"TypeError: x is undefined"`},
		"one new error is a note":  {s: with(func(s *Signals) { s.NewErrors = []db.NewErrorGroup{{Message: "warn", Count: 1}} }), want: StateHealthy},
		"quiet":                    {s: with(func(s *Signals) { s.Current = traffic(4, 0, 30) }), want: StateInconclusive, in: "only 4 requests in 2m0s"},
		"quiet but restarting":     {s: with(func(s *Signals) { s.Current, s.Restarts = traffic(4, 0, 30), 1 }), want: StateRegressed, kind: KindRestarts},
		"no request log":           {s: with(func(s *Signals) { s.RequestLog = false }), want: StateInconclusive, in: "no request log"},
		"quiet, checks pass":       {s: with(func(s *Signals) { s.Current = traffic(4, 0, 30) }), checks: []CheckResult{{Path: "/", Expect: 200, Status: 200, OK: true}}, want: StateHealthy, in: "1 check passed"},
		"check answers 500":        {s: steady, checks: []CheckResult{{Path: "/checkout", Expect: 200, Status: 500}}, want: StateRegressed, kind: KindCheckFailed, in: "check GET /checkout answered 500, expected 200"},
		"check body lacks":         {s: steady, checks: []CheckResult{{Path: "/", Expect: 200, Status: 200, Contains: "Add to cart"}}, want: StateRegressed, in: `doesn't contain "Add to cart"`},
		"check times out":          {s: steady, checks: []CheckResult{{Path: "/", Expect: 200, Error: "timed out after 5s"}}, want: StateRegressed, in: "failed: timed out after 5s"},
		"node restarted":           {s: with(func(s *Signals) { s.NodeRestarted, s.Current = true, traffic(200, 50, 130) }), checks: []CheckResult{{Path: "/", Expect: 200, Error: "refused"}}, want: StateInconclusive, in: "a server running the new version restarted"},
		"crash and node restart":   {s: with(func(s *Signals) { s.NodeRestarted, s.Restarts = true, 1 }), want: StateRegressed, kind: KindRestarts},
		"several, first leads the": {s: with(func(s *Signals) { s.Restarts, s.NotReady = 1, 1 }), want: StateRegressed, in: "(and 1 more)"},
	} {
		t.Run(name, func(t *testing.T) {
			state, summary, ev := Decide(c.s, c.checks)
			if state != c.want {
				t.Fatalf("state = %s (%s), want %s", state, summary, c.want)
			}
			if c.in != "" && !strings.Contains(summary, c.in) {
				t.Errorf("summary %q lacks %q", summary, c.in)
			}
			if c.kind != "" {
				found := false
				for _, e := range ev {
					found = found || (e.Kind == c.kind && e.Regressed)
				}
				if !found {
					t.Errorf("no regressed %s evidence in %+v", c.kind, ev)
				}
			}
		})
	}
}

func TestEstimate(t *testing.T) {
	t.Parallel()
	var rows []db.RequestSample
	for range 90 {
		rows = append(rows, db.RequestSample{Status: 200, DurationMs: 10, Sampled: true})
	}
	for range 50 {
		rows = append(rows, db.RequestSample{Status: 200, DurationMs: 1500})
	}
	rows = append(rows, db.RequestSample{Status: 502, DurationMs: 30}, db.RequestSample{Status: 101, DurationMs: 600000})
	got := Estimate(rows, 10)
	if got.Requests != 952 || got.Errors5xx != 1 || got.Stored != 142 {
		t.Fatalf("estimate = %+v, want 952 requests, 1 error", got)
	}
	// 900 fast + 1 at 30ms + 50 slow: the 95th percentile is in the slow ones.
	if got.P95Ms != 1500 {
		t.Errorf("p95 = %d, want 1500 (a websocket's lifetime is not latency)", got.P95Ms)
	}
	if fast := Estimate(rows[:90], 10); fast.P95Ms != 10 || fast.Requests != 900 {
		t.Errorf("all-sampled estimate = %+v", fast)
	}
}

func TestRollbackCommandKeepsTheEnv(t *testing.T) {
	t.Parallel()
	if got := RollbackCommand("shop", "web", "staging", false); got != "kuso revision undo shop web --env staging" {
		t.Fatal(got)
	}
	if got := RollbackCommand("shop", "web", "production", false); got != "kuso revision undo shop web" {
		t.Fatal(got)
	}
}
