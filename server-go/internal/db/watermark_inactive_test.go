package db

import (
	"testing"
	"time"
)

// A token issued after the deactivation is newer than the watermark the
// deactivation wrote, so the watermark itself has to say no.
func TestUserTokenWatermark_DeactivatedAccount(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := t.Context()
	for id, active := range map[string]bool{"wm-active": true, "wm-gone": false} {
		if _, err := d.ExecContext(ctx, `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
			VALUES ($1, $1, $1, 'h', $2, 'local', NOW(), NOW())`, id, active); err != nil {
			t.Fatal(err)
		}
	}
	issued := time.Now().Add(time.Hour)
	for id, refused := range map[string]bool{"wm-active": false, "wm-gone": true, "wm-no-such-user": false} {
		wm, err := d.UserTokenWatermark(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if got := issued.Before(wm); got != refused {
			t.Errorf("%s: a token issued later refused = %v, want %v (watermark %s)", id, got, refused, wm)
		}
	}
	if _, err := d.ExecContext(ctx, `UPDATE "User" SET "isActive" = true WHERE id = 'wm-gone'`); err != nil {
		t.Fatal(err)
	}
	if wm, err := d.UserTokenWatermark(ctx, "wm-gone"); err != nil || issued.Before(wm) {
		t.Errorf("reactivated account still refused: watermark %s, err %v", wm, err)
	}
}
