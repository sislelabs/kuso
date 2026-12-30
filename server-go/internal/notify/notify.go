// Package notify is the event fan-out for kuso. Domain code emits
// events ("build.succeeded", "pod.crashed", etc.); the dispatcher
// reads notification configs from the DB and pushes formatted
// payloads to every enabled sink (Discord webhook, generic webhook,
// Slack later).
//
// Design constraints:
//   - Durable: Emit writes the bell-feed row and one outbox row per
//     matching channel synchronously (bounded by a short timeout), so
//     an event survives a restart right after it's emitted. Domain code
//     never waits on a slow webhook — the outbox workers deliver.
//   - Per-event filtering: the DB row carries an `events` whitelist;
//     empty list = all events. Rows can be disabled without deletion.
//   - Per-project filtering: the `pipelines` column is a project
//     whitelist; empty = all projects. Project-less events always pass.
//
// The dispatcher is safe to call from anywhere: missing DB or
// nil dispatcher is a no-op.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/failures"
	"kuso/server/internal/httpx"
)

// EventType is one of a fixed set so consumers can filter cleanly.
type EventType string

const (
	// EventBuildStarted and EventDeployRolled are never emitted, and
	// EventBuildSuperseded and EventDepsMerged only reach the bell feed.
	// Stored channel configs may still list them; they are deliberately
	// absent from EventCatalogue.
	EventBuildStarted    EventType = "build.started"
	EventBuildSucceeded  EventType = "build.succeeded"
	EventBuildFailed     EventType = "build.failed"
	EventBuildCancelled  EventType = "build.cancelled"
	EventBuildSuperseded EventType = "build.superseded"
	EventDeployRolled    EventType = "deploy.rolled"
	EventPodCrashed      EventType = "pod.crashed"
	EventAddonCrashed    EventType = "addon.crashed"
	EventAddonRecovered  EventType = "addon.recovered"
	// EventPodRecovered closes a pod.crashed episode: the service's env
	// has been healthy for a stability window after crashing.
	EventPodRecovered EventType = "pod.recovered"
	// Uptime checks (internal/uptime): a production service stopped
	// answering HTTP on its in-cluster Service, and later answered again.
	EventUptimeDown      EventType = "uptime.down"
	EventUptimeRecovered EventType = "uptime.recovered"
	EventAlertFired      EventType = "alert.fired"
	// EventAlertResolved is what a webhook receives for an alert's
	// all-clear. Inside kuso the all-clear stays an alert.fired event with
	// Extra["state"]="resolved", so it reaches every channel the fire did;
	// a receiver that pages on type alert.fired must not page again for it.
	EventAlertResolved EventType = "alert.resolved"
	EventBackupOK      EventType = "backup.succeeded"
	EventBackupFailed  EventType = "backup.failed"
	// Node lifecycle events. Fired by the nodewatch goroutine when a
	// kube node has been NotReady past the watcher's threshold.
	// Recovery emits EventNodeRecovered so the operator sees both
	// edges of the outage.
	EventNodeUnreachable EventType = "node.unreachable"
	EventNodeRecovered   EventType = "node.recovered"
	// Host package-update advisory. Fired by the pkgupdates watcher when
	// a node gains a fresh advisory (the probe DaemonSet found available
	// host-OS package updates). Informational (warn severity, no @here);
	// the operator applies patches from the nodes page.
	EventNodeUpdatesAvailable EventType = "node.updates-available"
	// EventNodeUpdatesApplied fires when an apply-updates run (patch +
	// optional reboot) finishes on a node.
	EventNodeUpdatesApplied EventType = "node.updates-applied"
	// Run lifecycle events. Fired when a KusoRun is created (started)
	// and when the runs poller observes terminal phase transitions
	// (succeeded / failed). A failed migration on prod is exactly the
	// kind of event that should ping #incidents — separately from
	// build / deploy events so operators can subscribe granularly.
	EventRunStarted   EventType = "run.started"
	EventRunSucceeded EventType = "run.succeeded"
	EventRunFailed    EventType = "run.failed"
	// Cron lifecycle events. Fired by the cronwatch goroutine when a
	// scheduled KusoCron Job exits non-zero. Separate from the run/
	// build events because crons fail silently into the deployments
	// tab by default — refund-deadline sweeps, voucher expiry, etc.
	// need to ping an oncall channel directly.
	EventCronFailed EventType = "cron.failed"
	// EventSandboxExpired: a sandbox reached its expiry and was deleted.
	EventSandboxExpired EventType = "sandbox.expired"
	// Idle preview reclaim: a preview or branch env got no push for the
	// project's previews.reclaimAfterDays. reclaim_soon goes out a day
	// before; reclaimed once it and its data are deleted.
	EventPreviewReclaimSoon EventType = "preview.reclaim_soon"
	EventPreviewReclaimed   EventType = "preview.reclaimed"
	// EventPreviewReviewed: someone with a preview's reviewer link approved
	// it, asked for changes or denied it.
	EventPreviewReviewed EventType = "preview.reviewed"
	// EventUpdateAvailable fires once per new kuso release the updater
	// poll sees. Nothing installs until an admin presses Update.
	EventUpdateAvailable EventType = "update.available"
	// Update outcomes. failed: the rollout broke or was rolled back.
	// partial: it finished but left work owed by hand (RBAC the
	// kuso-server SA can't grant). rejected: a release failed signature
	// or digest verification and was refused.
	EventUpdateFailed   EventType = "update.failed"
	EventUpdatePartial  EventType = "update.partial"
	EventUpdateRejected EventType = "update.rejected"
	// Platform health: a kuso platform workload (Traefik, buildkitd,
	// registry, operator, ...) is crashlooping / unready, the public
	// ingress path stopped answering or carrying traffic, or the alert
	// rule engine can't evaluate (Prometheus unreachable).
	EventPlatformUnhealthy EventType = "platform.unhealthy"
	EventPlatformRecovered EventType = "platform.recovered"
	EventIngressDown       EventType = "ingress.down"
	EventAlertEngineDown   EventType = "alert.engine_degraded"
	// Vulnerability scanning (internal/vulnscan, docs/VULN_SCANNING.md).
	// deploy_blocked is emitted by the build poller through
	// builds.EventEnvelope, so its string is duplicated there.
	EventVulnsFound    EventType = "security.vulnerabilities_found"
	EventDeployBlocked EventType = "security.deploy_blocked"
	EventScanFailed    EventType = "security.scan_failed"
	// EventAddonImageUpdated: the addon image updater rolled an addon
	// onto a newer image of its tag.
	EventAddonImageUpdated EventType = "security.addon_image_updated"
	// EventAuditCheckpoint publishes the audit hash-chain heads so a copy
	// lives outside kuso's database (internal/audit/checkpoint.go).
	EventAuditCheckpoint EventType = "audit.checkpoint"
	// EventProductionRule is sent once, after the upgrade that limited
	// project editors on production (internal/auth/production.go).
	EventProductionRule EventType = "access.production_rule"
	// EventChangeRequest is a change request made, decided or applied
	// (handlers/change_requests.go); Extra["status"] says which.
	EventChangeRequest EventType = "access.change_request"
	// Diagnostic ping fired from the "send a test message" button on
	// the notification settings page. Not a real platform event —
	// don't subscribe to it from alerts.
	EventTestPing EventType = "test.ping"
)

