package alerts

import (
	"context"
	"slices"
	"strings"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

// logQuietFor: a log_match rule reports something that happened, so its
// event ends once it hasn't happened again for this long.
const logQuietFor = 24 * time.Hour

// closeStaleRows closes, without a message, the open alerts no all-clear is
// coming for: their rule was deleted, turned off or pointed elsewhere, their
// target stopped firing unrecorded, or a rule that only ever fires (node_*,
// log_match) went quiet. rules must be newer than the last evaluation.
func (e *Engine) closeStaleRows(ctx context.Context, rules []db.AlertRule, now time.Time) {
	rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	open, err := e.Notify.OpenEvents(rctx, notify.EventAlertFired)
	if err != nil {
		e.Logger.Warn("alerts: list open alerts", "err", err)
		return
	}
	byID := make(map[string]*db.AlertRule, len(rules))
	for i := range rules {
		byID[rules[i].ID] = &rules[i]
	}
	type closing struct {
		event notify.Event
		rows  []db.NotificationEvent
	}
	stale := map[string]*closing{}
	for _, row := range open {
		id := row.Extra["rule_id"]
		if id == "" || !db.IsAlertKind(row.Extra["kind"]) {
			continue // kuso's own alerts close themselves
		}
		why := e.staleReason(row, byID[id], now)
		if why == "" {
			continue
		}
		key := id + "|" + why
		if stale[key] == nil {
			// Without targets, a partial all-clear ends only the rows it names.
			extra := map[string]string{"rule_id": id, "kind": row.Extra["kind"], "partial": "true"}
			if row.Project != "" {
				extra["project"] = row.Project
			}
			if row.Service != "" {
				extra["service"] = row.Service
			}
			_, name, _ := strings.Cut(row.Title, "Alert · ") // rule and scope
			ev := notify.AlertResolved(name, why, extra)
			ev.Title = "✓ Resolved · " + name
			stale[key] = &closing{event: ev}
		}
		stale[key].rows = append(stale[key].rows, row)
	}
	for _, c := range stale {
		if err := e.Notify.CloseRows(c.event, c.rows); err != nil {
			e.Logger.Warn("alerts: close stale alerts", "err", err)
		}
	}
}

// staleReason says why row is over, "" while it isn't.
func (e *Engine) staleReason(row db.NotificationEvent, r *db.AlertRule, now time.Time) string {
	switch {
	case r == nil:
		return "The rule was deleted."
	case !r.Enabled:
		return "The rule was turned off."
	case row.Extra["kind"] != r.Kind || row.Project != r.Project || row.Service != r.Service:
		return "The rule now watches something else."
	}
	if db.IsEpisodicAlertKind(r.Kind) {
		targets := row.Extra["targets"]
		if r.FiringSince != nil && (targets == "" || slices.ContainsFunc(strings.Split(targets, ","), func(t string) bool {
			return slices.Contains(r.FiringTargets, t)
		})) {
			return ""
		}
		return "Back to normal."
	}
	last := row.CreatedAt
	if r.LastFiredAt != nil && r.LastFiredAt.After(last) {
		last = *r.LastFiredAt
	}
	quiet := time.Duration(r.ThrottleSeconds)*time.Second + ruleWindow(r)
	if r.Kind == db.AlertKindLogMatch {
		quiet += logQuietFor
	}
	e.mu.Lock()
	_, failing := e.ruleFails[r.ID]
	e.mu.Unlock()
	// Until a rule has been evaluated, silence may only mean kuso was down.
	if failing || !e.evaluated || now.Sub(last) <= quiet+3*tickInterval {
		return ""
	}
	return "It hasn't fired again."
}
