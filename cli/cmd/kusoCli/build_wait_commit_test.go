package kusoCli

import (
	"strings"
	"testing"
	"time"
)

func TestBuildWaitCommitWaitsForItsBuild(t *testing.T) {
	fakeClock(t)
	const sha = "1a2b3c4d5e6f7a8b9c0d1a2b3c4d5e6f7a8b9c0d"
	scriptedServer(t, []scriptedResp{
		{200, `[{"id":"old","status":"succeeded","commitSha":"ffffffffffffffffffffffffffffffffffffffff"}]`},
		{200, `[{"id":"b2","status":"running","commitSha":"` + sha + `"},{"id":"old","status":"succeeded","commitSha":"ffff"}]`},
		{200, `[{"id":"b2","status":"failed","errorMessage":"exit 1 in RUN npm ci","commitSha":"` + sha + `"}]`},
	})
	var err error
	out := captureStdout(t, func() { _, err = runRoot(t, "build", "wait", "shop", "web", "--commit", sha[:7], "--no-rollout") })
	if err == nil || !strings.Contains(err.Error(), "build b2 failed: exit 1 in RUN npm ci") {
		t.Fatalf("want the commit's build failure, got %v\n%s", err, out)
	}
}

func TestBuildWaitCommitNeverAppears(t *testing.T) {
	fakeClock(t)
	scriptedServer(t, []scriptedResp{{200, `[{"id":"old","status":"succeeded","commitSha":"ffffffff"}]`}})
	var err error
	captureStdout(t, func() {
		_, err = runRoot(t, "build", "wait", "shop", "web", "--commit", "1a2b3c4d", "--appear-timeout", "2m")
	})
	if err == nil || !strings.Contains(err.Error(), "no build of 1a2b3c4d for shop/web after 2m0s") || !strings.Contains(err.Error(), "kuso build list shop web") {
		t.Fatalf("want the bounded appear error, got %v", err)
	}
}

// r9e C: a commit built for staging too has two builds; the one production
// runs is the one to follow, as the MCP wait tool does.
func TestCommitBuildPrefersTheProductionBuild(t *testing.T) {
	const sha = "1a2b3c4d5e6f7a8b9c0d1a2b3c4d5e6f7a8b9c0d"
	items := []buildRow{
		{ID: "stg", CommitSha: sha, LiveEnvs: []string{"staging"}},
		{ID: "prod", CommitSha: sha, LiveEnvs: []string{"production"}},
		{ID: "old", CommitSha: "ffffffff"},
	}
	if b, ok := commitBuild(items, sha[:7], "production"); !ok || b.ID != "prod" {
		t.Fatalf("got %+v, want prod", b)
	}
	if b, ok := commitBuild(items[:1], sha[:7], "production"); !ok || b.ID != "stg" {
		t.Fatalf("only a staging build: got %+v, want stg", b)
	}
}

func TestBuildWaitUnknownIDFailsSoon(t *testing.T) {
	fakeClock(t)
	start := pollNow()
	scriptedServer(t, []scriptedResp{{200, runningBuild}})
	var err error
	captureStdout(t, func() { _, err = runRoot(t, "build", "wait", "shop", "web", "nope") })
	if err == nil || !strings.Contains(err.Error(), "build nope not found in shop/web") {
		t.Fatalf("err = %v", err)
	}
	if took := pollNow().Sub(start); took > 15*time.Second {
		t.Errorf("gave up after %s", took)
	}
}

func TestBuildWaitCommitRejectsNonSha(t *testing.T) {
	scriptedServer(t, []scriptedResp{{200, `[]`}})
	_, err := runRoot(t, "build", "wait", "shop", "web", "--commit", "main")
	if err == nil || !strings.Contains(err.Error(), "at least 7 hex") {
		t.Fatalf("want a usage error, got %v", err)
	}
}

// AG-1: a push after A cancels A's build as superseded; B's build ships
// A's change, so the wait follows it instead of failing.
func TestBuildWaitCommitFollowsSupersedingBuild(t *testing.T) {
	fakeClock(t)
	const sha = "1a2b3c4d5e6f7a8b9c0d1a2b3c4d5e6f7a8b9c0d"
	a := `{"id":"b1","status":"cancelled","errorMessage":"not promoted: superseded by b2 while promotion was held for sibling builds","commitSha":"` + sha + `"}`
	scriptedServer(t, []scriptedResp{
		{200, `[{"id":"b1","status":"queued","commitSha":"` + sha + `"}]`},
		{200, `[{"id":"b1","status":"queued","commitSha":"` + sha + `"}]`},
		{200, `[{"id":"b2","status":"running","commitSha":"ffffffff"},` + a + `]`},
		{200, `[{"id":"b2","status":"running","commitSha":"ffffffff"},` + a + `]`},
		{200, `[{"id":"b2","status":"succeeded","commitSha":"ffffffff"},` + a + `]`},
	})
	var err error
	out := captureStdout(t, func() { _, err = runRoot(t, "build", "wait", "shop", "web", "--commit", sha[:7], "--no-rollout") })
	if err != nil {
		t.Fatalf("want success via the superseding build, got %v\n%s", err, out)
	}
	if !strings.Contains(out, "superseded by b2") || !strings.Contains(out, "following b2") || !strings.Contains(out, "build b2 succeeded") {
		t.Fatalf("output must say it followed b2:\n%s", out)
	}
}

func TestBuildWaitSupersedingBuildFailureFails(t *testing.T) {
	fakeClock(t)
	scriptedServer(t, []scriptedResp{
		{200, `[{"id":"b1","status":"cancelled","errorMessage":"superseded by b2"}]`},
		{200, `[{"id":"b2","status":"failed","errorMessage":"exit 1"},{"id":"b1","status":"cancelled","errorMessage":"superseded by b2"}]`},
	})
	var err error
	captureStdout(t, func() { _, err = runRoot(t, "build", "wait", "shop", "web", "b1", "--no-rollout") })
	if err == nil || !strings.Contains(err.Error(), "build b2 failed: exit 1") {
		t.Fatalf("want b2's failure, got %v", err)
	}
}

func TestBuildWaitSupersedeChainIsBounded(t *testing.T) {
	fakeClock(t)
	scriptedServer(t, []scriptedResp{
		{200, `[{"id":"b1","status":"cancelled","errorMessage":"superseded by b2"},{"id":"b2","status":"cancelled","errorMessage":"superseded by b1"}]`},
	})
	var err error
	captureStdout(t, func() { _, err = runRoot(t, "build", "wait", "shop", "web", "b1", "--no-rollout") })
	if err == nil || !strings.Contains(err.Error(), "cancelled: superseded by") {
		t.Fatalf("want the chain to stop with a cancelled error, got %v", err)
	}
}
