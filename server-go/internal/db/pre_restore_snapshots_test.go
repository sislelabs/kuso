package db

import (
	"context"
	"testing"
	"time"
)

func TestPreRestoreSnapshots(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	old := PreRestoreSnapshot{Project: "prs", Addon: "prs-pg", Since: time.Now().Add(-500 * 24 * time.Hour), Job: "old", RestoredKey: "k0"}
	if _, err := d.ExecContext(ctx, `INSERT INTO "PreRestoreSnapshot" ("project","addon","since","job","restoredKey") VALUES ($1,$2,$3,$4,$5)`,
		old.Project, old.Addon, old.Since, old.Job, old.RestoredKey); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	for _, s := range []PreRestoreSnapshot{
		{Project: "prs", Addon: "prs-pg", Since: since, Job: "j1", RestoredKey: "prs/prs-pg/20261103T030000Z.sql.gz", RestoredBy: "sam"},
		{Project: "prs", Addon: "prs-other", Since: since, Job: "j2", RestoredKey: "x"},
	} {
		if err := d.RecordPreRestoreSnapshot(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.ListPreRestoreSnapshots(ctx, "prs", "prs-pg")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Job != "j1" || !got[0].Since.Equal(since) || got[0].RestoredBy != "sam" || got[0].RestoredKey != "prs/prs-pg/20261103T030000Z.sql.gz" {
		t.Fatalf("got %+v, want only j1 (the 500-day-old row pruned, the other addon's not listed)", got)
	}
}
