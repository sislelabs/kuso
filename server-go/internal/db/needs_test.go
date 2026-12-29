package db

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestNeedsDismissals_SetReplaceDelete(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	seedUser(t, d, "u1")
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := d.SetNeedsDismissal(ctx, "u1", NeedsDismissal{ItemID: "crashing:shop:web", Project: "shop", Episode: "e1"}); err != nil {
		t.Fatal(err)
	}
	if err := d.SetNeedsDismissal(ctx, "u1", NeedsDismissal{ItemID: "crashing:shop:web", Project: "shop", Until: &until}); err != nil {
		t.Fatal(err)
	}
	got, err := d.ListNeedsDismissals(ctx, "u1")
	if err != nil || len(got) != 1 || got[0].Until == nil || !got[0].Until.Equal(until) || got[0].Episode != "" {
		t.Fatalf("after replace = %+v, %v", got, err)
	}
	if err := d.DeleteNeedsDismissals(ctx, "u1", "crashing:shop:web"); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.ListNeedsDismissals(ctx, "u1"); len(got) != 0 {
		t.Fatalf("after delete = %+v", got)
	}
}

func TestVolumeUsage_HourBucketFirstWinsAndPrunes(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "VolumeUsage"`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	v := VolumeUsage{Namespace: "kuso", PVC: "data-shop-db-0", Ts: now, Project: "shop", Addon: "db", UsedBytes: 10, CapacityBytes: 100}
	if err := d.InsertVolumeUsage(ctx, v); err != nil {
		t.Fatal(err)
	}
	v.UsedBytes = 99
	if err := d.InsertVolumeUsage(ctx, v); err != nil {
		t.Fatal(err)
	}
	old := v
	old.Ts = now.Add(-20 * 24 * time.Hour)
	if _, err := d.ExecContext(ctx, `INSERT INTO "VolumeUsage" ("namespace","pvc","ts","usedBytes","capacityBytes") VALUES ($1,$2,$3,1,1)`, old.Namespace, old.PVC, old.Ts); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertVolumeUsage(ctx, v); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.ListVolumeUsageSince(ctx, now.Add(-30*24*time.Hour)); len(got) != 2 {
		t.Fatalf("a reading in a filled bucket pruned: %d readings, want 2", len(got))
	}
	next := v
	next.Ts = now.Add(time.Hour)
	if err := d.InsertVolumeUsage(ctx, next); err != nil {
		t.Fatal(err)
	}
	got, err := d.ListVolumeUsageSince(ctx, now.Add(-30*24*time.Hour))
	if err != nil || len(got) != 2 || got[0].UsedBytes != 10 || got[0].Addon != "db" {
		t.Fatalf("readings = %+v, %v", got, err)
	}
}

// SC-2: the cap on latest builds cut whole projects off by name once there
// were more than 2,000 (project, service, branch) groups.
func TestListLatestUnsucceededBuilds_LateProjectsKeepTheirFailures(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "BuildRecord"`); err != nil {
		t.Fatal(err)
	}
	// 100 projects × 5 services × 5 branches = 2,500 groups; every main
	// build failed, every other branch's newest build succeeded after a
	// failure.
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "BuildRecord" ("buildName","project","service","branch","status","previewEnv","createdAt")
		SELECT format('p%s-s%s-%s-%s', lpad(p::text,2,'0'), s, b, n),
		       format('p%s', lpad(p::text,2,'0')), format('p%s-s%s', lpad(p::text,2,'0'), s),
		       CASE WHEN b = 0 THEN 'main' ELSE format('agent-%s', b) END,
		       CASE WHEN b = 0 OR n = 0 THEN 'failed' ELSE 'succeeded' END, '',
		       now() - interval '1 hour' + n * interval '1 minute'
		  FROM generate_series(0,99) p, generate_series(0,4) s, generate_series(0,4) b, generate_series(0,1) n`); err != nil {
		t.Fatal(err)
	}
	recs, capped, err := d.ListLatestUnsucceededBuilds(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if capped {
		t.Error("capped with 500 failing groups")
	}
	failedMain := map[string]bool{}
	for _, r := range recs {
		if r.Status == "succeeded" {
			t.Fatalf("succeeded build listed: %+v", r)
		}
		if r.Branch == "main" {
			failedMain[r.Project] = true
		}
	}
	if len(recs) != 500 || len(failedMain) != 100 || !failedMain["p99"] {
		t.Fatalf("got %d records, failed main for %d projects (p99: %v), want 500 and 100", len(recs), len(failedMain), failedMain["p99"])
	}

	if _, err := d.ExecContext(ctx, `UPDATE "BuildRecord" SET "status" = 'failed'`); err != nil {
		t.Fatal(err)
	}
	recs, capped, err = d.ListLatestUnsucceededBuilds(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !capped || len(recs) != fleetBuildRecordCap {
		t.Fatalf("2,500 failing groups: %d records, capped %v; want %d, true", len(recs), capped, fleetBuildRecordCap)
	}
}

func TestListLatestUnsucceededBuilds_TiesAndOldGroups(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "BuildRecord"("buildName","project","service","branch","status","createdAt") VALUES
		('tie-1','p','fixed','main','failed',    now() - interval '1 hour'),
		('tie-2','p','fixed','main','succeeded', now() - interval '1 hour'),
		('tie-3','p','broken','main','succeeded',now() - interval '1 hour'),
		('tie-4','p','broken','main','failed',   now() - interval '1 hour'),
		('dev-1','p','fixed','dev','failed',     now() - interval '2 hours'),
		('old-1','p','old','main','failed',      now() - interval '9 days')`); err != nil {
		t.Fatal(err)
	}
	recs, _, err := d.ListLatestUnsucceededBuilds(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, r := range recs {
		names = append(names, r.BuildName)
	}
	if want := []string{"tie-4", "dev-1"}; !slices.Equal(names, want) {
		t.Errorf("got %v, want %v", names, want)
	}
}
