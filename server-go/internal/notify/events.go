package notify

// events.go: constructors for the events notify owns end to end
// (crashes, recovery, nodes, runs, alerts). Title grammar everywhere:
//
//	<glyph> <What> · <project>/<service> → <env>
//
// glyphs: ✓ ok · ✗ failure · ⚠ warning · ⊘ stopped · ▶ started.

import (
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"kuso/server/internal/failures"
	"kuso/server/internal/podreason"
	cmdredact "kuso/server/internal/redact"
)

// Scope renders "<project>/<service> → <env>", dropping empty parts.
func Scope(project, service, env string) string {
	s := project
	if service != "" {
		if s != "" {
			s += "/"
		}
		s += service
	}
	if env != "" {
		s += " → " + env
	}
	return s
}

// EnvSeverity maps a failure's severity by environment: production (or
// an unknown env) keeps sev; any other env is capped at warn. The
// default @here goes to error-severity events, and a broken PR preview
// paging the whole channel trained people to mute it.
func EnvSeverity(env, sev string) string {
	if env == "" || env == "production" {
		return sev
	}
	if normalizeSeverity(sev) == "error" {
		return "warn"
	}
	return sev
}

// ServiceLink is the in-app service overlay path, optionally pinned to
// a tab and an env group. "" without project + service.
func ServiceLink(project, service, tab, env string) string {
	u := serviceURL(project, service)
	if u == "" {
		return ""
	}
	q := url.Values{}
	if tab != "" {
		q.Set("tab", tab)
	}
	if env != "" {
		q.Set("env", env)
	}
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return u
}

// BuildLink opens one build in the service's deployments.
func BuildLink(project, service, build string) string {
	u := ServiceLink(project, service, "deployments", "")
	if u == "" || build == "" {
		return u
	}
	return u + "&build=" + url.QueryEscape(build)
}

// PodCrash describes one crash episode for PodCrashed.
type PodCrash struct {
	Project, Service, Env string
	Pod, Reason, LogTail  string
	Restarts              int
	// Since is when the episode started (first observed); zero = unknown.
	Since          time.Time
	Classification *failures.Classification
	// PreviousServing: an older pod of the env is still Ready, so a pod
	// that can't pull or start is a stuck rollout, not an outage.
	PreviousServing bool
}

// crashHeadline names what the pods are doing. Only a container that
// starts and dies is "Crashing"; one that never started can't have.
func crashHeadline(reason string, previousServing bool) string {
	kind := podreason.WaitingKind(strings.TrimPrefix(reason, "init:"))
	switch {
	case kind != podreason.KindImagePull && kind != podreason.KindConfig:
		return "Crashing"
	case previousServing:
		return "Rollout stuck"
	case kind == podreason.KindConfig:
		return "Can't start"
	}
	return "Image pull failed"
}

// crashFacts: the kubelet reason and restart count as card facts.
func crashFacts(reason string, restarts int) []EventField {
	var fields []EventField
	if reason != "" {
		fields = append(fields, EventField{Name: "Reason", Value: "`" + reason + "`", Inline: true})
	}
	if restarts > 0 {
		fields = append(fields, EventField{Name: "Restarts", Value: Plural(restarts, "restart"), Inline: true})
	}
	return fields
}

