package http

import (
	"context"
	"fmt"
	"time"

	"kuso/server/internal/notify"
	"kuso/server/internal/serverstate"
)

// dbOutageReportMin: a blip shorter than this isn't worth a notification.
const dbOutageReportMin = time.Minute

// ReportDBOutages sends one notification when the control-plane database
// comes back after being unreachable for dbOutageReportMin or more. It
// can't say so during the outage: the notification feed lives in that
// database. Leader-only, so the replicas don't each report the same
// outage. A send that fails is retried on the next check.
func ReportDBOutages(ctx context.Context, emit func(notify.Event) error, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	var downSince time.Time
	for {
		downSince = reportDBOutage(emit, downSince, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// reportDBOutage is one check: the outage start still to report, or zero.
func reportDBOutage(emit func(notify.Event) error, downSince, now time.Time) time.Time {
	if serverstate.DBUnavailable() {
		if downSince.IsZero() {
			downSince = serverstate.DBUnavailableSince()
		}
		return downSince
	}
	if downSince.IsZero() {
		return time.Time{}
	}
	down := now.Sub(downSince)
	if down < dbOutageReportMin {
		return time.Time{}
	}
	ev := notify.PlatformRecovered("control-plane database", down)
	ev.Description = fmt.Sprintf("kuso couldn't reach its Postgres for %s, from %s. Requests that needed it failed in that time; pages read from the cluster kept working for recently signed-in users.",
		down.Round(time.Second), downSince.UTC().Format(time.RFC3339))
	ev.Body = ev.Description
	if err := emit(ev); err != nil {
		return downSince
	}
	return time.Time{}
}
