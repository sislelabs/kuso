package updater

import (
	"context"
	"strings"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

// EventEmitter is the slice of notify.Dispatcher the updater needs.
type EventEmitter interface {
	EmitDurable(notify.Event) error
	OpenEvents(ctx context.Context, types ...notify.EventType) ([]db.NotificationEvent, error)
	CloseRows(e notify.Event, rows []db.NotificationEvent) error
}

type settingStore interface {
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value, updatedBy string) error
}

// notifiedVersionKey records the last version an update.available event
// went out for, in the Setting kv so restarts and leader changes don't
// re-announce the same release.
const notifiedVersionKey = "updater.updateAvailable.notifiedVersion"

const updatesURL = "/settings/updates"

func (s *Service) settingStore() settingStore {
	if s.settings != nil {
		return s.settings
	}
	if s.DB != nil {
		return s.DB
	}
	return nil
}

// announced reports whether value was already announced under key. One that
// can't be read counts: a database that is down must not cost an event per
// poll.
func (s *Service) announced(ctx context.Context, store settingStore, key, value string) bool {
	if v, ok := s.told.Load(key); ok && v == value {
		return true
	}
	last, err := store.GetSetting(ctx, key)
	return err != nil || last == value
}

// announce records value under key only once e was taken, so a failed write
// is tried again on the next poll. told keeps a setting that can't be written
// from turning into an event per poll.
func (s *Service) announce(ctx context.Context, store settingStore, key, value string, e notify.Event) {
	if err := s.Notify.EmitDurable(e); err != nil {
		if s.Logger != nil {
			s.Logger.Warn("updater: notify", "type", e.Type, "err", err)
		}
		return
	}
	s.recordAnnounced(ctx, store, key, value)
}

func (s *Service) recordAnnounced(ctx context.Context, store settingStore, key, value string) {
	s.told.Store(key, value)
	if err := store.SetSetting(ctx, key, value, "updater"); err != nil && s.Logger != nil {
		s.Logger.Warn("updater: record announced", "key", key, "err", err)
	}
}

// maybeNotifyAvailable emits update.available at most once per version.
func (s *Service) maybeNotifyAvailable(ctx context.Context, st State) {
	store := s.settingStore()
	if s.Notify == nil || store == nil || !st.NeedsUpdate || st.Latest == "" {
		return
	}
	if s.announced(ctx, store, notifiedVersionKey, st.Latest) {
		return
	}
	body := "kuso " + st.Latest + " is available (running " + st.Current + "). Nothing installs until an admin presses Update."
	if reason := s.minServerBlock(st.Manifest); reason != "" {
		body += "\n" + reason
	} else if st.Manifest != nil && st.Manifest.Breaking {
		body += "\nThis release is marked breaking — read the notes first."
	}
	s.announce(ctx, store, notifiedVersionKey, st.Latest, notify.Event{
		Type:        notify.EventUpdateAvailable,
		Title:       "kuso " + st.Latest + " available",
		Description: body,
		Body:        body,
		URL:         updatesURL,
		Severity:    "info",
		Links:       []notify.EventLink{{Label: "Updates", URL: updatesURL}},
	})
}

// closeUpdates closes, without a message, what was said about updates and is
// settled: nothing is left to install, or a later run ended clean.
func (s *Service) closeUpdates(ctx context.Context, st State, run UpdateStatus) {
	if s.Notify == nil {
		return
	}
	// A failed or refused poll leaves the last good answer in place: it says
	// nothing about the release that was refused.
	upToDate := st.Latest != "" && !st.NeedsUpdate && st.LastCheckError == ""
	clean := run.Phase == "done" && !strings.Contains(run.Message, "with warnings")
	if !upToDate && !clean {
		return
	}
	open, err := s.Notify.OpenEvents(ctx, notify.EventUpdateAvailable, notify.EventUpdateRejected, notify.EventUpdateFailed, notify.EventUpdatePartial)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Warn("updater: list open events", "err", err)
		}
		return
	}
	var over []db.NotificationEvent
	for _, o := range open {
		cleanSince := clean && run.Updated.After(o.CreatedAt)
		switch notify.EventType(o.Type) {
		case notify.EventUpdatePartial: // its manual steps are owed until then
			if cleanSince {
				over = append(over, o)
			}
		case notify.EventUpdateFailed:
			if upToDate || cleanSince {
				over = append(over, o)
			}
		default:
			if upToDate {
				over = append(over, o)
			}
		}
	}
	title, why := "✓ kuso update finished", "Running "+st.Current+"."
	if upToDate {
		title = "✓ kuso is up to date"
	}
	if err := s.Notify.CloseRows(notify.Event{
		Type: notify.EventUpdateAvailable, Title: title, Description: why, Body: why, URL: updatesURL,
		Extra: map[string]string{"state": "resolved"},
	}, over); err != nil && s.Logger != nil {
		s.Logger.Warn("updater: close events", "err", err)
	}
}

