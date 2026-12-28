// Package verdict is the deploy check: once a new version of an
// environment serves, it watches it for a window and answers healthy,
// regressed (with the evidence) or inconclusive (too little traffic to
// tell, or a server restarted meanwhile). The signals are the error
// fingerprints the error scanner stored, the request log, the pods'
// restarts and readiness, and the service's own HTTP checks. The guard and
// the PR report act on the answer.
package verdict

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"kuso/server/internal/db"
)

// Verdict states. Wire strings: add, never rename.
const (
	StateWatching     = "watching"
	StateHealthy      = "healthy"
	StateRegressed    = "regressed"
	StateInconclusive = "inconclusive"
	// StateBaseline is the first rollout seen for an env: nothing to
	// compare it with, so it gets no verdict.
	StateBaseline = "baseline"
)

// MissedRolloutSummary is the deploy check of a bump preview first seen
// after its window: its data may have aged out, so it is never judged
// and posts failure rather than a guess.
const MissedRolloutSummary = "Deploy check missed this rollout; push to the branch to re-run"

// SupersededSummary ends the check of a version that was replaced while it
// was still being watched.
const SupersededSummary = "a newer change went out before the check ended"

// Evidence kinds. Wire strings: add, never rename.
const (
	KindCheckFailed = "check_failed"
	KindRestarts    = "restarts"
	KindNotReady    = "not_ready"
	KindNewErrors   = "new_errors"
	KindErrorRate   = "error_rate"
	KindLatency     = "latency"
	KindLowTraffic  = "low_traffic"
	KindNodeRestart = "node_restart"
)

// Evidence is one finding behind a verdict. Regressed findings make the
// verdict regressed; the rest are notes.
type Evidence struct {
	Kind      string `json:"kind"`
	Regressed bool   `json:"regressed"`
	Summary   string `json:"summary"`
}

// Traffic is the request log over one window. Requests and Errors5xx are
// estimates: sampled successes stand for several requests each.
type Traffic struct {
	Requests  float64 `json:"requests"`
	Errors5xx float64 `json:"errors5xx"`
	P95Ms     int64   `json:"p95Ms"`
	// Stored is how many logged requests the estimate is made from.
	Stored int `json:"stored"`
}

// ErrorRate is the 5xx share, 0 without traffic.
func (t Traffic) ErrorRate() float64 {
	if t.Requests <= 0 {
		return 0
	}
	return t.Errors5xx / t.Requests
}

// Signals is everything a verdict is made from.
type Signals struct {
	Baseline  Traffic            `json:"baseline"`
	Current   Traffic            `json:"current"`
	NewErrors []db.NewErrorGroup `json:"newErrors"`
	// Restarts counts containers of the new version that restarted after
	// it started serving.
	Restarts int `json:"restarts"`
	// NotReady counts pods of the new version that served and then
	// stopped being ready.
	NotReady int `json:"notReady"`
	// NodeRestarted: a node running the new version went away during the
	// window, so errors and failed checks may be its doing.
	NodeRestarted bool `json:"nodeRestarted,omitempty"`
	// RequestLog is false when Traefik's access log isn't collected, so
	// there is no traffic to judge.
	RequestLog bool `json:"requestLog"`
	// Window is how long the new version was watched.
	Window time.Duration `json:"window"`
	// ExpectLowTraffic is set on a check still watching when the traffic
	// before the deploy can't reach minRequests in the window, so the
	// verdict won't rest on traffic. A wait can stop once it serves.
	ExpectLowTraffic bool `json:"expectLowTraffic,omitempty"`
}

// expectLowTraffic reports whether a window of the given length, at the
// rate of the baseline lookback, sees too few requests to judge. Checks
// give a verdict without traffic, so it is false when there are any.
func expectLowTraffic(requestLog bool, baseline Traffic, window time.Duration, hasChecks bool) bool {
	if hasChecks {
		return false
	}
	if !requestLog {
		return true
	}
	return baseline.Requests*window.Seconds()/baselineLookback.Seconds() < minRequests
}

