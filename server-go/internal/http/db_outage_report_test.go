package http

import (
	"errors"
	"testing"
	"time"

	"kuso/server/internal/notify"
	"kuso/server/internal/serverstate"
)

func TestReportDBOutage(t *testing.T) {
	t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
	var sent []notify.Event
	fail := true
	emit := func(e notify.Event) error {
		if fail {
			return errors.New("outbox down")
		}
		sent = append(sent, e)
		return nil
	}

	serverstate.SetDBUnavailable(true)
	start := serverstate.DBUnavailableSince()
	since := reportDBOutage(emit, time.Time{}, start.Add(time.Second))
	if !since.Equal(start) {
		t.Fatalf("outage start = %v, want %v", since, start)
	}
	serverstate.SetDBUnavailable(false)
	if since = reportDBOutage(emit, since, start.Add(4*time.Minute)); since.IsZero() {
		t.Fatal("a failed send was dropped instead of retried")
	}
	fail = false
	if since = reportDBOutage(emit, since, start.Add(4*time.Minute)); !since.IsZero() || len(sent) != 1 {
		t.Fatalf("after the retry: since=%v sent=%d, want one report", since, len(sent))
	}
	if sent[0].Type != notify.EventPlatformRecovered || sent[0].DurationMs != (4*time.Minute).Milliseconds() {
		t.Fatalf("report = %+v", sent[0])
	}

	serverstate.SetDBUnavailable(true)
	since = reportDBOutage(emit, time.Time{}, time.Now())
	serverstate.SetDBUnavailable(false)
	if reportDBOutage(emit, since, since.Add(20*time.Second)); len(sent) != 1 {
		t.Fatalf("a 20s blip was reported")
	}
}
