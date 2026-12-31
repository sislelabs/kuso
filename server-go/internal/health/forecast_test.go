package health

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

type fakeForecasts struct {
	vols []db.VolumeUsage
}

func (f *fakeForecasts) InsertVolumeUsage(_ context.Context, v db.VolumeUsage) error {
	f.vols = append(f.vols, v)
	return nil
}
func (f *fakeForecasts) ListVolumeUsageSince(context.Context, time.Time) ([]db.VolumeUsage, error) {
	return f.vols, nil
}

// A database volume growing 2 GiB a day with 10 GiB left alerts once,
// names the addon by its short name, and re-arms only after the forecast
// moves well out.
func TestForecastAlert_OncePerEpisode(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	w := New(&kube.Client{}, testNS, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w.now = func() time.Time { return now }
	var events []notify.Event
	w.emit = func(e notify.Event) { events = append(events, e) }
	f := &fakeForecasts{}
	w.Forecasts = f
	grow := func(perDay int64) {
		f.vols = nil
		for i := range 8 {
			f.vols = append(f.vols, db.VolumeUsage{Namespace: "kuso", PVC: "data-shop-db-0", Project: "shop", Addon: "shop-db",
				Ts: now.Add(-time.Duration(7-i) * 24 * time.Hour), UsedBytes: (90 - 7*perDay + int64(i)*perDay) << 30, CapacityBytes: 100 << 30})
		}
	}
	ctx := context.Background()
	grow(2)
	w.checkForecasts(ctx)
	w.checkForecasts(ctx)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if !strings.Contains(events[0].Title, "addon db full in ~5 days") || events[0].Extra["kind"] != "capacity.forecast" {
		t.Fatalf("alert = %q %v", events[0].Title, events[0].Extra)
	}
	grow(0)
	w.checkForecasts(ctx)
	if len(events) != 2 || events[1].Extra["state"] != "resolved" || events[1].Extra["rule_id"] != events[0].Extra["rule_id"] {
		t.Fatalf("no all-clear when the growth stopped: %+v", events)
	}
	grow(2)
	w.checkForecasts(ctx)
	if len(events) != 3 {
		t.Fatalf("did not re-arm after the growth stopped: %d events", len(events))
	}
}

// A node forecast an older server left open gets its all-clear.
func TestForecastAlert_LeftoverNodeForecastCleared(t *testing.T) {
	t.Parallel()
	w := New(&kube.Client{}, testNS, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var events []notify.Event
	w.emit = func(e notify.Event) { events = append(events, e) }
	w.Forecasts = &fakeForecasts{}
	w.fired["forecast:node:n1:disk"] = true
	w.checkForecasts(context.Background())
	w.checkForecasts(context.Background())
	if len(events) != 1 || events[0].Extra["state"] != "resolved" || events[0].Extra["rule_id"] != "forecast:node:n1:disk" {
		t.Fatalf("events = %+v, want one all-clear", events)
	}
}

func TestRecordVolume_ControlPlaneHasNoAddon(t *testing.T) {
	t.Parallel()
	w := New(&kube.Client{}, testNS, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	f := &fakeForecasts{}
	w.Forecasts = f
	w.recordVolume(context.Background(), dataVolume{Namespace: testNS, PVC: "kuso-postgres-1", Owner: controlPlaneOwner}, 5, 10)
	w.recordVolume(context.Background(), dataVolume{Namespace: "shop", PVC: "data-shop-db-0", Owner: "shop-db", Project: "shop"}, 5, 10)
	if len(f.vols) != 2 || f.vols[0].Addon != "" || f.vols[1].Addon != "shop-db" || f.vols[1].Project != "shop" {
		t.Fatalf("recorded = %+v", f.vols)
	}
}