// EventDeployRolledBack fires when a user re-points an env at an earlier
// build (builds.Rollback).
const EventDeployRolledBack EventType = "deploy.rolledback"

// Deploy check verdicts (internal/verdict): healthy or inconclusive, and
// regressed (which also says what the guard did).
const (
	EventDeployVerified  EventType = "deploy.verified"
	EventDeployRegressed EventType = "deploy.regressed"
)

// Dependency bump PRs (internal/deps): a bump's preview regressed, and a
// bump PR was merged.
const (
	EventDepsFailing EventType = "deps.failing"
	EventDepsMerged  EventType = "deps.merged"
)

// EventTypeInfo is one entry of the subscribable-event catalogue served
// at GET /api/notifications/event-types. The JSON shape is a contract
// with the web settings UI.
type EventTypeInfo struct {
	Type  EventType `json:"type"`
	Label string    `json:"label"`
	// Group is one of build | runtime | jobs | nodes | backups | other.
	Group string `json:"group"`
	// DefaultMention is what mentionFor falls back to when a channel has
	// no explicit rule: "@here" for types emitted at error severity,
	// "" otherwise.
	DefaultMention string `json:"defaultMention"`
}

// EventCatalogue lists every event type a channel can subscribe to, in
// display order. DefaultMention mirrors the severity each emit site
// uses. Mixed-severity types take the common case:
//   - build.cancelled: info (lifecycle), warn from promotion-group aborts.
//   - alert.fired: the rule's own severity (API default warn); node
//     disk-pressure alerts are warn. error-severity rules still @here.
//   - backup.failed: error when a configured backup broke, warn when
//     backups were never configured.
var EventCatalogue = []EventTypeInfo{
	{EventBuildSucceeded, "Build succeeded", "build", ""},
	{EventBuildFailed, "Build failed", "build", "@here"}, // production only; other envs are warn
	{EventBuildCancelled, "Build cancelled", "build", ""},
	{EventDeployRolledBack, "Deploy rolled back", "build", ""},
	{EventDeployVerified, "Deploy checked: healthy", "build", ""},
	{EventDeployRegressed, "Deploy checked: regressed", "build", "@here"}, // production only; other envs are warn
	{EventDepsFailing, "Dependency bump failing", "build", ""},
	{EventPodCrashed, "Pod crashed", "runtime", "@here"}, // production only; other envs are warn
	{EventPodRecovered, "Pod recovered", "runtime", ""},
	{EventUptimeDown, "Service down", "runtime", "@here"},
	{EventUptimeRecovered, "Service back up", "runtime", ""},
	{EventAddonCrashed, "Addon crashed", "runtime", "@here"},
	{EventAddonRecovered, "Addon recovered", "runtime", ""},
	{EventAlertFired, "Alert fired", "runtime", ""},
	{EventRunStarted, "Run started", "jobs", ""},
	{EventRunSucceeded, "Run succeeded", "jobs", ""},
	{EventRunFailed, "Run failed", "jobs", "@here"},
	{EventCronFailed, "Cron failed", "jobs", ""},
	{EventSandboxExpired, "Sandbox expired", "jobs", ""},
	{EventPreviewReclaimSoon, "Idle preview about to be removed", "build", ""},
	{EventPreviewReclaimed, "Idle preview removed", "build", ""},
	{EventPreviewReviewed, "Preview approved or refused by its reviewer", "build", ""},
	{EventNodeUnreachable, "Node unreachable", "nodes", "@here"},
	{EventNodeRecovered, "Node recovered", "nodes", ""},
	{EventNodeUpdatesAvailable, "Host updates available", "nodes", ""},
	{EventNodeUpdatesApplied, "Host updates applied", "nodes", ""},
	{EventBackupOK, "Backup recovered or restore finished", "backups", ""},
	{EventBackupFailed, "Backup or restore failed", "backups", "@here"},
	// Group "other", not a new "security" group: the web settings page
	// renders a fixed group list and would hide unknown groups.
	{EventVulnsFound, "New vulnerabilities found", "other", ""},
	{EventDeployBlocked, "Deploy blocked by vulnerabilities", "other", "@here"},
	{EventScanFailed, "Vulnerability scan failed", "other", ""},
	{EventAddonImageUpdated, "Addon image updated", "other", ""},
	{EventAuditCheckpoint, "Audit log checkpoint", "other", ""},
	{EventProductionRule, "Editor access to production changed", "other", ""},
	{EventChangeRequest, "Change request made or decided", "other", ""},
	{EventUpdateAvailable, "kuso update available", "other", ""},
	{EventUpdateFailed, "kuso update failed", "other", "@here"},
	{EventUpdatePartial, "kuso update needs manual steps", "other", ""},
	{EventUpdateRejected, "kuso update rejected (verification)", "other", "@here"},
	{EventPlatformUnhealthy, "Platform component unhealthy", "runtime", "@here"},
	{EventPlatformRecovered, "Platform component recovered", "runtime", ""},
	{EventIngressDown, "Ingress down / traffic stopped", "runtime", "@here"},
	{EventAlertEngineDown, "Alert engine degraded", "runtime", "@here"},
}

// AllEventTypes is every event type a channel can receive: the catalogue
// plus test.ping (emitted by the Test button, not subscribable). Add new
// event types to the const block AND EventCatalogue.
var AllEventTypes = func() []EventType {
	out := make([]EventType, 0, len(EventCatalogue)+1)
	for _, c := range EventCatalogue {
		out = append(out, c.Type)
	}
	return append(out, EventTestPing)
}()

// Event is the wire-stable payload domain code emits. JSON-serialised
// straight to webhook sinks; rendered to embeds for Discord/Slack.
//
// Field shape grew over time. The original four (Title/Body/URL/Extra)
// produced the early "thin card" Discord embeds. The richer fields
// (Description/LogTail/Fields/Footer/DurationMs) feed the redesigned
// embeds — emit sites that don't populate them still get a clean
// (if less informative) card via the renderer's missing-field
// fall-throughs.
type Event struct {
	Type      EventType         `json:"type"`
	Timestamp time.Time         `json:"timestamp"`
	Project   string            `json:"project,omitempty"`
	Service   string            `json:"service,omitempty"`
	Title     string            `json:"title"`
	Body      string            `json:"body,omitempty"`
	URL       string            `json:"url,omitempty"`
	Severity  string            `json:"severity,omitempty"` // info | warn | error
	Extra     map[string]string `json:"extra,omitempty"`

	// Rich-card fields. All optional; the Discord renderer drops
	// missing ones gracefully so older emit sites that only set the
	// classic fields still produce a valid (if thinner) embed.

	// Description is short prose under the title — commit message,
	// crash reason, etc. One paragraph; the renderer truncates at
	// Discord's per-embed description limit (4096 chars).
	Description string `json:"description,omitempty"`
	// LogTail is the tail of relevant logs (last ~5 lines is the
	// expected shape). Renderer wraps it in a code fence; long tails
	// move from the description into a dedicated full-width field
	// because Discord caps description at 4096 but a field value at
	// 1024 — the split is a renderer concern, not the caller's.
	LogTail string `json:"logTail,omitempty"`
	// DurationMs is wall-clock duration for events that have one
	// (build start→finish, deploy roll). Renderer formats as "1m 24s"
	// or "12s".
	DurationMs int64 `json:"durationMs,omitempty"`
	// Fields is the inline field block under the description. Order
	// preserved. Mixing inline=true and inline=false works the way
	// Discord renders it: inlines pack 3-up; non-inline forces a row.
	Fields []EventField `json:"fields,omitempty"`
	// Footer is an optional override for the default footer (the
	// instance host). Empty = use default.
	Footer string `json:"footer,omitempty"`
	// Env is the environment group the event concerns (production,
	// staging, preview-pr-7, …); "" for events not tied to one.
	Env string `json:"env,omitempty"`
	// Links is the card's action row (Logs · Deployments · Site),
	// rendered last. See EventLink.
	Links []EventLink `json:"links,omitempty"`
	// Classification, when populated on failure events, tells the web
	// UI which overlay tab to open + which log line to highlight when
	// the user clicks the bell-popover row. nil for non-failure events
	// and for legacy emit sites that don't populate it yet — the UI
	// falls back to "open the service page". See internal/failures
	// for the kind taxonomy + per-kind summary text.
	Classification *failures.Classification `json:"classification,omitempty"`

	// Audience narrows which channels get the event. It only steers
	// enqueue, so it isn't serialised.
	Audience Audience `json:"-"`
	// NoFeed keeps the event out of the bell feed, where another event
	// already covers it.
	NoFeed bool `json:"-"`
}