// Plural renders "1 restart" / "5 restarts".
func Plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// PodCrashed: a service's pods are crashlooping / can't pull / can't
// start. Production crashes are error severity (default @here); other
// envs are warn. The classifier's diagnosis renders on the card.
func PodCrashed(c PodCrash) Event {
	// The classifier doesn't know the service, so its fix commands carry
	// <project> <service> placeholders; fill them so the card's command
	// can be pasted as-is. Copy first: the caller owns the classification.
	if cl := c.Classification; cl != nil && cl.Remediation != nil && c.Project != "" && c.Service != "" {
		rem := *cl.Remediation
		rem.Fix = strings.ReplaceAll(rem.Fix, "<project> <service>", c.Project+" "+c.Service)
		cp := *cl
		cp.Remediation = &rem
		c.Classification = &cp
	}
	fields := crashFacts(c.Reason, c.Restarts)
	if tok := TimeToken(c.Since); tok != "" {
		fields = append(fields, EventField{Name: "Since", Value: "since " + tok, Inline: true})
	}
	link := serviceURL(c.Project, c.Service)
	if link != "" && c.Classification != nil && c.Classification.Tab != "" {
		link += "?tab=" + string(c.Classification.Tab) + "&kind=" + string(c.Classification.Kind)
		if c.Classification.LineNum > 0 {
			link += "&highlight=" + strconv.Itoa(c.Classification.LineNum)
		}
	}
	if link != "" && c.Env != "" {
		sep := "?"
		if strings.Contains(link, "?") {
			sep = "&"
		}
		link += sep + "env=" + url.QueryEscape(c.Env)
	}
	return Event{
		Type:           EventPodCrashed,
		Title:          "✗ " + crashHeadline(c.Reason, c.PreviousServing) + " · " + Scope(c.Project, c.Service, c.Env),
		LogTail:        c.LogTail,
		Body:           c.Reason, // raw-webhook consumers
		Project:        c.Project,
		Service:        c.Service,
		Env:            c.Env,
		URL:            link,
		Severity:       EnvSeverity(c.Env, "error"),
		Extra:          map[string]string{"pod": c.Pod},
		Fields:         fields,
		Classification: c.Classification,
		Links: []EventLink{
			{Label: "Logs", URL: ServiceLink(c.Project, c.Service, "logs", c.Env)},
		},
	}
}

// PodRecovered closes a pod.crashed episode once the env has stayed
// healthy for the watcher's stability window. down is the episode
// length (first crash → healthy); 0 = unknown.
func PodRecovered(project, service, env string, down time.Duration) Event {
	desc := "Healthy again"
	if down > 0 {
		desc = "Healthy again after " + formatShortDuration(down)
	}
	return Event{
		Type:        EventPodRecovered,
		Title:       "✓ Recovered · " + Scope(project, service, env),
		Description: desc,
		Body:        desc,
		Project:     project,
		Service:     service,
		Env:         env,
		URL:         ServiceLink(project, service, "", env),
		Severity:    "info",
	}
}

// AddonCrashed: a managed addon's pod is crashlooping. Every service
// mounting the addon's conn secret loses its datastore, so it's error
// severity regardless of env.
func AddonCrashed(project, addon, addonKind, podName, reason, logTail string, restarts int) Event {
	name := addon
	if addonKind != "" {
		name += " (" + addonKind + ")"
	}
	fields := crashFacts(reason, restarts)
	return Event{
		Type:     EventAddonCrashed,
		Title:    "✗ Addon crashing · " + Scope(project, name, ""),
		LogTail:  logTail,
		Body:     reason,
		Project:  project,
		URL:      projectURL(project), // the addon node lives on the canvas
		Severity: "error",
		Extra:    map[string]string{"pod": podName, "addon": addon, "addonKind": addonKind},
		Fields:   fields,
		Links:    []EventLink{{Label: "Project", URL: projectURL(project)}},
	}
}

// AddonRecovered closes an AddonCrashed episode once the addon has stayed
// healthy for the watcher's stability window.
func AddonRecovered(project, addon string, down time.Duration) Event {
	desc := "Healthy again"
	if down > 0 {
		desc = "Healthy again after " + formatShortDuration(down)
	}
	return Event{
		Type:        EventAddonRecovered,
		Title:       "✓ Addon recovered · " + Scope(project, addon, ""),
		Description: desc,
		Body:        desc,
		Project:     project,
		URL:         projectURL(project),
		Severity:    "info",
		Extra:       map[string]string{"addon": addon},
	}
}

