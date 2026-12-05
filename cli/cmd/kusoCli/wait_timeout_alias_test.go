package kusoCli

import (
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestWaitTimeoutNamesStandForEachOther(t *testing.T) {
	for _, name := range []string{"timeout", "wait-timeout"} {
		var d time.Duration
		c := &cobra.Command{Use: "x", Run: func(*cobra.Command, []string) {}}
		c.Flags().DurationVar(&d, name, time.Minute, "")
		aliasWaitTimeouts(c)
		aliasWaitTimeouts(c)
		for _, as := range []string{"timeout", "wait-timeout"} {
			c.SetArgs([]string{"--" + as, "7s"})
			d = 0
			if err := c.Execute(); err != nil || d != 7*time.Second {
				t.Errorf("--%s on a command with --%s: %s %v", as, name, d, err)
			}
		}
	}
	// A cron's --timeout is seconds of a run, not of a wait.
	n := 0
	c := &cobra.Command{Use: "x"}
	c.Flags().IntVar(&n, "timeout", 0, "")
	aliasWaitTimeouts(c)
	if c.Flags().Lookup("wait-timeout") != nil {
		t.Error("an int --timeout got an alias")
	}
}

func TestRolloutFailure_ImageServiceRevertsToWhatServes(t *testing.T) {
	status := map[string]any{"state": "crashlooping"}
	serving := map[string]any{"state": "rollout_failing", "replicas": map[string]any{"ready": float64(1)}}
	err := rolloutFailure("p", "web", "staging", "image", serving, time.Now())
	if !strings.Contains(err.Error(), "kuso rollout revert p web --env staging") || strings.Contains(err.Error(), "build rollback") {
		t.Error(err)
	}
	// A first deploy that crashes has nothing serving to revert to.
	err = rolloutFailure("p", "web", "staging", "image", status, time.Now())
	if strings.Contains(err.Error(), "rollout revert") || !strings.Contains(err.Error(), "kuso deploy image p web --env staging --tag <tag>") {
		t.Error(err)
	}
	if err := rolloutFailure("p", "web", "production", "dockerfile", status, time.Now()); !strings.Contains(err.Error(), "build rollback p web --previous,") {
		t.Error(err)
	}
	// Without --env the undo takes back a service change and rolls production.
	if err := rolloutFailure("p", "web", "staging", "dockerfile", status, time.Now()); !strings.Contains(err.Error(), "revision undo p web --env staging") {
		t.Error(err)
	}
	if _, err := previousBuild(nil, "production"); err == nil || !strings.Contains(err.Error(), "kuso deploy image") {
		t.Error(err)
	}
	scriptedServer(t, []scriptedResp{{200, `[{"id":"b1","status":"succeeded","branch":"main","imageTag":"t1","liveEnvs":["production"]}]`}})
	if err := rolloutFailure("p", "web", "production", "dockerfile", status, time.Now()); strings.Contains(err.Error(), "--previous") || !strings.Contains(err.Error(), "no earlier build") {
		t.Errorf("first deploy: %v", err)
	}
}