// Audience splits one cross-project event between channels that see
// every project and channels filtered to some projects. A summary that
// names several projects must never reach a channel scoped to one of
// them; scoped channels get the per-project events instead.
type Audience int

const (
	AudienceAll Audience = iota
	// AudienceUnscoped: only channels with no project filter. Also kept
	// out of the bell feed, whose project-less rows every user sees; the
	// per-project AudienceScoped twins are the feed rows.
	AudienceUnscoped
	// AudienceScoped: only channels with a project filter.
	AudienceScoped
	// AudienceFeedOnly: the bell feed and no channel.
	AudienceFeedOnly
)

// EventField is one row in the rich-card 2-column field block. Mirrors
// the Discord embed field shape so the renderer can map 1:1; webhook
// sinks see the same JSON.
type EventField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

// Dispatcher is the fan-out service. Construct via New + start with
// Run in a goroutine.
type Dispatcher struct {
	// DirectBackoff is the wait before the second direct send of an event
	// that could not be queued; New sets it, a test may shorten it.
	DirectBackoff time.Duration

	db     *db.DB
	logger *slog.Logger
	client *http.Client

	// lookupChannelFn is a test seam for drainOne's channel lookup;
	// nil = d.lookupNotification.
	lookupChannelFn func(ctx context.Context, id string) (db.Notification, error)

	// isLeader, when set, gates the outbox DRAIN (outboxWorker →
	// shouldRunOutbox) so multi-replica installs don't N-times-deliver
	// the same event to Slack/Discord. It does NOT gate outbox ENQUEUE
	// (Emit) — any replica must be able to persist an emitted event to
	// the durable outbox, or events from a pod that isn't the singletons
	// leader are lost. Delivery stays single-flight via the leader-gated
	// drain + FOR UPDATE SKIP LOCKED claim. The bell-icon feed (Emit's
	// persist) dedups via a DB unique constraint. nil = always-on
	// (single-replica installs and tests).
	isLeader func() bool

	// eventHook, when set, is called synchronously from Emit AFTER the
	// event is persisted, on the emitting replica. The incidents.Manager
	// registers one to react to pod.crashed / alert.fired /
	// node.unreachable. It must be cheap + non-blocking (it spawns work
	// async); a slow hook would stall the Emit caller. nil = no hook.
	eventHook func(Event)

	mu     sync.Mutex
	closed bool

	// owed are the events the database has yet to take (owed.go).
	owedMu     sync.Mutex
	owed       []*owedEvent
	flushMu    sync.Mutex
	flushedAt  time.Time // of the last failed flush
	flushedErr error

	// baseCtx is the dispatcher's lifecycle context, set by Run.
	// Emit's synchronous persist derives from this so a graceful
	// shutdown actually cancels in-flight SQLite writes (the previous
	// context.Background() left them running against a closing DB).
	// Seeded to Background in New so Emit calls before Run still
	// have a usable parent.
	baseCtx context.Context

	// notifsCache is a short-lived cache of the configured notification
	// channels. Without it, every emitted event does a fresh
	// SQLite SELECT + JSON decode — which on a build storm + a single-
	// connection writer pool starves every other writer (audit log,
	// nodemetrics insert, login). Cache lives for notifsCacheTTL and
	// is invalidated explicitly when the notifications handler does a
	// CREATE/UPDATE/DELETE so admins see their config changes apply
	// to the next event without waiting for the TTL.
	notifsMu      sync.RWMutex
	notifsCache   []db.Notification
	notifsExpires time.Time

	// mutedCache mirrors notifsCache for the per-project mute set: the
	// Emit hot path checks it before enqueueing outbox rows, so it
	// must not hit the DB per event. Same TTL + invalidation as the
	// channel configs (the mute handler calls InvalidateNotifications).
	mutedMu      sync.RWMutex
	mutedCache   map[string]bool
	mutedExpires time.Time

	// lastGood is the most recent successful channel read. Unlike
	// notifsCache it never expires or gets invalidated: it is what the
	// direct fallback (fallback.go) pages through while Postgres is down.
	lastGoodMu sync.Mutex
	lastGood   []db.Notification

	// snapStore persists lastGood outside Postgres (fallback_snapshot.go);
	// snapSaved is the hash of what it holds.
	snapMu    sync.Mutex
	snapStore ChannelSnapshotStore
	snapSaved [32]byte

	// sending counts the outbox deliveries in flight (WaitSends).
	sending sync.WaitGroup

	// directSendFn is a test seam for deliverDirect; nil means
	// d.deliverViaChannel.
	directSendFn func(ctx context.Context, n db.Notification, e Event) error
}

// notifsCacheTTL bounds how stale the dispatcher's view of the
// notifications table can be. 30s matches the bell-icon polling
// cadence and is short enough that a misconfigured channel can be
// disabled without restarting the server.
const notifsCacheTTL = 30 * time.Second

// SetLeaderHook installs a predicate that gates webhook fan-out.
// Call once during boot, after leader election is wired. Pass nil to
// reset to always-on behaviour (e.g. in tests).
func (d *Dispatcher) SetLeaderHook(fn func() bool) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.isLeader = fn
	d.mu.Unlock()
}

// SetEventHook installs a callback invoked (on the emitting replica, after persist)
// for every emitted event. The incidents.Manager uses it to open/attach
// incidents. The hook must return quickly — it runs on the Emit path.
// Pass nil to clear.
func (d *Dispatcher) SetEventHook(fn func(Event)) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.eventHook = fn
	d.mu.Unlock()
}

// New returns a dispatcher bound to a DB for config lookup. queueSize
// is ignored: it sized the old in-memory dispatch channel, which is no
// longer on the delivery path. Kept so existing callers compile.
func New(database *db.DB, logger *slog.Logger, queueSize int) *Dispatcher {
	_ = queueSize
	return &Dispatcher{
		db:      database,
		logger:  logger,
		baseCtx: context.Background(),
		// SSRF-safe, redirect-refusing client. The dial guard rejects
		// link-local, loopback, and private (RFC1918 + RFC4193)
		// ranges — a user with notification:write could otherwise
		// point a webhook at 169.254.169.254 (cloud metadata) or
		// 10.0.0.0/8 (in-cluster apiserver / addon DBs). Redirects
		// are refused outright: a 302 hop gets its own DNS
		// resolution, and webhook POST delivery has no legitimate
		// redirect use.
		client:        httpx.SSRFSafeNoRedirectClient(8 * time.Second),
		DirectBackoff: directFallbackBackoff,
	}
}

