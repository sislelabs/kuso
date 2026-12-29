package db

import (
	"context"
	"testing"
	"time"
)

// The build that is live right now is the one whose log you most want, and
// a service that deploys rarely used to lose it a week after every deploy.
func TestPruneBuildLogs_KeepsLiveBuilds(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	for _, name := range []string{"old-live", "old-dead", "recent"} {
		if err := d.SaveBuildLog(ctx, name, "alpha", "web", "succeeded", "log of "+name); err != nil {
			t.Fatalf("SaveBuildLog %s: %v", name, err)
		}
	}
	if _, err := d.ExecContext(ctx,
		`UPDATE "BuildLog" SET "createdAt"=$1 WHERE "buildName" IN ('old-live','old-dead')`,
		time.Now().UTC().Add(-60*24*time.Hour)); err != nil {
		t.Fatalf("age rows: %v", err)
	}

	n, err := d.PruneBuildLogs(ctx, time.Now().Add(-30*24*time.Hour), []string{"old-live"})
	if err != nil {
		t.Fatalf("PruneBuildLogs: %v", err)
	}
	if n != 1 {
		t.Errorf("pruned %d rows, want 1", n)
	}
	for name, want := range map[string]bool{"old-live": true, "old-dead": false, "recent": true} {
		owner, err := d.BuildLogProject(ctx, name)
		if err != nil {
			t.Fatalf("BuildLogProject %s: %v", name, err)
		}
		if got := owner != ""; got != want {
			t.Errorf("%s kept=%v, want %v", name, got, want)
		}
	}
}

func TestSaveBuildLog_KeepsALogWithBytesPostgresRefuses(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if err := d.SaveBuildLog(ctx, "b1", "alpha", "web", "failed", "got \x00\x01\nparam\xe8tre\nERROR: test X"); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetBuildLog(ctx, "alpha", "b1")
	if want := "got \x01\nparam\uFFFDtre\nERROR: test X"; err != nil || got != want {
		t.Errorf("archived %q, %v; want %q", got, err, want)
	}
}