// ProblemsOver closes crash events whose end nobody saw.
func ProblemsOver(project, service, env, why string) Event {
	return Event{
		Type:        EventPodRecovered,
		Title:       "✓ No longer crashing · " + Scope(project, service, env),
		Description: why,
		Body:        why,
		Project:     project,
		URL:         projectURL(project),
		Severity:    "info",
	}
}

// SubjectsRemoved closes the events about things that no longer exist.
func SubjectsRemoved(project string, names []string) Event {
	why := strings.Join(names, ", ") + " no longer exist"
	if len(names) == 1 {
		why += "s"
	}
	why += ". The open problems are closed with it."
	if len(names) > 1 {
		why = strings.TrimSuffix(why, "it.") + "them."
	}
	return Event{
		Type:        EventPodRecovered,
		Title:       "◼ Removed · " + project,
		Description: why,
		Body:        why,
		Project:     project,
		Severity:    "info",
	}
}

// NodeUnreachable: a node has been NotReady past nodewatch's threshold
// and was auto-cordoned. downFor is how long it's been NotReady at emit
// time; affectedPods is 0 when unknown.
func NodeUnreachable(node, reason string, downFor time.Duration, affectedPods int) Event {
	desc := "NotReady — auto-cordoned, new pods won't schedule here."
	if downFor > 0 {
		desc = "NotReady since " + TimeToken(time.Now().Add(-downFor)) + " — auto-cordoned, new pods won't schedule here."
	}
	var fields []EventField
	if reason != "" {
		fields = append(fields, EventField{Name: "Reason", Value: "`" + reason + "`", Inline: true})
	}
	if affectedPods > 0 {
		fields = append(fields, EventField{Name: "Pods on node", Value: Plural(affectedPods, "pod") + " on it", Inline: true})
	}
	return Event{
		Type:        EventNodeUnreachable,
		Title:       "✗ Node unreachable · " + node,
		Description: desc,
		Body:        reason,
		URL:         "/settings/nodes",
		Severity:    "error",
		Extra:       map[string]string{"node": node},
		Fields:      fields,
		Links:       []EventLink{{Label: "Nodes", URL: "/settings/nodes"}},
	}
}

// NodeRemoved ends the events of a node that is no longer in the cluster.
func NodeRemoved(node string) Event {
	desc := "No longer part of the cluster"
	return Event{
		Type:        EventNodeRecovered,
		Title:       "◼ Node removed · " + node,
		Description: desc,
		Body:        desc,
		URL:         "/settings/nodes",
		Severity:    "info",
		Extra:       map[string]string{"node": node},
		Links:       []EventLink{{Label: "Nodes", URL: "/settings/nodes"}},
	}
}

// NodeRecovered: a node nodewatch cordoned is Ready again and was
// uncordoned. downFor is the total outage (0 = unknown).
func NodeRecovered(node string, downFor time.Duration) Event {
	desc := "Ready again — uncordoned"
	if downFor > 0 {
		desc = "Ready again after " + formatShortDuration(downFor) + " — uncordoned"
	}
	return Event{
		Type:        EventNodeRecovered,
		Title:       "✓ Node recovered · " + node,
		Description: desc,
		Body:        desc,
		URL:         "/settings/nodes",
		Severity:    "info",
		Extra:       map[string]string{"node": node},
	}
}

// runByField names who started the run; "system" for crons and release hooks.
func runByField(triggeredByUser string) EventField {
	by := triggeredByUser
	if by == "" {
		by = "system"
	}
	return EventField{Name: "By", Value: "by " + by, Inline: true}
}

func runCommand(command []string) string {
	cmd := strings.Join(cmdredact.Argv(command), " ")
	if len(cmd) > 200 {
		cmd = strings.ToValidUTF8(cmd[:200], "") + "…"
	}
	return "`" + cmd + "`"
}

