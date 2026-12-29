package notify

import (
	"context"
	"testing"
	"time"
)

// What opens a row in "Needs attention" and what ends it, as the emitters
// send them.
func TestAttention_EveryProblemHasAnEnd(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	disp := New(d, quietLogger(), 0)
	ctx := context.Background()
	update := func(typ EventType, sev string, extra map[string]string) Event {
		return Event{Type: typ, Severity: sev, Title: string(typ), Extra: extra}
	}
	// It names the rows it settles, and settles no other.
	settled := func(ids string) Event {
		return update(EventUpdateAvailable, "info", map[string]string{"state": "resolved", "closes": ids})
	}
	idle := IdlePreview{Project: "shop", Env: "preview-pr-7", What: "PR 7", IdleDays: 14, At: time.Now()}
	other := idle
	other.Env = "preview-pr-8"
	pushed := func(extra map[string]string) Event {
		e := BuildSucceeded("shop", "web", "abc", "")
		e.Env, e.Extra = "preview-pr-7", extra
		return e
	}
	for name, c := range map[string]struct{ open, not, end Event }{
		"addon crash":             {AddonCrashed("shop", "db", "postgres", "p", "CrashLoopBackOff", "", 3), AddonRecovered("shop", "cache", 0), AddonRecovered("shop", "db", time.Minute)},
		"addon image rolled back": {AddonImageRolledBack("shop", "db", "postgres:16", "sha256:1", "m"), AddonImageUpdated("shop", "cache", "valkey:8", "sha256:2", 1, 0, false), AddonImageUpdated("shop", "db", "postgres:16", "sha256:2", 1, 0, false)},
		"idle preview pushed to":  {PreviewReclaimSoon(idle), PreviewReclaimed(other), pushed(nil)},
		"idle preview, multi":     {PreviewReclaimSoon(idle), BuildSucceeded("shop", "web", "abc", ""), pushed(map[string]string{"deployed": "web/preview-pr-7"})},
		"idle preview removed":    {PreviewReclaimSoon(idle), PreviewReclaimed(other), PreviewReclaimed(idle)},
		"update available":        {update(EventUpdateAvailable, "info", nil), settled("99"), settled("1")},
		"update failed":           {update(EventUpdateFailed, "error", nil), update(EventUpdateAvailable, "info", nil), settled("1")},
		"update partial":          {update(EventUpdatePartial, "warn", nil), settled("99"), settled("1")},
		"update rejected":         {update(EventUpdateRejected, "error", nil), settled("99"), update(EventUpdateAvailable, "info", nil)},
	} {
		if _, err := d.Exec(`TRUNCATE "NotificationEvent" RESTART IDENTITY`); err != nil {
			t.Fatal(err)
		}
		open := func() bool {
			rows, err := d.ListAllOpenNotificationEvents(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.ID == 1 {
					return true
				}
			}
			return false
		}
		disp.Emit(c.open)
		disp.Emit(c.not)
		if !open() {
			t.Errorf("%s: not open after %q", name, c.not.Title)
		}
		disp.Emit(c.end)
		if open() {
			t.Errorf("%s: still open after %q", name, c.end.Title)
		}
	}
}

func TestAttention_NoticesOpenNothing(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	disp := New(d, quietLogger(), 0)
	for _, e := range []Event{
		AddonImageUpdated("shop", "db", "postgres:16", "sha256:1", 3, 0, false),
		VulnBaselineComplete(3, 0),
		ProductionRule([]string{"ann (shop)"}),
		PreviewReclaimed(IdlePreview{Project: "shop", Env: "preview-pr-7", What: "PR 7"}),
		{Type: EventDeployRolledBack, Severity: "warn", Project: "shop", Service: "web", Env: "production", Title: "rolled back"},
	} {
		disp.Emit(e)
	}
	rows, err := d.ListAllOpenNotificationEvents(context.Background())
	if err != nil || len(rows) != 0 {
		t.Fatalf("open: %+v %v", rows, err)
	}
}

// A sort-order warning is about the database, not the image: the next image
// update doesn't rebuild an index.
func TestAttention_AnImageUpdateLeavesTheReindexWarning(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	disp := New(d, quietLogger(), 0)
	disp.Emit(AddonCollationChanged("shop", "db", "app"))
	disp.Emit(AddonImageUpdated("shop", "db", "postgres:16", "sha256:2", 1, 0, false))
	if rows, err := d.ListAllOpenNotificationEvents(context.Background()); err != nil || len(rows) != 1 {
		t.Fatalf("open: %+v %v", rows, err)
	}
}