// (isReservedIP / isAllowPrivateIPs / blockCIDRs moved to
// kuso/server/internal/httpx. Both notify and the Coolify importer
// share the same dialer guard. See httpx/ssrf.go for the policy.)

// emitWriteTimeout bounds Emit's synchronous write so a wedged DB can't
// stall the caller.
const emitWriteTimeout = 2 * time.Second

// Emit records the event in the in-app feed and enqueues one outbox row per
// matching channel, both synchronously. Once it is written it survives a
// restart (e.g. a self-update roll) and delivery is up to the outbox workers.
// An event that can't be written waits in this process (owed.go) until the
// database takes it. Domain code must not branch on notify: callers that keep
// "already notified" state of their own use EmitDurable.
func (d *Dispatcher) Emit(e Event) {
	if d == nil {
		return
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	if err := d.EmitDurable(e); err != nil && !errors.Is(err, errClosed) {
		d.owe(&owedEvent{e: e, hook: true})
	}
}

// errClosed: the process is on its way out.
var errClosed = errors.New("notify: dispatcher closed")

// EmitDurable is Emit for callers that record "already notified" state
// and must not lose a page: it returns an error when nothing of the event was
// recorded, so the caller can retry on its next tick.
func (d *Dispatcher) EmitDurable(e Event) error {
	if d == nil {
		return nil
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	e = sanitize(e)
	d.mu.Lock()
	closed := d.closed
	parent := d.baseCtx
	d.mu.Unlock()
	if closed {
		return errClosed
	}
	if parent == nil {
		parent = context.Background()
	}
	if d.db != nil {
		// What is owed goes first: a recovery closes only older rows.
		err := d.flushOwed(parent)
		if err == nil {
			err = d.record(parent, e)
		}
		if err != nil {
			if !directFallbackEligible(e) {
				return err
			}
			if derr := d.deliverDirect(parent, e); derr != nil {
				return fmt.Errorf("%w; %w", err, derr)
			}
			if inFeed(e) {
				row := e
				row.Audience = AudienceFeedOnly
				d.owe(&owedEvent{e: row})
			}
		}
	}
	d.accepted(e)
	return nil
}

// accepted counts an event and runs the event hook (incidents.Manager), after
// persist. Called outside d.mu; the hook spawns async work and must not
// block. NOT gated on the singletons lease: its trigger events come from
// loops on either lease (health on singletons, alerts/nodewatch on
// cluster-singletons) and those emitters are already single-replica. A scoped
// twin repeats an event already emitted, so it skips the hook.
func (d *Dispatcher) accepted(e Event) {
	metricsEmitted.WithLabelValues(string(e.Type)).Inc()
	d.mu.Lock()
	hook := d.eventHook
	d.mu.Unlock()
	if hook != nil && e.Audience != AudienceScoped {
		hook(e)
	}
}

func inFeed(e Event) bool { return e.Audience != AudienceUnscoped && !e.NoFeed }

// feedRow is e as a bell-icon NotificationEvent row.
func feedRow(e Event) *db.NotificationEvent {
	// Serialise the classification (if any) so the bell-icon list
	// endpoint can hand the raw JSON to the browser without re-encoding
	// on every read. nil stays NULL in DB and omitempty on the wire.
	var classification json.RawMessage
	if e.Classification != nil {
		if b, mErr := json.Marshal(e.Classification); mErr == nil {
			classification = b
		}
	}
	// The feed pairs a crash with its recovery per env, so the row keeps
	// the env even though channel payloads carry it elsewhere.
	extra := e.Extra
	if e.Env != "" && extra["env"] == "" {
		extra = make(map[string]string, len(e.Extra)+1)
		for k, v := range e.Extra {
			extra[k] = v
		}
		extra["env"] = e.Env
	}
	return &db.NotificationEvent{
		Type:           string(e.Type),
		Title:          e.Title,
		Body:           e.Body,
		Severity:       e.Severity,
		Project:        e.Project,
		Service:        e.Service,
		URL:            e.URL,
		Extra:          extra,
		Classification: classification,
	}
}

// normalizeSeverity folds severity spellings into the three values every
// renderer + the mention default switch on (info | warn | error). Emit
// sites wrote "warning", which matched none of them: no warn colour, and
// release-hook failures rendered as neutral navy cards.
func normalizeSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "warn", "warning":
		return "warn"
	case "error", "err", "critical", "fatal":
		return "error"
	default:
		return "info"
	}
}

// Run binds the dispatcher's lifecycle to ctx: Emit's DB writes are
// parented on it, and once it's canceled Emit becomes a no-op. It also writes
// what is owed. Blocks until ctx is done; call once in a background goroutine.
func (d *Dispatcher) Run(ctx context.Context) {
	d.mu.Lock()
	d.baseCtx = ctx
	d.mu.Unlock()
	t := time.NewTicker(owedRetry)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			_ = d.flushOwed(ctx)
			continue
		case <-ctx.Done():
		}
		break
	}
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
}

// record writes e's feed row and one outbox row per channel that should
// receive it, all or nothing. The outbox drain workers (outbox.go) deliver
// them.
//
// Intentionally NOT leader-gated. Any replica that emits an event must
// be able to write it to the durable outbox — otherwise events emitted
// on a pod that doesn't hold the "singletons" lease are silently
// dropped. Single delivery is enforced downstream: the drain workers are
// leader-gated and ClaimOutboxRow uses FOR UPDATE SKIP LOCKED + a lease.
func (d *Dispatcher) record(parent context.Context, e Event) error {
	ctx, cancel := context.WithTimeout(parent, emitWriteTimeout)
	defer cancel()
	fail := func(what string, err error) error {
		metricsDropped.Inc()
		d.logger.Warn("notify: "+what, "err", err, "type", string(e.Type))
		return fmt.Errorf("notify: %s: %w", what, err)
	}
	channels, err := d.channelsFor(ctx, e)
	if err != nil {
		return fail("list channels", err)
	}
	var row *db.NotificationEvent
	if inFeed(e) {
		row = feedRow(e)
	}
	if row == nil && len(channels) == 0 {
		return nil
	}
	var payload []byte
	if len(channels) > 0 {
		if payload, err = db.MarshalOutboxPayload(e); err != nil {
			return fail("marshal payload", err)
		}
	}
	if err := d.db.RecordNotification(ctx, row, channels, string(e.Type), payload); err != nil {
		return fail("record event", err)
	}
	metricsEnqueued.WithLabelValues(string(e.Type)).Add(float64(len(channels)))
	return nil
}

// channelsFor lists the ids of the channels that should get e.
func (d *Dispatcher) channelsFor(ctx context.Context, e Event) ([]string, error) {
	if e.Audience == AudienceFeedOnly {
		return nil, nil
	}
	notifs, err := d.cachedNotifications(ctx)
	if err != nil {
		return nil, err
	}
	// Per-project mute: muted projects skip external channel delivery
	// entirely. The bell feed is untouched, so the in-app audit trail
	// survives a mute. Project-less events (node.*, backup health) are
	// never muted. Fail-open: if the mute read errors, deliver — a missed
	// mute beats silently dropped notifications.
	if e.Project != "" && !bypassesMute(e) {
		if muted, merr := d.cachedMutedProjects(ctx); merr != nil {
			d.logger.Warn("notify: list muted projects", "err", merr)
		} else if muted[e.Project] {
			return nil, nil
		}
	}
	var ids []string
	for _, n := range notifs {
		if channelAdmits(n, e) {
			ids = append(ids, n.ID)
		}
	}
	return ids, nil
}

