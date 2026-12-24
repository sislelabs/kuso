package notify

import (
	"context"
	"slices"

	"kuso/server/internal/db"
)

// alwaysSend are the events that mean kuso itself needs a person: the
// platform or its ingress broke, a production deploy regressed, an update
// or a deploy was refused. A channel with a hand-picked event list was
// usually picked before some of these existed, so they reach it anyway
// unless it opted out (ConfigSkipCritical) or is limited to some projects.
var alwaysSend = map[EventType]bool{
	EventPlatformUnhealthy: true,
	EventPlatformRecovered: true,
	EventIngressDown:       true,
	EventAlertEngineDown:   true,
	EventDeployRegressed:   true,
	EventUpdateFailed:      true,
	EventUpdatePartial:     true,
	EventUpdateRejected:    true,
	EventDeployBlocked:     true,
}

// closers maps a problem to the event that ends it. A channel that lists
// the problem also gets its end; otherwise the channel shows it as open
// forever.
var closers = map[EventType]EventType{
	EventPodCrashed:        EventPodRecovered,
	EventAddonCrashed:      EventAddonRecovered,
	EventUptimeDown:        EventUptimeRecovered,
	EventNodeUnreachable:   EventNodeRecovered,
	EventBackupFailed:      EventBackupOK,
	EventPlatformUnhealthy: EventPlatformRecovered,
	EventIngressDown:       EventPlatformRecovered,
	EventAlertEngineDown:   EventPlatformRecovered,
}

// bellOnly are routine events that stay in the dashboard's feed whatever
// a channel lists: a superseded build and a merged bump need no one.
var bellOnly = map[EventType]bool{
	EventBuildSuperseded: true,
	EventDepsMerged:      true,
}

// ConfigSkipCritical is the channel config key that turns alwaysSend off.
// Absent means on, so channels made before the key existed have it on.
const ConfigSkipCritical = "skipCritical"

// CatalogueEntry is a catalogue row plus how it is routed without being
// ticked, so the settings page can show what a custom list really gets.
type CatalogueEntry struct {
	EventTypeInfo
	AlwaysSent bool      `json:"alwaysSent,omitempty"`
	ClosedBy   EventType `json:"closedBy,omitempty"`
}

// Catalogue is EventCatalogue with its routing.
func Catalogue() []CatalogueEntry {
	out := make([]CatalogueEntry, len(EventCatalogue))
	for i, c := range EventCatalogue {
		out[i] = CatalogueEntry{EventTypeInfo: c, AlwaysSent: alwaysSend[c.Type], ClosedBy: closers[c.Type]}
	}
	return out
}

// channelAdmits reports whether channel n should get e.
func channelAdmits(n db.Notification, e Event) bool {
	if !n.Enabled || !deliverableChannel(n.Type) || bellOnly[e.Type] || e.Audience == AudienceFeedOnly {
		return false
	}
	scoped := len(n.Pipelines) > 0
	switch e.Audience {
	case AudienceUnscoped:
		if scoped {
			return false
		}
	case AudienceScoped:
		if !scoped {
			return false
		}
	}
	return projectMatches(e.Project, n.Pipelines) && wantsType(n, e.Type)
}

func wantsType(n db.Notification, t EventType) bool {
	if eventMatches(string(t), n.Events) {
		return true
	}
	for _, listed := range n.Events {
		if closers[EventType(listed)] == t {
			return true
		}
	}
	skip, _ := n.Config[ConfigSkipCritical].(bool)
	return alwaysSend[t] && len(n.Pipelines) == 0 && !skip
}

// bypassesMute: an error-severity alert reaches channels even from a muted
// project. A mute silences deploy chatter, but a rule the team marked
// error is a page, and swallowing it turns "stop pinging us" into "never
// learn prod is down". Its all-clear follows it (Extra["severity"] is the
// severity it fired with), or the channel shows it open forever.
func bypassesMute(e Event) bool {
	if e.Type != EventAlertFired {
		return false
	}
	return e.Severity == "error" || isResolvedAlert(e) && normalizeSeverity(e.Extra["severity"]) == "error"
}

// OpenEvents lists the events of these types that still need attention.
func (d *Dispatcher) OpenEvents(ctx context.Context, types ...EventType) ([]db.NotificationEvent, error) {
	if d == nil || d.db == nil {
		return nil, nil
	}
	names := make([]string, len(types))
	for i, t := range types {
		names[i] = string(t)
	}
	// A row still waiting to be written is open too.
	if err := d.flushOwed(ctx); err != nil {
		return nil, err
	}
	return d.db.ListOpenNotificationEvents(ctx, names)
}

// EmitIfOpen puts e in the dashboard's feed, and in no channel, when a
// problem of type opener that e ends is still open. It is for good news
// nobody waits for unless something was wrong: a green build check, a
// backup that worked.
func (d *Dispatcher) EmitIfOpen(ctx context.Context, opener EventType, ends func(db.NotificationEvent) bool, e Event) error {
	open, err := d.OpenEvents(ctx, opener)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(open, ends) {
		e.Audience = AudienceFeedOnly
		return d.EmitDurable(e)
	}
	return nil
}
