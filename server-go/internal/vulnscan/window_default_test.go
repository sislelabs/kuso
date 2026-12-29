package vulnscan

import (
	"testing"
	"time"

	"kuso/server/internal/db"
)

// DB-8: the default auto-update window and the default addon backup
// schedules (addons.DefaultBackupSchedule, 03:00 to 05:00 UTC) must not overlap, or a Postgres roll
// could kill the night's dump. No minute from an hour before the first
// backup to two hours after the last may fall in the default window.
func TestDefaultUpdateWindowAvoidsBackupHour(t *testing.T) {
	t.Parallel()
	hour := db.DefaultVulnScanSettings().NightlyHourUTC
	first := time.Date(2026, 11, 15, 3, 0, 0, 0, time.UTC)
	for at := first.Add(-time.Hour); at.Before(first.Add(4 * time.Hour)); at = at.Add(time.Minute) {
		if inUpdateWindow(at, hour) {
			t.Fatalf("default window (hour %d) is open at %s, during the default backups", hour, at.Format("15:04"))
		}
	}
}
