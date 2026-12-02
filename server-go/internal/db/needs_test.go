package db

import (
	"context"
	"testing"
	"time"
)

func TestNeedsDismissals_SetReplaceDelete(t *testing.T) {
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