// SendDirect fires a single event at exactly one notification config,
// synchronously, bypassing the event whitelist + the async queue.
// Used by the Test endpoint so users get an actual HTTP error back
// when their webhook URL is wrong / their Discord channel was deleted
// / the secret got rotated. The async path swallows those errors.
func (d *Dispatcher) SendDirect(ctx context.Context, n *db.Notification, e Event) error {
	if n == nil {
		return fmt.Errorf("notification is nil")
	}
	if !n.Enabled {
		return fmt.Errorf("channel %q is disabled", n.Name)
	}
	// Delegate to deliverViaChannel so the Test path and the outbox
	// retry path render + send identically — one switch, no drift.
	return d.deliverViaChannel(ctx, *n, e)
}

// cachedNotifications returns the dispatcher's view of the configured
// notification channels, refreshing from SQLite on cache miss. Cache
// hits are read-locked so high-frequency event bursts (build storms,
// alert flurries) all walk an in-memory slice instead of contending
// for the single-writer DB connection.
func (d *Dispatcher) cachedNotifications(ctx context.Context) ([]db.Notification, error) {
	d.notifsMu.RLock()
	if time.Now().Before(d.notifsExpires) && d.notifsCache != nil {
		out := d.notifsCache
		d.notifsMu.RUnlock()
		return out, nil
	}
	d.notifsMu.RUnlock()

	// Cache miss / expired. Take the write lock for the refresh so
	// concurrent dispatchers don't all hit SQLite at once.
	d.notifsMu.Lock()
	defer d.notifsMu.Unlock()
	// Double-check under the write lock — a sibling goroutine may have
	// refreshed while we were waiting.
	if time.Now().Before(d.notifsExpires) && d.notifsCache != nil {
		return d.notifsCache, nil
	}
	notifs, err := d.db.ListNotifications(ctx)
	if err != nil {
		return nil, err
	}
	if notifs == nil {
		// Non-nil so "no channels configured" is a cache hit too; Emit
		// reads this synchronously on every event.
		notifs = []db.Notification{}
	}
	d.notifsCache = notifs
	d.notifsExpires = time.Now().Add(notifsCacheTTL)
	d.rememberChannels(notifs)
	return notifs, nil
}

// InvalidateNotifications drops the cached config slice so the next
// event re-reads from SQLite. Called from the notifications handler
// on every CREATE / UPDATE / DELETE so admins don't see an apparent
// "the channel is enabled but events aren't going through" lag while
// the cache TTL ages out.
func (d *Dispatcher) InvalidateNotifications() {
	if d == nil {
		return
	}
	d.notifsMu.Lock()
	d.notifsCache = nil
	d.notifsExpires = time.Time{}
	d.notifsMu.Unlock()
	d.mutedMu.Lock()
	d.mutedCache = nil
	d.mutedExpires = time.Time{}
	d.mutedMu.Unlock()
}

// cachedMutedProjects returns the set of projects whose events skip
// external channel delivery, refreshing from the DB on cache miss.
// Mirrors cachedNotifications (same TTL, same locking discipline).
func (d *Dispatcher) cachedMutedProjects(ctx context.Context) (map[string]bool, error) {
	d.mutedMu.RLock()
	if time.Now().Before(d.mutedExpires) && d.mutedCache != nil {
		out := d.mutedCache
		d.mutedMu.RUnlock()
		return out, nil
	}
	d.mutedMu.RUnlock()

	d.mutedMu.Lock()
	defer d.mutedMu.Unlock()
	if time.Now().Before(d.mutedExpires) && d.mutedCache != nil {
		return d.mutedCache, nil
	}
	mutes, err := d.db.ListProjectNotificationMutes(ctx)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(mutes))
	for _, m := range mutes {
		set[m.Project] = true
	}
	d.mutedCache = set
	d.mutedExpires = time.Now().Add(notifsCacheTTL)
	return set, nil
}

// projectMatches reports whether a channel's project whitelist (the
// Notification.pipelines column) admits an event from project. Empty
// whitelist = all projects. Project-less events (node.*, backup health,
// test.ping) always pass: they're cluster-wide and a project filter
// can't meaningfully exclude them.
func projectMatches(project string, whitelist []string) bool {
	if project == "" || len(whitelist) == 0 {
		return true
	}
	for _, w := range whitelist {
		if w == project {
			return true
		}
	}
	return false
}

// eventMatches returns true if `event` is in `whitelist`, or if the
// whitelist is empty (= match all).
func eventMatches(event string, whitelist []string) bool {
	if len(whitelist) == 0 {
		return true
	}
	for _, w := range whitelist {
		if w == event {
			return true
		}
	}
	return false
}

// mentionFor reads the per-event mention rule out of Config.mentions.
// Falls back to a "*" default if set, otherwise an opinionated
// default: any error-severity event without an explicit rule gets
// @here so an outage isn't silent. Set "*": "none" (or any non-
// mention string) to opt out of the default.
func mentionFor(e Event, config map[string]any) string {
	// Tests and an alert's all-clear never ping, whatever the rules say:
	// nobody has to act on them.
	if quietEvent(e) {
		return ""
	}
	mentions, _ := config["mentions"].(map[string]any)
	if v, ok := mentions[string(e.Type)].(string); ok {
		return normalizeMention(v)
	}
	if v, ok := mentions["*"].(string); ok {
		return normalizeMention(v)
	}
	// No explicit rule — default error-severity events to @here.
	if e.Severity == "error" {
		return "@here"
	}
	return ""
}

// quietEvent: a test send or an alert's resolved notice.
func quietEvent(e Event) bool {
	return e.Type == EventTestPing || e.Extra["test"] == "true" || isResolvedAlert(e)
}

func isResolvedAlert(e Event) bool {
	return e.Type == EventAlertFired && e.Extra["state"] == "resolved"
}

// normalizeMention coerces UI-friendly strings to Discord wire form.
// "@here", "@everyone" pass through; "role:<id>" → "<@&id>"; "none"
// or empty → "" (no mention).
func normalizeMention(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || v == "none" {
		return ""
	}
	if strings.HasPrefix(v, "role:") {
		return "<@&" + strings.TrimPrefix(v, "role:") + ">"
	}
	return v
}

// allowedMentionsFor builds the Discord allowed_mentions object that
// matches what we put in `content`. Webhooks with default settings
// strip @here / @everyone unless we explicitly whitelist them.
func allowedMentionsFor(mention string) map[string]any {
	parse := []string{}
	roles := []string{}
	switch {
	case strings.Contains(mention, "@everyone"):
		parse = append(parse, "everyone")
	case strings.Contains(mention, "@here"):
		parse = append(parse, "everyone") // Discord groups @here under "everyone"
	}
	// Role pings look like "<@&123>"; pull the IDs out for the
	// allowed_mentions.roles whitelist.
	for _, m := range roleMentionRE.FindAllStringSubmatch(mention, -1) {
		roles = append(roles, m[1])
	}
	out := map[string]any{"parse": parse}
	if len(roles) > 0 {
		out["roles"] = roles
	}
	return out
}

