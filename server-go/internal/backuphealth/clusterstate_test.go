package backuphealth

import (
	"testing"
	"time"

	"kuso/server/internal/clusterstate"
)

func TestJudgeClusterState(t *testing.T) {
	t.Parallel()
	now := time.Now()
	at := func(d time.Duration) string { return now.Add(-d).UTC().Format(time.RFC3339) }
	for name, tc := range map[string]struct {
		last   clusterstate.LastRun
		uptime time.Duration
		want   bool
	}{
		"just started":          {clusterstate.LastRun{}, time.Minute, true},
		"never":                 {clusterstate.LastRun{}, 3 * time.Hour, false},
		"never, failing":        {clusterstate.LastRun{Error: "403"}, time.Minute, false},
		"fresh":                 {clusterstate.LastRun{At: at(time.Hour)}, time.Hour, true},
		"fresh, one failed try": {clusterstate.LastRun{At: at(21 * time.Hour), Error: "503"}, time.Hour, true},
		"old":                   {clusterstate.LastRun{At: at(StaleAfter + time.Hour)}, time.Hour, false},
		"old and failing":       {clusterstate.LastRun{At: at(StaleAfter + time.Hour), Error: "503"}, time.Hour, false},
	} {
		if got := judgeClusterState(tc.last, now, tc.uptime); got.Healthy != tc.want {
			t.Errorf("%s: %+v, want healthy=%t", name, got, tc.want)
		}
	}
}
