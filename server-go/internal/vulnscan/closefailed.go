package vulnscan

import (
	"context"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

// closeScanFailures closes, without a message, the scan failures that are
// over: every image of the owner has been scanned since, nothing runs the
// image any more, the nightly sweep is back (overdue false), or scanning was
// turned off.
func (s *Sweeper) closeScanFailures(ctx context.Context, overdue, off bool) error {
	if s.Notify == nil {
		return nil
	}
	open, err := s.Notify.OpenEvents(ctx, notify.EventScanFailed)
	if err != nil || len(open) == 0 {
		return err
	}
	now := s.now()
	inv, err := s.DB.ListVulnImages(ctx, db.VulnImageFilter{SeenSince: now.Add(-GoneAfter)})
	if err != nil {
		return err
	}
	digests := make([]string, 0, len(inv))
	for _, im := range inv {
		digests = append(digests, im.Digest)
	}
	latest, err := s.DB.LatestSucceededVulnScans(ctx, digests)
	if err != nil {
		return err
	}
	var rows []db.NotificationEvent
	for _, row := range open {
		if off || scanFailureOver(row, inv, latest, overdue, now) {
			rows = append(rows, row)
		}
	}
	return s.Notify.CloseRows(notify.VulnScansWorkAgain(), rows)
}

func scanFailureOver(row db.NotificationEvent, inv []db.VulnImage, latest map[string]db.VulnScan, overdue bool, now time.Time) bool {
	if row.Title == notify.VulnScanOverdue("").Title {
		return !overdue
	}
	found := false
	for _, im := range inv {
		// A build's "promoted unscanned" names only the service.
		if notify.VulnScanFailed(notifyOwner(im), "", "").Title != row.Title &&
			(row.Service == "" || im.OwnerKind != db.VulnOwnerService || im.Project != row.Project || im.Service != row.Service) {
			continue
		}
		found = true
		if sc, ok := latest[im.Digest]; !ok || !sc.FinishedAt.After(row.CreatedAt) {
			return false
		}
	}
	return found || now.Sub(row.CreatedAt) > GoneAfter
}