var roleMentionRE = regexp.MustCompile(`<@&(\d+)>`)

// massMentionReplacer breaks @everyone/@here in text that sits next to
// the configured mention. allowed_mentions parse=["everyone"] (needed for
// @here) also enables @everyone, so a commit message or crash reason
// saying "@everyone" would otherwise ping the whole server.
var massMentionReplacer = strings.NewReplacer("@everyone", "@​everyone", "@here", "@​here")

func defuseMassMentions(s string) string { return massMentionReplacer.Replace(s) }

// tone is the at-a-glance colour class every renderer (Discord embed
// colour, Slack bar, text-channel emoji) derives from, so they agree.
type tone int

const (
	toneInfo tone = iota
	toneSuccess
	toneNeutral
	toneWarn
	toneError
)

// eventTone: severity wins (Emit normalizes it to info|warn|error, so
// every failure type arrives as error); info events are then split by
// type into success / neutral / plain info.
func eventTone(e Event) tone {
	if isResolvedAlert(e) {
		return toneSuccess
	}
	switch e.Severity {
	case "error":
		return toneError
	case "warn":
		return toneWarn
	}
	switch e.Type {
	case EventBuildSucceeded, EventBackupOK, EventRunSucceeded,
		EventNodeRecovered, EventNodeUpdatesApplied, EventPodRecovered, EventUptimeRecovered,
		EventPlatformRecovered:
		return toneSuccess
	case EventBuildCancelled, EventBuildSuperseded:
		return toneNeutral
	}
	return toneInfo
}

func discordColor(e Event) int {
	switch eventTone(e) {
	case toneError:
		return 0xEF4444 // red
	case toneWarn:
		return 0xF59E0B // amber
	case toneSuccess:
		return 0x10B981 // emerald
	case toneNeutral:
		return 0x9CA3AF // grey
	default:
		return 0x40476D // navy (matches the logo)
	}
}

// discordEmbedMaxChars is Discord's cap on the summed characters of an
// embed's title, description, field names/values and footer text. Over
// it the whole webhook POST is rejected with a 400.
const discordEmbedMaxChars = 6000

// blankFieldName titles the details and link-row fields. Discord requires
// a non-empty field name; a zero-width space renders as nothing.
const blankFieldName = "\u200b"

// discordPayload assembles the full Discord webhook body for an Event.
//
// Card grammar:
//
//	┌─ <glyph> <What> · <project>/<service> → <env>  (linked) ──┐
//	│ Description: commit message, crash summary (≤3 lines)     │
//	│ 💡 Diagnosis + fix (failures kuso recognises)              │
//	│ ```last 6 log lines``` (failures only)                    │
//	│ **Name** value       (full-width fields, one line each)   │
//	│ fact · fact · fact · Link · Link   (inline fields, links) │
//	│ <instance host> · <time>                                  │
//	└───────────────────────────────────────────────────────────┘
//
// Inline fields render label-less, so their values must read on their
// own ("5 restarts", not "5"). Success and neutral cards skip the log
// tail so failures stand out.
// Extra is NOT rendered: it's raw-webhook data (ids, internal keys),
// and cards showing "rule_id: r1" was noise. Anything a human should
// see goes in Fields.
func discordPayload(e Event, mention string) map[string]any {
	const m = markupDiscord
	embed := map[string]any{
		"title":     truncateRunes(cardTitle(e), 256),
		"color":     discordColor(e),
		"timestamp": e.Timestamp.Format(time.RFC3339),
	}
	if abs := absoluteURL(e.URL); abs != "" {
		embed["url"] = abs
	}
	compact := isCompact(e)

	// A ping's message line already says what broke; leave that line out
	// of the embed so the channel doesn't show it twice.
	pingWhy, pingSrc := "", whyTitle
	if mention != "" {
		pingWhy, pingSrc = pingLine(e)
	}
	parts := make([]string, 0, 4)
	desc := cardDescription(e)
	if isKubeJobMessage(desc) {
		desc = kubeJobSentence(e, desc)
	}
	if pingSrc == whyDescription {
		desc = dropFirstLine(desc)
	}
	desc = shortProse(desc)
	if desc != "" {
		parts = append(parts, expandTimes(desc, m))
	}
	if diag := diagnosisText(e.Classification, m, pingSrc == whyDiagnosis); diag != "" {
		parts = append(parts, diag)
	}
	// Log tail goes inline when it fits, else into a Logs field (field
	// values cap at 1024, description at 4096).
	logTail := tailLines(e.LogTail, discordLogLines)
	logInDesc := false
	if logTail != "" && !compact {
		fenced := codeFence(logTail)
		if len(strings.Join(parts, "\n"))+1+len(fenced) <= 3500 {
			parts = append(parts, fenced)
			logInDesc = true
		}
	}
	// The description stays plain prose: with no message content a phone's
	// push notification shows it verbatim, so markdown-heavy lines (the
	// folded details, the link row) live in fields instead.
	if body := strings.Join(parts, "\n"); body != "" {
		embed["description"] = truncateRunes(body, 4096)
	}

	fields := make([]map[string]any, 0, 3)
	var labeled, facts []EventField
	for _, f := range e.Fields {
		if f.Name == "" || f.Value == "" || (pingSrc == whyReason && f.Name == "Reason") {
			continue
		}
		// "Job has reached the specified backoff limit" says only that
		// the Job failed, which the title already does.
		if f.Name == "Reason" && isKubeJobMessage(f.Value) {
			continue
		}
		if f.Inline {
			facts = append(facts, f)
		} else {
			labeled = append(labeled, f)
		}
	}
	if block := labeledLines(labeled, m); block != "" {
		fields = append(fields, map[string]any{
			"name": blankFieldName, "value": truncateRunes(expandTimes(block, m), 1024), "inline": false,
		})
	}
	if logTail != "" && !logInDesc {
		fields = append(fields, map[string]any{
			"name":   "Logs",
			"value":  truncateRunes(codeFence(logTail), 1024),
			"inline": false,
		})
	}
	// The last row is one line: the facts (label-less inline fields)
	// followed by the links. The facts give way so the links always fit.
	links := linksLine(e, m)
	if line := expandTimes(factsLine(facts, m), m); line != "" {
		room := 1024
		if links != "" {
			room -= len([]rune(links)) + len(" · ")
		}
		if line = truncateRunes(line, room); line != "" && links != "" {
			links = line + " · " + links
		} else if line != "" {
			links = line
		}
	}
	if links != "" {
		fields = append(fields, map[string]any{
			"name": blankFieldName, "value": truncateRunes(links, 1024), "inline": false,
		})
	}
	if len(fields) > 0 {
		embed["fields"] = fields
	}
	footer := e.Footer
	if footer == "" {
		footer = instanceHost()
	}
	footer = truncateRunes(footer, 2048)
	if footer != "" {
		embed["footer"] = map[string]any{"text": footer}
	}
	fitDiscordEmbed(embed, footer, links != "")
	payload := map[string]any{
		"username": "kuso",
		"embeds":   []any{embed},
	}
	if av := avatarURL(); av != "" {
		payload["avatar_url"] = av
	}
	// A ping's content is all a phone's push notification shows, so it
	// carries what broke, where and why: "@here Crashing · shop/web →
	// production: Pod ran out of memory". Without a mention
	// there's no content — the push falls back to the embed's title and
	// plain description, and the channel doesn't show the same line twice.
	if mention != "" {
		payload["content"] = truncateRunes(mention+" "+defuseMassMentions(pingWhy), 2000)
	}
	// Allowed_mentions explicitly enables the parsing — without this
	// Discord strips @here / @everyone for hardened webhooks. Roles need
	// explicit IDs in `roles`. With no mention it parses nothing, so a
	// title or reason containing "@everyone" can never ping.
	payload["allowed_mentions"] = allowedMentionsFor(mention)
	return payload
}

