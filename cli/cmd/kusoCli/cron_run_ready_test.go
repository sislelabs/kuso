package kusoCli

import "testing"

// Right after add, the server has no CronJob for the cron yet and answers
// 409. The CLI waited only for a phrase the server never sent, so `cron run`
// failed straight away.
func TestRunCronWaitsForTheCronToBeSetUp(t *testing.T) {
	fakeClock(t)
	calls := scriptedServer(t, []scriptedResp{
		{409, `{"error":"crons: conflict: the cron has not been set up on the cluster yet; try again in a minute","code":"conflict"}`},
		{202, `{"job":"p-web-x-manual-1"}`},
	})
	captureStdout(t, func() {
		if _, err := runCronWhenReady("p", "web", "x"); err != nil {
			t.Fatal(err)
		}
	})
	if *calls != 2 {
		t.Errorf("%d calls, want a retry after the 409", *calls)
	}
}

// A run right after `cron edit` waits for the edit to reach the cluster
// instead of running the previous command.
func TestRunCronWaitsForTheEditToLand(t *testing.T) {
	fakeClock(t)
	calls := scriptedServer(t, []scriptedResp{
		{409, `{"error":"crons: conflict: the cron's last edit isn't set up on the cluster yet, so a run now would use the previous settings; retry in a few seconds","code":"conflict"}`},
		{202, `{"job":"p-web-x-manual-1"}`},
	})
	captureStdout(t, func() {
		if _, err := runCronWhenReady("p", "web", "x"); err != nil {
			t.Fatal(err)
		}
	})
	if *calls != 2 {
		t.Errorf("%d calls, want a retry after the 409", *calls)
	}
}
