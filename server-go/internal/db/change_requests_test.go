package db

import (
	"testing"
	"time"
)

// A request left applying by a server that stopped mid-replay reads as
// failed once ChangeApplyingTimeout has passed, not applying forever.
func TestChangeRequestStuckApplyingFails(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	if _, err := d.ExecContext(ctx, `TRUNCATE "ChangeRequest"`); err != nil {
		t.Fatal(err)
	}
	ids := map[string]time.Duration{"stuck": ChangeApplyingTimeout + time.Minute, "live": time.Minute}
	for id, age := range ids {
		cr := &ChangeRequest{ID: id, Project: "p", Method: "POST", Path: "/x", Route: "POST /x", Summary: "s", RequestedBy: "u", ExpiresAt: time.Now().Add(time.Hour)}
		if err := d.InsertChangeRequest(ctx, cr); err != nil {
			t.Fatal(err)
		}
		if err := d.ClaimChangeRequest(ctx, id, ChangeApplying, "a", "a", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := d.ExecContext(ctx, `UPDATE "ChangeRequest" SET "decidedAt" = now() - make_interval(secs => $2) WHERE "id" = $1`, id, age.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]string{"stuck": ChangeFailed, "live": ChangeApplying} {
		cr, err := d.GetChangeRequest(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if cr.Status != want || (want == ChangeFailed) != (cr.ResultMessage != "") {
			t.Errorf("%s: status %s, message %q; want %s", id, cr.Status, cr.ResultMessage, want)
		}
	}
}
