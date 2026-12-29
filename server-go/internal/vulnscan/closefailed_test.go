package vulnscan

import (
	"context"
	"slices"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

func TestScanFailureIsOverOnceItsImagesWereScanned(t *testing.T) {
	t.Parallel()
	now := time.Now()
	failed := now.Add(-time.Hour)
	web := db.VulnImage{Digest: "sha256:web", OwnerKind: db.VulnOwnerService, Project: "shop", Service: "web"}
	staging := db.VulnImage{Digest: "sha256:staging", OwnerKind: db.VulnOwnerService, Project: "shop", Service: "web"}
	pg := db.VulnImage{Digest: "sha256:pg", OwnerKind: db.VulnOwnerAddon, Project: "shop", Addon: "pg"}
	inv := []db.VulnImage{web, staging, pg}
	row := func(e notify.Event) db.NotificationEvent {
		return db.NotificationEvent{Title: e.Title, Project: e.Project, Service: e.Service, CreatedAt: failed}
	}
	scan := row(notify.VulnScanFailed(notifyOwner(web), "", ""))
	addon := row(notify.VulnScanFailed(notifyOwner(pg), "", ""))
	unscanned := row(notify.Event{Title: "⚠ Promoted unscanned · shop/web", Project: "shop", Service: "web"})
	gone := row(notify.VulnScanFailed(notify.VulnOwner{Kind: "addon", Project: "shop", Addon: "old"}, "", ""))
	sweep := row(notify.VulnScanOverdue("x"))
	good := func(at time.Time, digests ...string) map[string]db.VulnScan {
		m := map[string]db.VulnScan{}
		for _, d := range digests {
			m[d] = db.VulnScan{FinishedAt: at}
		}
		return m
	}
	for name, c := range map[string]struct {
		row     db.NotificationEvent
		scans   map[string]db.VulnScan
		overdue bool
		now     time.Time
		want    bool
	}{
		"not scanned since":           {row: scan, scans: good(failed.Add(-time.Hour), web.Digest, staging.Digest)},
		"one environment not scanned": {row: scan, scans: good(now, web.Digest)},
		"scanned":                     {row: scan, scans: good(now, web.Digest, staging.Digest), want: true},
		"promoted unscanned":          {row: unscanned, scans: good(now, web.Digest, staging.Digest), want: true},
		"another owner's scan":        {row: addon, scans: good(now, web.Digest, staging.Digest)},
		"image not listed yet":        {row: gone},
		"nothing runs the image":      {row: gone, now: now.Add(GoneAfter), want: true},
		"sweep still overdue":         {row: sweep, overdue: true},
		"sweep back":                  {row: sweep, want: true},
	} {
		at := c.now
		if at.IsZero() {
			at = now
		}
		if got := scanFailureOver(c.row, inv, c.scans, c.overdue, at); got != c.want {
			t.Errorf("%s: over = %v, want %v", name, got, c.want)
		}
	}
}

func TestTurningScanningOffClosesItsFailures(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	set := db.DefaultVulnScanSettings()
	set.Mode = ModeOff
	if err := d.SetVulnScanSettings(ctx, set, "test"); err != nil {
		t.Fatal(err)
	}
	em := &captureEmitter{open: []db.NotificationEvent{{ID: 7, Title: "✗ Scan failed · shop/web", Project: "shop", Service: "web", CreatedAt: time.Now()}}}
	(&Sweeper{DB: d, Notify: em}).Tick(ctx)
	if !slices.Equal(em.closed, []int64{7}) {
		t.Fatalf("closed %v, want 7", em.closed)
	}
}
