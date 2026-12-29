package updater

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

type memSettings map[string]string

func (m memSettings) GetSetting(_ context.Context, k string) (string, error) { return m[k], nil }
func (m memSettings) SetSetting(_ context.Context, k, v, _ string) error {
	m[k] = v
	return nil
}

type recEmitter struct {
	events []notify.Event
	err    error
	open   []db.NotificationEvent
	closed []int64
}

func (r *recEmitter) OpenEvents(context.Context, ...notify.EventType) ([]db.NotificationEvent, error) {
	return r.open, r.err
}

func (r *recEmitter) CloseRows(_ notify.Event, rows []db.NotificationEvent) error {
	for _, o := range rows {
		r.closed = append(r.closed, o.ID)
	}
	return nil
}

func (r *recEmitter) EmitDurable(e notify.Event) error {
	if r.err == nil {
		r.events = append(r.events, e)
	}
	return r.err
}

func TestAnnouncements_AreTriedAgainAfterAFailedWrite(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for name, announce := range map[string]func(*Service){
		"available": func(s *Service) {
			s.maybeNotifyAvailable(context.Background(), State{Current: "v1.0.0", Latest: "v1.0.1", NeedsUpdate: true})
		},
		"outcome": func(s *Service) {
			s.notifyOutcome(context.Background(), UpdateStatus{Phase: "failed", Started: now, Updated: now}, now)
		},
		"rejected": func(s *Service) { s.notifyRejected(context.Background(), "v1.0.1", "bad signature") },
	} {
		em := &recEmitter{err: errors.New("database is down")}
		s := &Service{Notify: em, settings: memSettings{}}
		announce(s)
		em.err = nil
		announce(s)
		announce(s)
		if len(em.events) != 1 {
			t.Errorf("%s: %d events after the write came back, want 1", name, len(em.events))
		}
	}
}

func TestSettledUpdateNoticesClose(t *testing.T) {
	t.Parallel()
	now := time.Now()
	var open []db.NotificationEvent
	for i, typ := range []notify.EventType{notify.EventUpdateAvailable, notify.EventUpdateRejected, notify.EventUpdateFailed, notify.EventUpdatePartial} {
		open = append(open, db.NotificationEvent{ID: int64(i + 1), Type: string(typ), CreatedAt: now.Add(-time.Hour)})
	}
	behind := State{Current: "v1.0.0", Latest: "v1.0.1", NeedsUpdate: true}
	current := State{Current: "v1.0.1", Latest: "v1.0.1"}
	clean := UpdateStatus{Phase: "done", Message: "updated", Updated: now}
	for name, c := range map[string]struct {
		st   State
		run  UpdateStatus
		want []int64
	}{
		"nothing changed":               {behind, UpdateStatus{Phase: "failed", Updated: now}, nil},
		"not polled yet":                {State{Current: "v1.0.1"}, UpdateStatus{}, nil},
		"latest release refused":        {State{Current: "v1.0.1", Latest: "v1.0.1", LastCheckError: "verify manifest signature"}, UpdateStatus{}, nil},
		"up to date, manual steps owed": {current, UpdateStatus{Phase: "done", Message: "done with warnings", Updated: now}, []int64{1, 2, 3}},
		"up to date after a clean run":  {current, clean, []int64{1, 2, 3, 4}},
		"clean run, newer release out":  {behind, clean, []int64{3, 4}},
		"clean run before the failure":  {behind, UpdateStatus{Phase: "done", Updated: now.Add(-2 * time.Hour)}, nil},
	} {
		em := &recEmitter{open: open}
		(&Service{Notify: em}).closeUpdates(context.Background(), c.st, c.run)
		if !slices.Equal(em.closed, c.want) {
			t.Errorf("%s: closed %v, want %v", name, em.closed, c.want)
		}
	}
}

func TestMaybeNotifyAvailable_OncePerVersion(t *testing.T) {
	t.Parallel()
	em := &recEmitter{}
	s := &Service{Notify: em, settings: memSettings{}}
	ctx := context.Background()

	st := State{Current: "v0.27.4", Latest: "v0.27.5", NeedsUpdate: true}
	s.maybeNotifyAvailable(ctx, st)
	s.maybeNotifyAvailable(ctx, st)
	if len(em.events) != 1 {
		t.Fatalf("got %d events for one version, want 1", len(em.events))
	}
	if em.events[0].Type != notify.EventUpdateAvailable {
		t.Errorf("type = %q", em.events[0].Type)
	}

	st.Latest = "v0.27.6"
	s.maybeNotifyAvailable(ctx, st)
	if len(em.events) != 2 {
		t.Fatalf("a newer version should notify again, got %d events", len(em.events))
	}
}