// kubeJobMessageRe matches the Job controller's own failure messages.

var kubeJobMessageRe = regexp.MustCompile(`(?i)^(?:Job has reached the specified backoff limit\.?|BackoffLimitExceeded|Job was active longer than specified deadline\.?|DeadlineExceeded)$`)

func isKubeJobMessage(s string) bool { return kubeJobMessageRe.MatchString(strings.TrimSpace(s)) }

// kubeJobSentence says what a Job controller message means, the way the
// dashboard's bell does (web lib/format-notification.ts).
func kubeJobSentence(e Event, msg string) string {
	subject := "The job"
	if strings.HasPrefix(string(e.Type), "build.") {
		subject = "The build"
	}
	what := "failed"
	if m := strings.ToLower(msg); strings.Contains(m, "deadline") {
		what = "timed out"
	}
	return subject + " " + what + ". Open its log to see why."
}

// fitDiscordEmbed trims an assembled embed until it's within
// discordEmbedMaxChars: description first, then the Logs field, then
// drops fields from the end. footer is the already-truncated footer text;
// keepLast protects the final field (the link row) from being dropped.
func fitDiscordEmbed(embed map[string]any, footer string, keepLast bool) {
	count := func(s any) int {
		str, _ := s.(string)
		return len([]rune(str))
	}
	fields, _ := embed["fields"].([]map[string]any)
	total := func() int {
		n := count(embed["title"]) + count(embed["description"]) + len([]rune(footer))
		for _, f := range fields {
			n += count(f["name"]) + count(f["value"])
		}
		return n
	}
	over := total() - discordEmbedMaxChars
	if over <= 0 {
		return
	}
	if d := count(embed["description"]); d > 0 {
		keep := d - over
		if keep > 0 {
			embed["description"] = truncateRunes(embed["description"].(string), keep)
		} else {
			delete(embed, "description")
		}
		over = total() - discordEmbedMaxChars
	}
	for i := range fields {
		if over <= 0 || fields[i]["name"] != "Logs" {
			continue
		}
		v := fields[i]["value"].(string)
		keep := len([]rune(v)) - over
		if keep <= 0 {
			fields = append(fields[:i], fields[i+1:]...)
		} else {
			fields[i]["value"] = truncateRunes(v, keep)
		}
		over = total() - discordEmbedMaxChars
		break
	}
	for over > 0 && len(fields) > 0 {
		if keepLast && len(fields) > 1 {
			fields = append(fields[:len(fields)-2], fields[len(fields)-1])
		} else {
			fields = fields[:len(fields)-1]
		}
		over = total() - discordEmbedMaxChars
	}
	if over > 0 {
		// Title + footer alone can't exceed 256 + 2048; unreachable, but
		// keep the embed valid if the caps ever change.
		embed["title"] = truncateRunes(embed["title"].(string), count(embed["title"])-over)
	}
	if len(fields) == 0 {
		delete(embed, "fields")
	} else {
		embed["fields"] = fields
	}
}

// truncateRunes shortens s to at most max RUNES (not bytes), appending
// "…" when truncation actually happened. We count runes because Discord
// limits are in characters, and a byte-count truncation could split a
// UTF-8 sequence and produce an invalid embed.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

// signatureHeaders computes the X-Hub-Signature-256 / X-Kuso-* HMAC
// headers for a webhook. Returns an empty Header when secret is
// empty (skips signing entirely — receivers without a configured
// secret don't expect a signature).
//
// The body is the same JSON marshal postSync produces. Marshaling
// twice (here + in postSync) is the cost; keeps this function
// stateless.
func signatureHeaders(secret string, body any) http.Header {
	out := http.Header{}
	if secret == "" {
		return out
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return out
	}
	return httpx.SignatureHeaders(secret, raw, time.Now())
}

