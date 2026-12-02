package verdict

import (
	"encoding/json"
	"fmt"
	"strings"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

// Event is the notification for a decided verdict.
func Event(e Env, v db.DeployVerdict) notify.Event {
	ev := notify.Event{
		Project: e.Project, Service: e.Service, Env: e.Group,
		URL:   notify.ServiceLink(e.Project, e.Service, "deployments", e.Group),
		Links: []notify.EventLink{{Label: "Deployments", URL: notify.ServiceLink(e.Project, e.Service, "deployments", e.Group)}},
	}
	scope := notify.Scope(e.Project, e.Service, e.Group)
	what := label(v.Build, v.Image)
	switch v.State {
	case StateRegressed:
		ev.Type, ev.Severity = notify.EventDeployRegressed, "warn"
		if e.Group == "production" {
			ev.Severity = "error"
		}
		ev.Title = "✗ Regressed · " + scope
		lines := []string{fmt.Sprintf("%s regressed: %s.", strings.ToUpper(what[:1])+what[1:], v.Summary)}
		switch v.Guard {
		case GuardReverted:
			ev.Title = "↩ Regressed, went back · " + scope
			lines = append(lines, "kuso "+v.GuardDetail+".")
		case GuardHeld, GuardRevertFailed:
			lines = append(lines, "Not reverted: "+v.GuardDetail+".")
		default:
			lines = append(lines, "Go back with: "+RollbackCommand(e.Project, e.Service, e.Group, v.Image != v.PreviousImage))
		}
		ev.Description = strings.Join(lines, "\n")
		var evidence []Evidence
		_ = json.Unmarshal(v.Evidence, &evidence)
		for _, x := range evidence {
			if x.Regressed {
				ev.Fields = append(ev.Fields, notify.EventField{Name: evidenceLabel(x.Kind), Value: x.Summary})
			}
		}
	case StateHealthy:
		ev.Type, ev.Severity = notify.EventDeployVerified, "info"
		ev.Title = "✓ Healthy · " + scope
		ev.Description = fmt.Sprintf("%s: %s.", what, v.Summary)
	default:
		ev.Type, ev.Severity = notify.EventDeployVerified, "info"
		ev.Title = "· Not enough traffic to judge · " + scope
		ev.Description = fmt.Sprintf("%s: %s.", what, v.Summary)
	}
	ev.Body = ev.Description
	return ev
}

func (w *Watcher) notify(e Env, v db.DeployVerdict) {
	if w.Notify == nil {
		return
	}
	w.Notify.Emit(Event(e, v))
}

func evidenceLabel(kind string) string {
	switch kind {
	case KindCheckFailed:
		return "Check failed"
	case KindRestarts:
		return "Restarts"
	case KindNotReady:
		return "Not ready"
	case KindNewErrors:
		return "New errors"
	case KindErrorRate:
		return "5xx rate"
	case KindLatency:
		return "Latency"
	}
	return "Finding"
}