// runExtra lets a good run close the failed one of the same command.
func runExtra(command []string) map[string]string {
	if len(command) == 0 {
		return nil
	}
	return map[string]string{"command": strings.Trim(runCommand(command), "`")}
}

func runFields(runName, triggeredByUser string, durationMs int64) []EventField {
	fields := []EventField{{Name: "Run", Value: "`" + runName + "`", Inline: true}, runByField(triggeredByUser)}
	if durationMs > 0 {
		fields = append(fields, EventField{
			Name: "Took", Value: formatShortDuration(time.Duration(durationMs) * time.Millisecond), Inline: true,
		})
	}
	return fields
}

// SandboxExpired: the runs poller deleted a sandbox at its expiry.
func SandboxExpired(project, service, env, name, createdBy string) Event {
	fields := []EventField{{Name: "Sandbox", Value: "`" + name + "`", Inline: true}}
	if createdBy != "" {
		fields = append(fields, EventField{Name: "Created by", Value: createdBy, Inline: true})
	}
	return Event{
		Type:        EventSandboxExpired,
		Title:       "⌛ Sandbox expired · " + Scope(project, service, env),
		Description: "Its pod and workspace are gone. Extend a sandbox before it expires with kuso sandbox extend.",
		Project:     project,
		Service:     service,
		Env:         env,
		URL:         projectURL(project) + "/settings#sandboxes",
		Severity:    "info",
		Fields:      fields,
	}
}

// IdlePreview describes a preview or branch env the idle reclaim acts on.
type IdlePreview struct {
	Project string
	// Env is the env group ("preview-pr-12", "preview-br-agent-x").
	Env string
	// What names it for people: "PR #12", "branch agent/x".
	What string
	// Envs are the env CRs (one per service).
	Envs     []string
	IdleDays int
	// At is when it will be (or was) removed.
	At time.Time
}

func (p IdlePreview) fields() []EventField {
	return []EventField{
		{Name: "Environments", Value: "`" + strings.Join(p.Envs, "`, `") + "`"},
		{Name: "No push for", Value: Plural(p.IdleDays, "day"), Inline: true},
	}
}

// PreviewReclaimSoon: an idle preview is removed in about a day unless
// something is pushed to it.
func PreviewReclaimSoon(p IdlePreview) Event {
	desc := "Push to " + p.What + " to keep it. Otherwise it and its databases are deleted"
	if tok := TimeToken(p.At); tok != "" {
		desc += " " + tok
	}
	desc += "; the next push brings it back. To keep idle previews, set previews reclaim to 0 days in the project settings (kuso project update " + p.Project + " --previews-reclaim-days 0)."
	return Event{
		Type:        EventPreviewReclaimSoon,
		Title:       "⌛ Idle preview removed tomorrow · " + Scope(p.Project, "", p.Env),
		Description: desc,
		Project:     p.Project,
		Env:         p.Env,
		URL:         projectURL(p.Project) + "/settings#previews",
		Severity:    "warn",
		Fields:      p.fields(),
	}
}

// PreviewReclaimed: an idle preview and its data were deleted.
func PreviewReclaimed(p IdlePreview) Event {
	return Event{
		Type:        EventPreviewReclaimed,
		Title:       "⌛ Idle preview removed · " + Scope(p.Project, "", p.Env),
		Description: "Nothing was pushed to " + p.What + " for " + Plural(p.IdleDays, "day") + ", so it was deleted with its databases. The next push brings it back.",
		Project:     p.Project,
		Env:         p.Env,
		URL:         projectURL(p.Project) + "/settings#previews",
		Severity:    "warn",
		Fields:      p.fields(),
	}
}

// RunStarted: a KusoRun was created. The poller fires RunSucceeded /
// RunFailed at the terminal transition.
func RunStarted(project, service, runName string, command []string, triggeredByUser string) Event {
	return Event{
		Type:        EventRunStarted,
		Title:       "▶ Run started · " + Scope(project, service, ""),
		Description: runCommand(command),
		Project:     project,
		Service:     service,
		URL:         runEventURL(project, service),
		Severity:    "info",
		Fields: []EventField{
			{Name: "Run", Value: "`" + runName + "`", Inline: true},
			runByField(triggeredByUser),
		},
	}
}