func TestMaybeNotifyAvailable_SilentWhenUpToDate(t *testing.T) {
	t.Parallel()
	em := &recEmitter{}
	s := &Service{Notify: em, settings: memSettings{}}
	s.maybeNotifyAvailable(context.Background(), State{Current: "v0.27.5", Latest: "v0.27.5"})
	if len(em.events) != 0 {
		t.Fatalf("emitted %d events while up to date", len(em.events))
	}
}

func TestNotifyOutcome_OncePerRunAndNotStale(t *testing.T) {
	t.Parallel()
	em := &recEmitter{}
	s := &Service{Notify: em, settings: memSettings{}}
	ctx := context.Background()
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	started := now.Add(-10 * time.Minute)

	failed := UpdateStatus{Phase: "rolled-back", Message: "server never Ready", Started: started, Updated: now}
	s.notifyOutcome(ctx, failed, now)
	s.notifyOutcome(ctx, failed, now.Add(time.Minute))
	if len(em.events) != 1 || em.events[0].Type != notify.EventUpdateFailed {
		t.Fatalf("want one update.failed, got %+v", em.events)
	}

	partial := UpdateStatus{Phase: "done", Message: "upgraded to v1 with warnings: RBAC owed", Started: started.Add(time.Hour), Updated: now}
	s.notifyOutcome(ctx, partial, now)
	if len(em.events) != 2 || em.events[1].Type != notify.EventUpdatePartial {
		t.Fatalf("want update.partial, got %+v", em.events)
	}

	clean := UpdateStatus{Phase: "done", Message: "upgraded to v2", Started: started.Add(2 * time.Hour), Updated: now}
	s.notifyOutcome(ctx, clean, now)
	inFlight := UpdateStatus{Phase: "rolling-server", Started: started.Add(3 * time.Hour), Updated: now}
	s.notifyOutcome(ctx, inFlight, now)
	// A failure first seen long after it happened (boot after upgrade) is not replayed.
	stale := UpdateStatus{Phase: "failed", Started: now.Add(-48 * time.Hour), Updated: now.Add(-47 * time.Hour)}
	s.notifyOutcome(ctx, stale, now)
	if len(em.events) != 2 {
		t.Fatalf("clean / in-flight / stale outcomes must not notify, got %+v", em.events[2:])
	}
}

func TestNotifyRejected_OncePerVersion(t *testing.T) {
	t.Parallel()
	em := &recEmitter{}
	s := &Service{Notify: em, settings: memSettings{}}
	ctx := context.Background()
	s.notifyRejected(ctx, "v9.0.0", "signature does not match")
	s.notifyRejected(ctx, "v9.0.0", "signature does not match")
	if len(em.events) != 1 || em.events[0].Type != notify.EventUpdateRejected || em.events[0].Severity != "error" {
		t.Fatalf("want one update.rejected, got %+v", em.events)
	}
}

// A poll refused on verification records the tag so tick can raise
// update.rejected.
func TestTickNotifiesRejectedRelease(t *testing.T) {
	t.Setenv("KUSO_REQUIRE_SIGNATURES", "true")
	em := &recEmitter{}
	ghRelease := `{"tag_name":"v8.8.8","body":"n","assets":[]}`
	s := &Service{
		Repo: "sislelabs/kuso", Current: "v8.8.7", Notify: em, settings: memSettings{},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		client: &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResp(200, ghRelease), nil
		})},
	}
	s.tick(context.Background())
	if len(em.events) != 1 || em.events[0].Type != notify.EventUpdateRejected {
		t.Fatalf("want update.rejected for an unsigned release, got %+v", em.events)
	}
}

// GitHub failing to serve release.json.sig is not a tampered release, and
// must not use up the one announcement a real refusal gets.
func TestTick_SignatureDownloadFailureIsNotARefusal(t *testing.T) {
	t.Parallel()
	em, sigCode := &recEmitter{}, http.StatusServiceUnavailable
	s := &Service{Repo: "sislelabs/kuso", Current: "v0.60.0", Notify: em, settings: memSettings{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.client = &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/release.json":
			return jsonResp(200, `{"version":"v0.61.0"}`), nil
		case "/release.json.sig":
			return jsonResp(sigCode, "bm90IGEgc2lnbmF0dXJl"), nil
		}
		return jsonResp(200, `{"tag_name":"v0.61.0","assets":[{"name":"release.json","browser_download_url":"https://x/release.json"},{"name":"release.json.sig","browser_download_url":"https://x/release.json.sig"}]}`), nil
	})}
	s.tick(context.Background())
	if len(em.events) != 0 {
		t.Fatalf("a failed download was announced: %+v", em.events)
	}
	if s.State().LastCheckError == "" {
		t.Error("the failed check left no error")
	}
	sigCode = 200
	s.tick(context.Background())
	if len(em.events) != 1 || em.events[0].Type != notify.EventUpdateRejected {
		t.Fatalf("a signature that does not match: %+v, want one refusal", em.events)
	}
}