// Setting keys deduping the outcome / rejection events across restarts
// and leader changes.
const (
	notifiedOutcomeKey  = "updater.outcome.notifiedRun"
	notifiedRejectedKey = "updater.rejected.notifiedVersion"
)

// outcomeMaxAge: a terminal status older than this when first seen (a
// server that just gained this check, a restored DB) is recorded but not
// announced, so an upgrade never replays a months-old failure.
const outcomeMaxAge = 2 * time.Hour

// outcomeEvent maps a terminal updater status to the event it raises, or
// "" for a clean success / a phase still in progress.
func outcomeEvent(st UpdateStatus) (notify.EventType, string) {
	switch st.Phase {
	case "failed", "rolled-back", "rollback-failed":
		return notify.EventUpdateFailed, "error"
	case "done":
		if strings.Contains(st.Message, "with warnings") {
			return notify.EventUpdatePartial, "warn"
		}
	}
	return "", ""
}

// checkUpdateOutcome emits update.failed / update.partial once per
// updater run, read from the status ConfigMap the Job writes.
func (s *Service) checkUpdateOutcome(ctx context.Context) {
	if s.Notify == nil || s.Kube == nil {
		return
	}
	if err := s.giveUpUnstartedUpdate(ctx); err != nil && s.Logger != nil {
		s.Logger.Warn("updater: give up an update that can't start", "err", err)
	}
	st, ok := s.Status(ctx)
	if ok {
		s.notifyOutcome(ctx, st, time.Now())
	}
	s.closeUpdates(ctx, s.State(), st)
}

func (s *Service) notifyOutcome(ctx context.Context, st UpdateStatus, now time.Time) {
	store := s.settingStore()
	if s.Notify == nil || store == nil || !terminalPhase(st.Phase) {
		return
	}
	run := st.Started.UTC().Format(time.RFC3339) + " " + st.Phase
	if s.announced(ctx, store, notifiedOutcomeKey, run) {
		return
	}
	typ, sev := outcomeEvent(st)
	if typ == "" || (!st.Updated.IsZero() && now.Sub(st.Updated) > outcomeMaxAge) {
		s.recordAnnounced(ctx, store, notifiedOutcomeKey, run)
		return
	}
	title := "kuso update failed"
	if st.Phase == "rolled-back" {
		title = "kuso update rolled back"
	}
	if typ == notify.EventUpdatePartial {
		title = "kuso update finished with manual steps owed"
	}
	s.announce(ctx, store, notifiedOutcomeKey, run, notify.Event{
		Type:        typ,
		Title:       title,
		Description: st.Message,
		Body:        st.Message,
		URL:         updatesURL,
		Severity:    sev,
		Links:       []notify.EventLink{{Label: "Updates", URL: updatesURL}},
	})
}

// notifyRejected emits update.rejected once per release that failed
// signature / digest verification.
func (s *Service) notifyRejected(ctx context.Context, tag, reason string) {
	store := s.settingStore()
	if s.Notify == nil || store == nil || tag == "" {
		return
	}
	if s.announced(ctx, store, notifiedRejectedKey, tag) {
		return
	}
	body := "kuso " + tag + " was refused: " + reason + ". Nothing was installed. A release that fails verification may have been tampered with; check the release on GitHub before overriding anything."
	s.announce(ctx, store, notifiedRejectedKey, tag, notify.Event{
		Type:        notify.EventUpdateRejected,
		Title:       "kuso " + tag + " failed verification",
		Description: body,
		Body:        body,
		URL:         updatesURL,
		Severity:    "error",
		Links:       []notify.EventLink{{Label: "Updates", URL: updatesURL}},
	})
}