// CheckResult is one verify check run against the new version.
type CheckResult struct {
	Path      string `json:"path"`
	Expect    int    `json:"expect"`
	Contains  string `json:"contains,omitempty"`
	Status    int    `json:"status,omitempty"`
	LatencyMs int64  `json:"latencyMs"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

// Thresholds. A regression needs both a relative and an absolute change,
// so a quiet service going from 0 to 1 error isn't one.
const (
	minRequests        = 20
	newErrorsRegressed = 3
	minErrors5xx       = 3
	minErrorRate       = 0.02
	noBaselineRate     = 0.05
	minLatencyDeltaMs  = 200
)

// Decide turns signals and check results into a verdict.
func Decide(s Signals, checks []CheckResult) (state, summary string, evidence []Evidence) {
	for _, c := range checks {
		if !c.OK {
			evidence = append(evidence, Evidence{Kind: KindCheckFailed, Regressed: true, Summary: c.describe()})
		}
	}
	if s.Restarts > 0 {
		evidence = append(evidence, Evidence{Kind: KindRestarts, Regressed: true,
			Summary: fmt.Sprintf("the new version restarted %s after it started serving", plural(s.Restarts, "time"))})
	}
	if s.NotReady > 0 {
		evidence = append(evidence, Evidence{Kind: KindNotReady, Regressed: true,
			Summary: fmt.Sprintf("%s of the new version stopped being ready", plural(s.NotReady, "pod"))})
	}
	if len(s.NewErrors) > 0 {
		var total int64
		for _, g := range s.NewErrors {
			total += g.Count
		}
		top := s.NewErrors[0]
		msg := fmt.Sprintf("%s never seen before this deploy (%d times): %q", plural(len(s.NewErrors), "new error"), total, clip(top.Message, 120))
		if len(s.NewErrors) > 1 {
			msg = fmt.Sprintf("%s never seen before this deploy (%d times), most often %q", plural(len(s.NewErrors), "new error"), total, clip(top.Message, 120))
		}
		evidence = append(evidence, Evidence{Kind: KindNewErrors, Regressed: total >= newErrorsRegressed, Summary: msg})
	}
	enoughNow := s.RequestLog && s.Current.Requests >= minRequests
	enoughBefore := s.RequestLog && s.Baseline.Requests >= minRequests
	if enoughNow {
		cur, base := s.Current.ErrorRate(), s.Baseline.ErrorRate()
		limit := noBaselineRate
		if enoughBefore {
			limit = math.Max(minErrorRate, 2*base+0.01)
		}
		if s.Current.Errors5xx >= minErrors5xx && cur >= limit {
			was := "no earlier traffic to compare"
			if enoughBefore {
				was = "was " + pct(base)
			}
			evidence = append(evidence, Evidence{Kind: KindErrorRate, Regressed: true,
				Summary: fmt.Sprintf("%s of requests answered 5xx (%s)", pct(cur), was)})
		}
		if enoughBefore && s.Baseline.P95Ms > 0 && s.Current.P95Ms >= 2*s.Baseline.P95Ms && s.Current.P95Ms-s.Baseline.P95Ms >= minLatencyDeltaMs {
			evidence = append(evidence, Evidence{Kind: KindLatency, Regressed: true,
				Summary: fmt.Sprintf("p95 latency %d ms, was %d ms", s.Current.P95Ms, s.Baseline.P95Ms)})
		}
	}

	// A crash of the app itself still counts; anything else could be the
	// node's restart.
	if s.NodeRestarted && s.Restarts == 0 {
		for i := range evidence {
			evidence[i].Regressed = false
		}
		const why = "a server running the new version restarted during the check, so it can't be judged"
		evidence = append(evidence, Evidence{Kind: KindNodeRestart, Summary: why})
		return StateInconclusive, why, evidence
	}

	var regressed []string
	for _, e := range evidence {
		if e.Regressed {
			regressed = append(regressed, e.Summary)
		}
	}
	if len(regressed) > 0 {
		summary = regressed[0]
		if len(regressed) > 1 {
			summary += fmt.Sprintf(" (and %d more)", len(regressed)-1)
		}
		return StateRegressed, summary, evidence
	}
	passed := 0
	for _, c := range checks {
		if c.OK {
			passed++
		}
	}
	if !enoughNow {
		why := fmt.Sprintf("only %.0f requests in %s", s.Current.Requests, roundWindow(s.Window))
		if !s.RequestLog {
			why = "no request log to judge traffic by"
		}
		if passed > 0 {
			return StateHealthy, fmt.Sprintf("%s passed, no restarts or new errors (%s)", plural(passed, "check"), why), evidence
		}
		evidence = append(evidence, Evidence{Kind: KindLowTraffic, Summary: why})
		return StateInconclusive, why + "; no restarts or new errors", evidence
	}
	parts := []string{fmt.Sprintf("%.0f requests", s.Current.Requests), pct(s.Current.ErrorRate()) + " 5xx"}
	if s.Current.P95Ms > 0 {
		p := fmt.Sprintf("p95 %d ms", s.Current.P95Ms)
		if enoughBefore && s.Baseline.P95Ms > 0 {
			p += fmt.Sprintf(" (was %d ms)", s.Baseline.P95Ms)
		}
		parts = append(parts, p)
	}
	if passed > 0 {
		parts = append(parts, plural(passed, "check")+" passed")
	}
	return StateHealthy, "no new errors or restarts; " + strings.Join(parts, ", "), evidence
}

func (c CheckResult) describe() string {
	switch {
	case c.Error != "":
		return fmt.Sprintf("check GET %s failed: %s", c.Path, c.Error)
	case c.Status != c.Expect:
		return fmt.Sprintf("check GET %s answered %d, expected %d", c.Path, c.Status, c.Expect)
	}
	return fmt.Sprintf("check GET %s: the body doesn't contain %q", c.Path, c.Contains)
}

// Estimate turns stored requests into traffic. A sampled row stands for
// sampleEvery requests; every 5xx, 4xx and slow request is stored.
func Estimate(rows []db.RequestSample, sampleEvery int) Traffic {
	if sampleEvery < 1 {
		sampleEvery = 1
	}
	t := Traffic{Stored: len(rows)}
	type point struct {
		ms int64
		w  float64
	}
	pts := make([]point, 0, len(rows))
	for _, r := range rows {
		w := 1.0
		if r.Sampled {
			w = float64(sampleEvery)
		}
		t.Requests += w
		if r.Status >= 500 {
			t.Errors5xx += w
		}
		if r.Status != 101 {
			pts = append(pts, point{r.DurationMs, w})
		}
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].ms < pts[j].ms })
	var total float64
	for _, p := range pts {
		total += p.w
	}
	var acc float64
	for _, p := range pts {
		acc += p.w
		if acc >= 0.95*total {
			t.P95Ms = p.ms
			break
		}
	}
	return t
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func pct(f float64) string {
	return fmt.Sprintf("%.1f%%", 100*f)
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func roundWindow(d time.Duration) string {
	if d <= 0 {
		return "the window"
	}
	return d.Round(time.Second).String()
}