// postSync POSTs body as JSON and returns any upstream error. Used by
// SendDirect so the Test endpoint can show "401 from Discord" or
// similar in the UI instead of a misleading 204.
//
// Errors never carry the target URL: for Slack/Discord/Mattermost the URL
// is the secret, and these errors land in the outbox lastError column and
// the dead-letter log. Go's *url.Error formats as `Post "<url>": …`.
func (d *Dispatcher) postSync(ctx context.Context, target string, body any, extra http.Header) error {
	buf, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", target, bytes.NewReader(buf))
	if err != nil {
		return fmt.Errorf("build request: %w", httpx.WithoutURL(err))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "kuso-server")
	for k, vs := range extra {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return fmt.Errorf("post: %w", httpx.WithoutURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		// Keep the start of the response body so the user
		// sees the actual upstream error (Discord returns useful
		// JSON: {"message":"Invalid Webhook Token","code":50027}).
		return &upstreamError{
			Status:     resp.StatusCode,
			Body:       httpx.ReplySnippet(resp.Body, target),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
		}
	}
	return nil
}

// upstreamError is a non-2xx reply from a channel endpoint. The outbox
// reads Status to dead-letter permanent failures at once and RetryAfter
// to schedule a throttled retry when the receiver asked for it.
type upstreamError struct {
	Status     int
	Body       string
	RetryAfter time.Duration
}

func (e *upstreamError) Error() string {
	return fmt.Sprintf("upstream %d: %s", e.Status, e.Body)
}

// permanent reports a 4xx that retrying cannot fix: a deleted webhook
// (404), a revoked token (401/403), a rejected body (400). 408 and 429
// are the client errors that do clear on their own.
func (e *upstreamError) permanent() bool {
	return e.Status >= 400 && e.Status < 500 &&
		e.Status != http.StatusRequestTimeout && e.Status != http.StatusTooManyRequests
}

// parseRetryAfter reads a Retry-After header in either form RFC 9110
// allows: delay seconds (Discord sends fractional ones) or an HTTP date.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(v, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs * float64(time.Second))
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

func (d *Dispatcher) sendDiscordSync(ctx context.Context, url string, e Event, mention string) error {
	return d.postSync(ctx, url, discordPayload(e, mention), nil)
}

// sendWebhookSync POSTs the raw event JSON, HMAC-signed when secret is
// set (see signatureHeaders).
func (d *Dispatcher) sendWebhookSync(ctx context.Context, url, secret string, e Event) error {
	if isResolvedAlert(e) {
		e.Type = EventAlertResolved
	}
	return d.postSync(ctx, url, e, signatureHeaders(secret, e))
}

// redact strips secret tokens from a webhook URL (or any string that
// embeds one) before it's logged or stored. Two shapes are handled:
//
//   - Telegram: `https://api.telegram.org/bot<TOKEN>/sendMessage`. The
//     token sits mid-URL between `/bot` and the next `/`, so the
//     trailing-segment rule below wouldn't catch it. Replaced first,
//     in place, so an error string like
//     `Post "https://api.telegram.org/bot123:ABC/sendMessage": …` is
//     scrubbed even when it embeds the URL rather than being one.
//   - Discord et al.: the secret is the last `/`-segment
//     (`/.../<id>/<token>`); drop it, keeping the id so different
//     channels stay distinguishable in logs.
func redact(url string) string {
	if strings.Contains(url, "api.telegram.org") {
		// Telegram token is mid-URL, not the trailing segment; redactTelegram
		// handles it. Applying the trailing-segment rule below would then
		// wrongly chop the /sendMessage method off the end.
		return redactTelegram(url)
	}
	// Only apply the trailing-segment rule to a bare URL, not to a
	// larger error string — otherwise we'd chop the tail of an arbitrary
	// message. A bare URL has no spaces.
	if strings.ContainsAny(url, " \t") {
		return url
	}
	for i := len(url) - 1; i >= 0; i-- {
		if url[i] == '/' {
			return url[:i+1] + "..."
		}
	}
	return url
}

// redactTelegram replaces the bot token in any Telegram Bot API URL
// with a placeholder, wherever that URL appears in s (including inside
// a wrapped HTTP-client error string like `Post "https://…/bot<tok>/…"`).
// Matches `api.telegram.org/bot<token>` and rewrites the token to `...`.
// Safe on strings with no Telegram URL.
func redactTelegram(s string) string {
	const marker = "api.telegram.org/bot"
	var b strings.Builder
	for {
		i := strings.Index(s, marker)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		tokStart := i + len(marker)
		b.WriteString(s[:tokStart])
		rest := s[tokStart:]
		// Token runs until the next path separator or the end of the URL
		// token (a quote/space in a wrapped error string). Everything up
		// to that delimiter is the secret.
		end := strings.IndexAny(rest, "/\" \t")
		if end < 0 {
			end = len(rest)
		}
		b.WriteString("...")
		s = rest[end:]
	}
}

// Format helpers used by callers to keep event creation tidy.

// inAppURL returns the dashboard path the bell-icon notification
// click should land on for this kind of event. Web-side, the popover
// renders <a href={event.url}> when populated, falling back to a
// non-interactive row when blank. Paths use simple anchors that the
// SPA Router resolves; no query strings so they survive the static
// export.
func serviceURL(project, service string) string {
	if project == "" || service == "" {
		return ""
	}
	return "/projects/" + url.PathEscape(project) + "/services/" + url.PathEscape(service)
}

// absoluteURL upgrades an in-app path like "/projects/foo?service=bar"
// to a full https URL for external sinks (Discord, Slack) that reject
// relative paths in embed `url` fields. Already-absolute URLs pass
// through unchanged. Returns "" when no base URL can be derived — the
// caller MUST omit the `url` field in that case rather than send an
// invalid embed (Discord 400s the entire payload otherwise).
//
// Preference order matches handlers/node_bootstrap.go's publicBaseURL,
// minus the request-scoped XFF logic (we have no *http.Request here):
//  1. KUSO_PUBLIC_URL — operator-set source of truth.
//  2. https://$KUSO_DOMAIN — install.sh sets this on every deployment.
func absoluteURL(in string) string {
	if in == "" {
		return ""
	}
	if strings.HasPrefix(in, "http://") || strings.HasPrefix(in, "https://") {
		return in
	}
	if !strings.HasPrefix(in, "/") {
		return ""
	}
	base := publicBase()
	if base == "" {
		return ""
	}
	return base + in
}

func projectURL(project string) string {
	if project == "" {
		return ""
	}
	return "/projects/" + project
}

func BuildSucceeded(project, service, ref, deployURL string) Event {
	// Builds land on the service overlay's Deployments tab so the
	// user can see the new revision in context. deployURL came in
	// from the build pipeline and was sometimes the deployed app's
	// public URL (different intent), so we use the in-app link.
	return Event{
		Type:     EventBuildSucceeded,
		Title:    fmt.Sprintf("✓ Build succeeded: %s", service),
		Body:     fmt.Sprintf("ref `%s`", shortRef(ref)),
		Project:  project,
		Service:  service,
		URL:      serviceURL(project, service),
		Severity: "info",
		Extra:    map[string]string{"deployURL": deployURL, "ref": shortRef(ref)},
	}
}

func BuildFailed(project, service, ref, reason string) Event {
	// Failed builds → service Deployments tab so the user sees the
	// failed entry + can hit "view logs" / "redeploy".
	return Event{
		Type:     EventBuildFailed,
		Title:    fmt.Sprintf("✗ Build failed: %s", service),
		Body:     reason,
		Project:  project,
		Service:  service,
		URL:      serviceURL(project, service),
		Severity: "error",
		Extra:    map[string]string{"ref": shortRef(ref)},
	}
}

// runEventURL deep-links into the Runs tab of the service overlay.
// Mirrors serviceURL but pins ?tab=runs so a click from Discord
// lands on the right surface.
func runEventURL(project, service string) string {
	if project == "" || service == "" {
		return ""
	}
	return serviceURL(project, service) + "?tab=runs"
}

// formatShortDuration renders a duration compactly: "5m", "1h 24m",
// "2d 3h". Mirrors the build-card duration style; lives in notify
// because the node helpers use it too.
func formatShortDuration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	if d < 24*time.Hour {
		h := int(d / time.Hour)
		m := int((d % time.Hour) / time.Minute)
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh %dm", h, m)
	}
	days := int(d / (24 * time.Hour))
	h := int((d % (24 * time.Hour)) / time.Hour)
	if h == 0 {
		return fmt.Sprintf("%dd", days)
	}
	return fmt.Sprintf("%dd %dh", days, h)
}

// AlertURL is the deep-link for an alert.fired event: the service
// overlay when the rule targets a service, the project canvas when it
// targets a project, else the alerts settings page for rule context.
func AlertURL(project, service string) string {
	if project != "" && service != "" {
		return serviceURL(project, service)
	}
	if project != "" {
		return projectURL(project)
	}
	return "/settings/alerts"
}

func shortRef(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// DeliveryResult is the outcome of one synchronous send.
type DeliveryResult struct {
	Channel string `json:"channel"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

// DeliverNow sends e synchronously to every channel that would receive it
// (same event, project and audience filters as the outbox) and reports
// each send, with errors reduced to SafeDeliveryError categories. Used to test an alert rule end to end; muted reports whether
// a project mute would have held the real event back.
func (d *Dispatcher) DeliverNow(ctx context.Context, e Event) (results []DeliveryResult, muted bool, err error) {
	notifs, err := d.cachedNotifications(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("notify: list channels: %w", err)
	}
	if e.Project != "" && !bypassesMute(e) {
		if m, merr := d.cachedMutedProjects(ctx); merr == nil && m[e.Project] {
			muted = true
		}
	}
	results = []DeliveryResult{}
	for _, n := range notifs {
		if !channelAdmits(n, e) {
			continue
		}
		r := DeliveryResult{Channel: n.ID, Name: n.Name, Type: n.Type, OK: true}
		if serr := d.deliverViaChannel(ctx, n, e); serr != nil {
			// The raw error can hold the channel URL or the receiver's
			// reply; it stays in the server log.
			d.logger.Warn("notify: test delivery failed", "channel", n.ID, "type", n.Type, "err", serr)
			r.OK, r.Error = false, SafeDeliveryError(serr)
		}
		results = append(results, r)
	}
	return results, muted, nil
}
