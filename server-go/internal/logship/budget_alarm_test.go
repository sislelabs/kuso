package logship

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

type fakeAlarms struct {
	err  error
	open []db.NotificationEvent
	sent []notify.Event
}

func (f *fakeAlarms) EmitDurable(e notify.Event) error {
	if f.err == nil {
		f.sent = append(f.sent, e)
	}
	return f.err
}

func (f *fakeAlarms) OpenEvents(context.Context, ...notify.EventType) ([]db.NotificationEvent, error) {
	return f.open, f.err
}

func (f *fakeAlarms) tick(s *Shipper, cfg budgetConfig, st db.LogStorageStats) {
	s.seedBudget(context.Background())
	s.applyBudgetFlags(cfg, st, decideBudget(cfg, st, s.budget))
}

var (
	volume   = budgetConfig{VolumeBytes: 100}
	fullDisk = db.LogStorageStats{DatabaseBytes: 95}
	halfDisk = db.LogStorageStats{DatabaseBytes: 50}
)

func TestDiskWarning_SurvivesAFailedWrite(t *testing.T) {
	t.Parallel()
	f := &fakeAlarms{}
	s := &Shipper{Logger: slog.New(slog.DiscardHandler), Notify: f}
	f.tick(s, volume, halfDisk)
	for _, st := range []db.LogStorageStats{fullDisk, halfDisk} {
		f.err = errors.New("database is down")
		f.tick(s, volume, st)
		f.err = nil
		f.tick(s, volume, st)
		f.tick(s, volume, st)
	}
	if len(f.sent) != 2 || f.sent[0].Type != notify.EventPlatformUnhealthy || f.sent[1].Type != notify.EventPlatformRecovered {
		t.Fatalf("sent %+v, want one warning and one recovery", f.sent)
	}
}

func TestDiskWarning_OutlivesTheProcessThatRaisedIt(t *testing.T) {
	t.Parallel()
	f := &fakeAlarms{open: []db.NotificationEvent{{Extra: map[string]string{"component": logStorageAlarm}, CreatedAt: time.Now().Add(-time.Hour)}}}
	s := &Shipper{Logger: slog.New(slog.DiscardHandler), Notify: f}
	f.tick(s, volume, fullDisk)
	if len(f.sent) != 0 {
		t.Fatalf("warned again after a restart: %+v", f.sent)
	}
	f.tick(s, volume, halfDisk)
	if len(f.sent) != 1 || f.sent[0].Type != notify.EventPlatformRecovered {
		t.Fatalf("sent %+v, want the recovery", f.sent)
	}
}

func TestDiskWarning_AnUnreadVolumeSizeIsNoRecovery(t *testing.T) {
	t.Parallel()
	f := &fakeAlarms{}
	s := &Shipper{Logger: slog.New(slog.DiscardHandler), Notify: f}
	f.tick(s, volume, fullDisk)
	f.tick(s, budgetConfig{VolumeUnread: true}, fullDisk)
	f.tick(s, volume, fullDisk)
	if len(f.sent) != 1 {
		t.Fatalf("sent %+v, want the one warning", f.sent)
	}
}
