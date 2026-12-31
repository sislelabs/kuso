package forecast

import (
	"strings"
	"testing"
	"time"

	"kuso/server/internal/db"
)

func TestVolumesAndNodes_GroupAndFit(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	var vols []db.VolumeUsage
	var nodes []db.NodeMetric
	for i := range 8 {
		ts := now.Add(-time.Duration(7-i) * 24 * time.Hour)
		vols = append(vols,
			db.VolumeUsage{Namespace: "kuso", PVC: "data-shop-db-0", Project: "shop", Addon: "db", Ts: ts, UsedBytes: int64(80+i) << 30, CapacityBytes: 100 << 30},
			db.VolumeUsage{Namespace: "kuso", PVC: "flat", Ts: ts, UsedBytes: 10 << 30, CapacityBytes: 100 << 30})
		nodes = append(nodes, db.NodeMetric{Node: "n1", Ts: ts, DiskCapacityBytes: 100 << 30, DiskAvailBytes: int64(30-2*i) << 30, MemCapacityBytes: 8 << 30, MemUsedBytes: 4 << 30})
	}
	vs := Volumes(vols, now)
	if len(vs) != 2 || vs[0].PVC != "data-shop-db-0" || vs[0].Addon != "db" || vs[0].Days != 13 || vs[1].FullAt != nil {
		t.Fatalf("volumes = %+v", vs)
	}
	if txt := vs[0].Text(); !strings.HasPrefix(txt, "full in ~13 days (87% used, +1.0 GiB a day)") {
		t.Fatalf("text = %q", txt)
	}
	if vs[0].Soon() {
		t.Fatal("13 days is not within the alert window")
	}
	ns := Nodes(nodes, now)
	if len(ns) != 1 || ns[0].Disk.Used != 84<<30 || ns[0].Disk.FullAt != nil || ns[0].Disk.Soon() || ns[0].Memory.FullAt != nil {
		t.Fatalf("nodes = %+v, want disk use without a full date", ns)
	}
	vs[0].Days = 7
	if !vs[0].Soon() {
		t.Fatal("7 days must alert")
	}
}
