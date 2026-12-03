package kusoCli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"kuso/pkg/kusoApi"
)

// noVerify skips the deploy check after a wait: --no-verify on rollout
// wait, build trigger --follow and build wait.
var noVerify bool

// rolloutVerdictResult is the deploy check in a wait's JSON result.
type rolloutVerdictResult struct {
	State       string                   `json:"state"`
	Summary     string                   `json:"summary,omitempty"`
	Guard       string                   `json:"guard,omitempty"`
	GuardDetail string                   `json:"guardDetail,omitempty"`
	Evidence    []kusoApi.DeployEvidence `json:"evidence,omitempty"`
	Suggest     string                   `json:"suggest,omitempty"`
}

const (
	// verdictAppearWait is how long to wait for the server to start a
	// check of a rollout (its watcher ticks every 15s).
	verdictAppearWait = 45 * time.Second
	// verdictSlack is how long past the window to wait for the verdict.
	verdictSlack = time.Minute
	verdictPoll  = 5 * time.Second
)

const lowTrafficSummary = "live; not enough traffic to verify errors"

// waitVerdicts waits for the deploy check of every env lastRollout served
// and fails on a regression. An env asleep has run nothing to check. A
// non-zero until ends the wait then, as a timeout once a check has started.
func waitVerdicts(project string, until time.Time) error {
	var regressed []string
	state := ""
	for i := range lastRollout {
		r := &lastRollout[i]
		if r.State == "sleeping" {
			continue
		}
		v, ok, err := waitVerdict(project, r, until)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		r.Verdict = v
		svc := r.shown()
		key := svc + " (" + r.Environment + ")"
		switch v.State {
		case "healthy":
			fmt.Printf("  %s: healthy: %s\n", key, v.Summary)
		case "inconclusive":
			fmt.Printf("  %s: not verified: %s\n", key, v.Summary)
		case "watching":
			fmt.Printf("  %s: %s (the deploy check keeps watching for restarts and new errors: kuso service verdicts %s %s%s)\n",
				key, v.Summary, project, svc, envFlag(r.Environment))
		case "regressed":
			state = "regressed"
			regressed = append(regressed, regressedMessage(project, *r, v))
		}
	}
	if len(regressed) > 0 {
		return &rolloutError{state: state, msg: strings.Join(regressed, "\n")}
	}
	return nil
}

func regressedMessage(project string, r rolloutResult, v *rolloutVerdictResult) string {
	svc := r.shown()
	msg := fmt.Sprintf("%s/%s (%s) serves the new version but the deploy check found a regression: %s", project, svc, r.Environment, v.Summary)
	for _, e := range v.Evidence {
		if e.Regressed {
			msg += "\n  - " + e.Summary
		}
	}
	switch v.Guard {
	case "reverted":
		msg += "\n  kuso " + v.GuardDetail
	case "held", "revert_failed":
		msg += "\n  not reverted: " + v.GuardDetail
	default:
		msg += "\n  roll back: " + v.Suggest
	}
	return msg + fmt.Sprintf("\n  what changed: kuso build why %s %s%s", project, svc, envFlag(r.Environment))
}

// shown is the name a person types for r: a copy (web-staging) is shown
// as its base, with --env naming the environment.
func (r rolloutResult) shown() string { return cmp.Or(r.base, r.Service) }

func envFlag(env string) string {
	if env == "" || env == "production" {
		return ""
	}
	return " --env " + env
}

// waitVerdict polls the env's deploy checks for the one of the rollout r
// waited for. ok is false when there is none: an older server, deploy
// checks turned off, or a rollout the server didn't see.
func waitVerdict(project string, r *rolloutResult, until time.Time) (*rolloutVerdictResult, bool, error) {
	since, hasSince := time.Time{}, false
	if t, err := time.Parse(time.RFC3339, r.ServingSince); err == nil {
		since, hasSince = t, true
	}
	start := pollNow()
	capped := func(t time.Time) time.Time {
		if !until.IsZero() && until.Before(t) {
			return until
		}
		return t
	}
	deadline := capped(start.Add(verdictAppearWait))
	announced := false
	failures := 0
	for {
		resp, err := api.ListDeployChecks(project, r.Service, r.Environment, 5)
		if err == nil && resp.StatusCode() == http.StatusNotFound {
			return nil, false, nil
		}
		if retry, verr := pollVerdict("poll deploy check", resp, err); verr != nil {
			if !retry {
				return nil, false, verr
			}
			if failures++; failures >= 6 {
				return nil, false, verr
			}
		} else {
			failures = 0
			var rows []kusoApi.DeployCheck
			if err := json.Unmarshal(resp.Body(), &rows); err != nil {
				return nil, false, fmt.Errorf("decode deploy checks: %w", err)
			}
			if row, found := matchRollout(rows, since, hasSince, start); found {
				if row.State != "watching" {
					return toVerdictResult(project, r, row), true, nil
				}
				// Too little traffic for the check to judge: it serves, and
				// waiting out the window would only end "not verified".
				var sig struct {
					ExpectLowTraffic bool `json:"expectLowTraffic"`
				}
				if json.Unmarshal(row.Signals, &sig) == nil && sig.ExpectLowTraffic {
					return &rolloutVerdictResult{State: "watching", Summary: lowTrafficSummary}, true, nil
				}
				if !announced {
					announced = true
					if end, err := time.Parse(time.RFC3339, row.WindowEndsAt); err == nil {
						fmt.Printf("  %s (%s): checking the new version until %s (deploy check; --no-verify skips it)\n", r.shown(), r.Environment, end.Local().Format("15:04:05"))
						deadline = capped(end.Add(verdictSlack))
					}
				}
			}
		}
		if !pollNow().Before(deadline) {
			if announced {
				return nil, false, &rolloutError{state: "timeout", msg: fmt.Sprintf("%s/%s (%s) serves the change but its deploy check has no verdict yet; see kuso service verdicts %s %s%s",
					project, r.shown(), r.Environment, project, r.shown(), envFlag(r.Environment))}
			}
			return nil, false, nil
		}
		pollSleep(verdictPoll)
	}
}

// matchRollout is the check of the rollout that finished at since, or
// without it the newest one that started serving after the wait began.
func matchRollout(rows []kusoApi.DeployCheck, since time.Time, hasSince bool, start time.Time) (kusoApi.DeployCheck, bool) {
	for _, row := range rows {
		t, err := time.Parse(time.RFC3339, row.ServingSince)
		if err != nil {
			continue
		}
		d := t.Sub(since)
		if hasSince && d > -2*time.Second && d < 2*time.Second {
			return row, true
		}
		if !hasSince && t.After(start.Add(-15*time.Minute)) {
			return row, true
		}
	}
	return kusoApi.DeployCheck{}, false
}

func toVerdictResult(project string, r *rolloutResult, row kusoApi.DeployCheck) *rolloutVerdictResult {
	v := &rolloutVerdictResult{State: row.State, Summary: row.Summary, Guard: row.Guard, GuardDetail: row.GuardDetail}
	_ = json.Unmarshal(row.Evidence, &v.Evidence)
	if row.State == "regressed" && row.Guard != "reverted" {
		if row.Image != row.PreviousImage {
			v.Suggest = fmt.Sprintf("kuso build rollback %s %s --previous --yes%s", project, r.shown(), envFlag(r.Environment))
		} else {
			v.Suggest = fmt.Sprintf("kuso revision undo %s %s%s", project, r.shown(), envFlag(r.Environment))
		}
	}
	return v
}