// RunSucceeded: the run's Job completed. durationMs 0 = unknown.
func RunSucceeded(project, service, runName string, command []string, triggeredByUser string, durationMs int64) Event {
	return Event{
		Type:        EventRunSucceeded,
		Title:       "✓ Run succeeded · " + Scope(project, service, ""),
		Description: runCommand(command),
		Project:     project,
		Service:     service,
		URL:         runEventURL(project, service),
		Severity:    "info",
		Fields:      runFields(runName, triggeredByUser, durationMs),
		DurationMs:  durationMs,
		Extra:       runExtra(command),
	}
}

// RunFailed: the run's Job failed. message says why (exit code, out of
// memory, couldn't start) and leads the card: it is what a ping shows.
// Like a build or crash, only production is error severity.
func RunFailed(project, service, env, runName string, command []string, triggeredByUser, message string, durationMs int64) Event {
	// A command that couldn't start is quoted in the message.
	message = cmdredact.Command(message)
	why := message
	if isKubeJobMessage(why) {
		why = kubeJobSentence(Event{Type: EventRunFailed}, why)
	}
	if r, n := utf8.DecodeRuneInString(why); n > 0 {
		why = string(unicode.ToUpper(r)) + why[n:]
	}
	return Event{
		Type:        EventRunFailed,
		Title:       "✗ Run failed · " + Scope(project, service, env),
		Description: strings.TrimPrefix(why+"\n"+runCommand(command), "\n"),
		Body:        message,
		Project:     project,
		Service:     service,
		Env:         env,
		URL:         runEventURL(project, service),
		Severity:    EnvSeverity(env, "error"),
		Fields:      runFields(runName, triggeredByUser, durationMs),
		DurationMs:  durationMs,
		Extra:       runExtra(command),
		Links: []EventLink{
			{Label: "Runs", URL: runEventURL(project, service)},
			{Label: "Logs", URL: ServiceLink(project, service, "logs", env)},
		},
	}
}

// AlertFired builds an alert.fired event. name is the rule / condition
// name (rendered as "⚠ Alert · <name>"); extra["project"] /
// extra["service"] scope it (deep-link, mute, channel project filter).
func AlertFired(name, body, severity string, extra map[string]string) Event {
	project, service := extra["project"], extra["service"]
	glyph := "⚠"
	if normalizeSeverity(severity) == "error" {
		glyph = "✗"
	}
	title := glyph + " Alert · " + name
	if sc := Scope(project, service, ""); sc != "" {
		title += " · " + sc
	}
	links := []EventLink{}
	if u := AlertURL(project, service); u != "/settings/alerts" {
		links = append(links, EventLink{Label: "Open", URL: u})
	}
	links = append(links, EventLink{Label: "Alert rules", URL: "/settings/alerts"})
	return Event{
		Type:     EventAlertFired,
		Title:    title,
		Body:     body,
		Project:  project,
		Service:  service,
		URL:      AlertURL(project, service),
		Severity: severity,
		Extra:    extra,
		Links:    links,
	}
}

// AlertResolved closes an alert episode opened by AlertFired. It keeps
// the alert.fired type so every channel that received the fire also
// gets the all-clear; Extra["state"]="resolved" tells webhook consumers
// which edge this is.
func AlertResolved(name, body string, extra map[string]string) Event {
	ev := AlertFired(name, body, "info", extra)
	ev.Title = "✓ Resolved · " + strings.TrimPrefix(ev.Title, "⚠ Alert · ")
	if ev.Extra == nil {
		ev.Extra = map[string]string{}
	}
	ev.Extra["state"] = "resolved"
	return ev
}
