package verdict

import (
	"encoding/json"
	"testing"
	"time"

	"kuso/server/internal/db"
)

func TestExpectLowTraffic(t *testing.T) {
	t.Parallel()
	window := 2 * time.Minute
	for name, c := range map[string]struct {
		log    bool
		perHr  float64
		checks bool
		want   bool
	}{
		"first deploy, no traffic before": {log: true, perHr: 0, want: true},
		"quiet app":                       {log: true, perHr: 300, want: true},
		"busy app":                        {log: true, perHr: 6000, want: false},
		"no request log":                  {log: false, perHr: 6000, want: true},
		"checks judge without traffic":    {log: true, perHr: 0, checks: true, want: false},
	} {
		if got := expectLowTraffic(c.log, Traffic{Requests: c.perHr}, window, c.checks); got != c.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestWatcherMarksAQuietRolloutWhileWatching(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		perHr int
		want  bool
	}{"quiet": {perHr: 100, want: true}, "busy": {perHr: 2000, want: false}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.reqs.current = make([]db.RequestSample, c.perHr)
			r.reqs.baseline = r.reqs.current
			r.tick(env("b1", "reg/web:1", r.now.Add(-time.Hour)))
			r.now = r.now.Add(time.Hour)
			r.tick(env("b2", "reg/web:2", r.now))
			got := r.row(1)
			var sig Signals
			_ = json.Unmarshal(got.Signals, &sig)
			if got.State != StateWatching || sig.ExpectLowTraffic != c.want {
				t.Fatalf("row %s signals %s, want expectLowTraffic=%v", got.State, got.Signals, c.want)
			}
		})
	}
}
