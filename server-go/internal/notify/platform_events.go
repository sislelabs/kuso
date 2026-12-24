package notify

import (
	"fmt"
	"strings"
	"time"
)

// platformURL is where every platform card points: the page lists each
// component and what is wrong with it.
const platformURL = "/settings/health"

func platformLinks() []EventLink { return []EventLink{{Label: "Health", URL: platformURL}} }

// nextStep is the command to run from a card, as its own line.
func nextStep(cmd string) string { return "\nNext: `" + cmd + "`" }

// PlatformUnhealthy: a kuso platform workload (Traefik, buildkitd, the
// registry, the operator, ...) has been crashlooping or without a ready
// pod past the watcher's grace period.
func PlatformUnhealthy(component, namespace, reason string, since time.Time) Event {
	e := Event{
		Type:        EventPlatformUnhealthy,
		Severity:    "error",
		Title:       "✗ Platform · " + component + " unhealthy",
		Description: reason,
		Body:        reason,
		URL:         platformURL,
		Links:       platformLinks(),
		Fields: []EventField{
			{Name: "Component", Value: "`" + namespace + "/" + component + "`", Inline: true},
		},
		Extra: map[string]string{"component": component, "namespace": namespace},
	}
	if tok := TimeToken(since); tok != "" {
		e.Fields = append(e.Fields, EventField{Name: "Since", Value: "since " + tok, Inline: true})
	}
	return e
}

// PlatformRecovered closes a PlatformUnhealthy, IngressDown or
// AlertEngineDegraded episode. component names what recovered.
func PlatformRecovered(component string, downFor time.Duration) Event {
	desc := component + " is healthy again"
	if downFor > 0 {
		desc += " after " + formatShortDuration(downFor)
	}
	return Event{
		Type:        EventPlatformRecovered,
		Severity:    "info",
		Title:       "✓ Platform · " + component + " recovered",
		Description: desc,
		Body:        desc,
		URL:         platformURL,
		DurationMs:  downFor.Milliseconds(),
		Extra:       map[string]string{"component": component},
	}
}

// IngressDown: the public ingress path stopped working. source says
// which signal saw it ("probe through Traefik", "traffic stopped").
func IngressDown(source, detail string) Event {
	return Event{
		Type:        EventIngressDown,
		Severity:    "error",
		Title:       "✗ Ingress down · " + source,
		Description: detail + nextStep("kuso get events --namespace traefik"),
		Body:        detail,
		URL:         platformURL,
		Links:       platformLinks(),
		Extra:       map[string]string{"source": source},
	}
}

// AlertEngineDegraded: the alert rule engine can't reach Prometheus, so
// the HTTP error-rate / latency / traffic rules are blind.
func AlertEngineDegraded(failures int, lastErr string) Event {
	desc := fmt.Sprintf("Prometheus queries failed %d checks in a row; HTTP alert rules are not being evaluated. Last error: %s", failures, lastErr)
	return Event{
		Type:        EventAlertEngineDown,
		Severity:    "error",
		Title:       "✗ Alert engine degraded · Prometheus unreachable",
		Description: desc + nextStep("kuso get events"),
		Body:        desc,
		URL:         platformURL,
		Links:       platformLinks(),
	}
}

// AlertRulesFailing: alert rules that can't be evaluated, so they can't
// fire. source tells it apart from the Prometheus outage above.
func AlertRulesFailing(rules []string, failures int, lastErr string) Event {
	desc := fmt.Sprintf("%s failed %d checks in a row and cannot fire: %s. Last error: %s",
		Plural(len(rules), "alert rule"), failures, strings.Join(rules, ", "), lastErr)
	return Event{
		Type:        EventAlertEngineDown,
		Severity:    "error",
		Title:       "✗ Alert engine degraded · rules not evaluated",
		Description: desc,
		Body:        desc,
		URL:         "/settings/alerts",
		Links:       []EventLink{{Label: "Alert rules", URL: "/settings/alerts"}},
		Extra:       map[string]string{"source": "rules"},
	}
}

// ProductionRule: from this release on, editors need project admin to change
// production. who lists them with their projects.
func ProductionRule(who []string) Event {
	desc := "Project editors now deploy production but no longer change its configuration; that needs the project admin role. Affected: " +
		strings.Join(who, "; ") + ". Make them project admin, or allow it for everyone: kuso instance-config production-access set editorsMayEditProduction=true"
	return Event{
		Type:        EventProductionRule,
		Severity:    "info",
		Title:       "Editors can no longer change production",
		Description: desc,
		Body:        desc,
		URL:         "/settings/production-access",
	}
}
