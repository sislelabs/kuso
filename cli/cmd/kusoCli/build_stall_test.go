package kusoCli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const stalledBuild = `[{"id":"b1","status":"running","stalled":{"kind":"unschedulable","summary":"Waiting for a node: no node has enough free memory"}}]`

// A build waiting for a node says so once, not just "running".
func TestPollBuildToTerminal_PrintsStallOnce(t *testing.T) {
	fakeClock(t)
	scriptedServer(t, []scriptedResp{
		{200, runningBuild}, {200, stalledBuild}, {200, stalledBuild}, {200, stalledBuild},
		{200, `[{"id":"b1","status":"succeeded"}]`},
	})
	var status string
	out, err := grabStdout(func() (err error) { _, status, err = pollBuildToTerminal("p", "s", "b1", 20*time.Minute); return err })
	if err != nil || status != "succeeded" {
		t.Fatalf("status=%q err=%v", status, err)
	}
	if n := strings.Count(out, "stalled: Waiting for a node: no node has enough free memory"); n != 1 {
		t.Errorf("stall shown %d times in:\n%s", n, out)
	}
}

func TestLastBuildLineShowsStall(t *testing.T) {
	var builds []statusBuild
	if err := json.Unmarshal([]byte(stalledBuild), &builds); err != nil {
		t.Fatal(err)
	}
	if got := lastBuildLine(builds); !strings.Contains(got, "\n    stalled: Waiting for a node: no node has enough free memory") {
		t.Errorf("got %q", got)
	}
}
