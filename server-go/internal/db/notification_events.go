// In-app notification feed. Every event the notify dispatcher fires
// is mirrored into this table so the navbar bell can render the
// recent N entries — independent of whether the operator wired up a
// webhook / Discord / Slack sink. Each project (and the platform, project
// "") keeps its newest notificationProjectCap rows of activity and
// notificationProblemCap of problems, so one busy project can't push
// another's failure out; the daily prune drops rows by age, except
// problems still open.

package db

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

// NotificationEvent is one row in the feed. Mirrors the wire shape
// notify.Event uses, with additional id + createdAt + readAt for the
// UI's "mark read" affordance.
type NotificationEvent struct {
	ID        int64             `json:"id"`
	Type      string            `json:"type"`
	Title     string            `json:"title"`
	Body      string            `json:"body,omitempty"`
	Severity  string            `json:"severity,omitempty"`
	Project   string            `json:"project,omitempty"`
	Service   string            `json:"service,omitempty"`
	URL       string            `json:"url,omitempty"`
	Extra     map[string]string `json:"extra,omitempty"`
	CreatedAt time.Time         `json:"createdAt"`
	ReadAt    *time.Time        `json:"readAt,omitempty"`
	// Classification is the wire shape from internal/failures, kept
	// here as a json.RawMessage so the db package doesn't depend on
	// failures (which would invert the layering — db is below domain
	// code). The notify dispatcher serialises the typed Classification
	// before insert; the bell-icon handler passes the raw JSON to the
	// browser, where the TypeScript types decode it. Nil when the
	// event isn't a classified failure.
	Classification json.RawMessage `json:"classification,omitempty"`
}

// FailedEnvs is failedEnvs of a stored row.
func (e NotificationEvent) FailedEnvs() []string {
	return strings.Split(cmp.Or(e.Extra["envs"], e.Extra["env"], "production"), ",")
}

// notificationEventCap bounds one page of the feed.
const notificationEventCap = 200

const (
	// notificationProjectCap: rows of activity (successes, info) kept per
	// project.
	notificationProjectCap = 200
	// notificationProblemCap: rows of problemClass kept per project.
	notificationProblemCap = 500
	// openEventsMax bounds ListAllOpenNotificationEvents.
	openEventsMax = 20000
	// openProblemMaxAge: a problem nothing ever closed goes after this.
	openProblemMaxAge = 90 * 24 * time.Hour
)

// problemClass is the cheap part of attentionPredicate: rows that may need
// someone, whether or not a later row closed them. The types it names last
// tell what kuso or a person did, warn or not; there is nothing to do about
// them.
const problemClass = `(("severity" IN ('warn','error') OR "type" IN ('alert.fired', 'update.available'))
	AND "type" NOT IN ('access.production_rule', 'deploy.rolledback', 'preview.reclaimed'))`

// PruneNotificationEvents deletes events whose createdAt is older
// than `before`, except problems still open (attentionPredicate) younger
// than openProblemMaxAge. Returns the number of rows removed. Called from
// the daily cleanup goroutine in cmd/kuso-server.
func (d *DB) PruneNotificationEvents(ctx context.Context, before time.Time) (int64, error) {
	const layout = "2006-01-02 15:04:05"
	res, err := d.ExecContext(ctx,
		`DELETE FROM "NotificationEvent" WHERE "createdAt" < $1 AND ("createdAt" < $2 OR NOT `+attentionPredicate+`)`,
		before.UTC().Format(layout), time.Now().Add(-openProblemMaxAge).UTC().Format(layout),
	)
	if err != nil {
		return 0, fmt.Errorf("prune notification events: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// InsertNotificationEvent appends one row + prunes anything older
// than the most recent `notificationEventCap` rows. Idempotent
// pruning means the table never exceeds the cap by more than the
// in-flight insert count between transactions (negligible for the
// kuso workload).
func (d *DB) InsertNotificationEvent(ctx context.Context, e NotificationEvent) error {
	return insertNotificationEvent(ctx, d, e)
}

// RecordNotification writes an event's feed row (nil for none) and one outbox
// row per channel, all or nothing, so a caller that retries after an error
// can't send to a channel twice.
func (d *DB) RecordNotification(ctx context.Context, feed *NotificationEvent, channels []string, eventType string, payload []byte) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("record notification: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	for _, id := range channels {
		if _, err := enqueueOutbox(ctx, tx, id, eventType, payload); err != nil {
			return err
		}
	}
	if feed != nil {
		if err := insertNotificationEvent(ctx, tx, *feed); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("record notification: %w", err)
	}
	return nil
}

type notificationWriter interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func insertNotificationEvent(ctx context.Context, d notificationWriter, e NotificationEvent) error {
	extraJSON := ""
	if len(e.Extra) > 0 {
		b, _ := json.Marshal(e.Extra)
		extraJSON = string(b)
	}
	if e.Severity == "" {
		e.Severity = "info"
	}
	// Classification rides through as a JSONB column when present.
	// Stored as the typed wire shape (kind/tab/summary/lineHint/lineNum)
	// so the browser handler doesn't need to re-derive it on every
	// list call.
	var classification any // any → driver picks string OR nil for NULL
	if len(e.Classification) > 0 {
		classification = string(e.Classification)
	}
	// INSERT + cap-prune as ONE statement via a CTE. This replaces the
	// former explicit 2-statement BEGIN/…/COMMIT transaction, which
	// serialised every emitting goroutine on the DB (two round-trips +
	// a held connection per event). Emit is called from build/health/
	// node watchers, and under a build storm (50+ events/sec during a
	// deploy burst) that per-event txn became the bottleneck.
	//
	// A single CTE is atomic on its own — no explicit transaction
	// needed — and closes the interleave race the transaction guarded
	// against: the INSERT and the prune's subquery run under one
	// statement snapshot, so two concurrent Emits can no longer sequence
	// as insert(G1) → prune(G2 over a snapshot missing G1's row) and
	// delete a row the user was supposed to see. The data-modifying CTE
	// snapshot means the prune's subquery does NOT observe this call's
	// own just-inserted row, so steady-state the table sits at cap+1
	// rather than exactly cap — within the documented "never exceeds the
	// cap by more than the in-flight insert count" tolerance, and it
	// never grows unbounded.
	//
	// The prune deletes everything below the cap-th id from the top.
	// The id is monotonic so the "newest N" set is just the highest N
	// ids; the OFFSET form lets the planner stop after scanning N rows
	// of the descending PK b-tree (vs the old O(n log n) NOT IN, which
	// Postgres had to materialise and which locked the table during
	// build storms).
	//
	// A prune failure can't partially apply here (single statement), so
	// there's no "commit the INSERT but skip the prune" fallback to make
	// — either both land or neither does, and a hard failure surfaces as
	// the error below (Emit logs + proceeds; the feed row is the load-
	// bearing part and a retry lands it).
	// The cap is per project and class (see the file comment): rows of
	// other projects are never touched here.
	if _, err := d.ExecContext(ctx, `
		WITH inserted AS (
			INSERT INTO "NotificationEvent" ("type","title","body","severity","project","service","url","extra","classification")
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		)
		DELETE FROM "NotificationEvent"
		WHERE "project" IS NOT DISTINCT FROM $5 AND (
			(NOT `+problemClass+` AND "id" < (
				SELECT "id" FROM "NotificationEvent" WHERE "project" IS NOT DISTINCT FROM $5 AND NOT `+problemClass+`
				ORDER BY "id" DESC LIMIT 1 OFFSET $10))
			OR (`+problemClass+` AND "id" < (
				SELECT "id" FROM "NotificationEvent" WHERE "project" IS NOT DISTINCT FROM $5 AND `+problemClass+`
				ORDER BY "id" DESC LIMIT 1 OFFSET $11)))`,
		e.Type, e.Title, e.Body, e.Severity, e.Project, e.Service, e.URL, extraJSON, classification,
		notificationProjectCap, notificationProblemCap,
	); err != nil {
		return fmt.Errorf("insert notification event: %w", err)
	}
	return nil
}

// attentionPredicate selects the events a person should act on: rows of
// problemClass that nothing has closed since. Successes (build succeeded,
// recovered, backup ok) are activity, not attention. Keep in sync with web
// lib/notification-attention.ts.
//
// A problem is closed by a newer row: a crash by its recovery, an alert by its
// all-clear, a failed build by the next deploy, a failed run or backup by the
// next good one. The closing row itself never needs attention, even when it
// keeps its problem's type (extra.state "resolved").
//
// Looking for that row per problem took seconds on a full table. Instead
// "closer", built once per query, maps every key something was closed under
// (closerKeys) to the newest id that did. A problem is split into the parts
// that have to recover (problemParts: the environments of a build, the targets
// of an alert, the services of an outage), and is open while one of them finds
// no newer id (partClosed).
var attentionPredicate = `(` + problemClass + ` AND "type" NOT IN ('build.succeeded', 'build.superseded') AND EXISTS (
	SELECT 1 FROM (SELECT *, unnest(` + problemParts + `) AS part, (` + closerMap + `) AS closer FROM ` + problemRow + ` OFFSET 0) q
	WHERE NOT ` + partClosed + ` AND NOT ` + closedByID + `
	  AND ("NotificationEvent"."createdAt" > CURRENT_TIMESTAMP - INTERVAL '7 days' OR NOT ` + staleNotice + `)))`

const closerMap = `SELECT jsonb_object_agg(k, last) FROM (
	SELECT k, max("id") AS last FROM (SELECT "id", unnest(` + closerKeys + `) AS k FROM ` + closerRows + ` OFFSET 0) keys
	WHERE k IS NOT NULL GROUP BY k) closers`

// closerRows and problemRow (one row, of the outer query's) have what the keys
// are made of: x is the extras, e the environment ("" when none is named), p
// and s the project and service, ps the two as a scope. OFFSET 0 keeps
// Postgres from parsing "extra" again for every use.
const closerRows = `(SELECT *, p || '|' || s || '|' AS ps, COALESCE(x->>'env', '') AS e FROM (
	SELECT "id", "type", "severity", "body", COALESCE("project", '') AS p, COALESCE("service", '') AS s, NULLIF("extra", '')::jsonb AS x
	FROM "NotificationEvent" WHERE "type" IN (
		'pod.recovered', 'uptime.recovered', 'node.recovered', 'platform.recovered', 'build.succeeded',
		'deploy.rolledback', 'deps.failing', 'run.succeeded', 'cron.failed', 'backup.succeeded', 'preview.reclaimed',
		'security.vulnerabilities_found', 'node.updates-available', 'node.updates-applied', 'alert.fired',
		'addon.recovered', 'security.addon_image_updated', 'update.available', 'update.failed', 'update.partial') OFFSET 0) r
	WHERE "type" NOT IN ('alert.fired', 'cron.failed') OR x->>'state' = 'resolved' OFFSET 0) r`

const problemRow = `(SELECT *, p || '|' || s || '|' AS ps, COALESCE(x->>'env', '') AS e, ` + deployProblem + ` AS deploy
	FROM (SELECT COALESCE("NotificationEvent"."project", '') AS p, COALESCE("NotificationEvent"."service", '') AS s,
		NULLIF("NotificationEvent"."extra", '')::jsonb AS x OFFSET 0) r
	WHERE COALESCE(x->>'state', '') <> 'resolved' OFFSET 0) r`

// uptimeServices are the services an uptime row lists. Rows from before
// v0.58.1 list them only in the body, at most 8.
const uptimeServices = `COALESCE(string_to_array(NULLIF(x->>'services', ''), ','),
	ARRAY(SELECT m[1] FROM regexp_matches("body", '^• ([^: ]+)', 'gn') m WHERE m[1] NOT LIKE '…%'))`

// closerKeys are the keys a row closes problems under. A push that built
// several services posts one build.succeeded without a service, whose
// "deployed" lists every "service/env" it reached; one with "notDeployed"
// deployed nothing. "closes" names rows by id.
const closerKeys = `(CASE "type"
	WHEN 'pod.recovered' THEN ARRAY['pod|' || ps || e, 'pod|' || ps || '*']
	WHEN 'uptime.recovered' THEN ARRAY(SELECT 'up|' || p || '|' || svc || '|' || env
		FROM unnest(CASE WHEN s <> '' THEN ARRAY[s] ELSE ` + uptimeServices + ` || ARRAY[''] END) svc, unnest(ARRAY[e, '*']) env)
	WHEN 'node.recovered' THEN ARRAY['node|' || ps || (x->>'node'), CASE WHEN "severity" = 'info' THEN 'nodeup|' || p || '|' || (x->>'node') END]
	WHEN 'platform.recovered' THEN ARRAY['platform|' || ps || (x->>'component')]
	WHEN 'build.succeeded' THEN CASE
		WHEN x ? 'deployed' THEN ARRAY(SELECT 'deploy|' || p || '|' || split_part(t, '/', 1) || '|' || split_part(t, '/', 2)
			FROM unnest(string_to_array(x->>'deployed', ',')) t WHERE s IN ('', split_part(t, '/', 1)))
			|| ARRAY(SELECT 'preview|' || p || '|' || split_part(t, '/', 2) FROM unnest(string_to_array(x->>'deployed', ',')) t)
		WHEN x ? 'notDeployed' THEN NULL
		ELSE ARRAY['deploy|' || ps || e, 'preview|' || p || '|' || e] END
	WHEN 'preview.reclaimed' THEN ARRAY['preview|' || p || '|' || e]
	WHEN 'addon.recovered' THEN ARRAY['addon|' || p || '|' || (x->>'addon')]
	WHEN 'security.addon_image_updated' THEN ARRAY[CASE WHEN "severity" = 'info' THEN 'image|' || p || '|' || (x->>'addon') END]
	WHEN 'update.available' THEN ARRAY['update|available', CASE WHEN x->>'state' = 'resolved' THEN 'update|failed' END, CASE WHEN x ? 'clean' THEN 'update|partial' END]
	WHEN 'update.failed' THEN ARRAY['update|failed']
	WHEN 'update.partial' THEN ARRAY['update|failed', 'update|partial']
	WHEN 'deploy.rolledback' THEN ARRAY['rollback|' || ps || e, 'rollback|' || ps || '*']
	WHEN 'deps.failing' THEN ARRAY['bump|' || ps || (x->>'branch')]
	WHEN 'run.succeeded' THEN ARRAY['run|' || ps || e || '|' || COALESCE('c' || (x->>'command'), 'n'), 'run|' || ps || '*|' || COALESCE('c' || (x->>'command'), 'n'),
		'run|' || ps || e || '|*', 'run|' || ps || '*|*']
	WHEN 'cron.failed' THEN ARRAY['cron|' || ps || (x->>'cron')]
	WHEN 'backup.succeeded' THEN ARRAY['backup|' || p, ` + backupKey + `]
	WHEN 'security.vulnerabilities_found' THEN ARRAY[CASE WHEN p = '' AND s = '' AND x ? 'digest' THEN 'cves' END]
	WHEN 'node.updates-available' THEN ARRAY['updates|' || p]
	WHEN 'node.updates-applied' THEN ARRAY[CASE WHEN "severity" = 'info' THEN 'nodeup|' || p || '|' || (x->>'node') END]
	WHEN 'alert.fired' THEN ARRAY(SELECT 'target|' || (x->>'rule_id') || '|' || t FROM unnest(string_to_array(NULLIF(x->>'targets', ''), ',')) t)
		|| CASE WHEN COALESCE(x->>'partial', '') = '' THEN 'alert|' || p || '|' || (x->>'rule_id') END
	END || CASE WHEN x ? 'closes' THEN string_to_array('closes,id|' || replace(x->>'closes', ',', ',id|'), ',') END)`

// backupKey says which backup it was. The platform's own names no kind: any
// later good one closes it.
const backupKey = `'backup|' || p || '|' || (x->>'kind') || '|' || COALESCE(x->>'addon', '') || '|' || COALESCE(x->>'environment', '') || '|' || COALESCE(x->>'volume', '')`

// deployProblem: a failure the next deploy of the service settles.
const deployProblem = `CASE "NotificationEvent"."type" WHEN 'build.failed' THEN TRUE WHEN 'build.cancelled' THEN TRUE
	WHEN 'security.deploy_blocked' THEN TRUE WHEN 'deploy.regressed' THEN TRUE
	WHEN 'run.failed' THEN COALESCE(x->>'kind' = 'release', FALSE)
	WHEN 'deps.failing' THEN (` + bumpBranch + `) IS NULL ELSE FALSE END`

// problemParts: a failed deploy names "envs" when it lands in several
// environments. A row that names none, from before v0.58 or with targets
// kuso could not read, counts as production's. An outage too long to list
// is one part, closed as a whole.
const problemParts = `(CASE
	WHEN deploy THEN string_to_array(COALESCE(NULLIF(x->>'envs', ''), NULLIF(e, ''), 'production'), ',')
	WHEN "NotificationEvent"."type" = 'alert.fired' AND x->>'targets' <> '' THEN string_to_array(x->>'targets', ',')
	WHEN "NotificationEvent"."type" <> 'uptime.down' THEN ARRAY[NULL::text]
	WHEN s <> '' THEN ARRAY[s]
	WHEN x->>'services' <> '' OR "NotificationEvent"."body" ~ '^• ' AND "NotificationEvent"."body" !~ '• …' THEN ` + uptimeServices + `
	ELSE ARRAY[''] END)`

// closedLater: something newer closed this key. A NULL key was never closed.
func closedLater(key string) string {
	return `COALESCE((closer->>(` + key + `))::bigint > "NotificationEvent"."id", FALSE)`
}

// closedLaterInEnv: key, up to the environment, was closed for this one. A row
// that names no environment is about any of them: a closer files under '*' too,
// which is where a problem without one looks, and a problem with one also looks
// under the empty name.
func closedLaterInEnv(key, rest string) string {
	return `CASE WHEN e = '' THEN ` + closedLater(key+` || '*'`+rest) + ` ELSE ` + closedLater(key+` || e`+rest) + ` OR ` + closedLater(key+rest) + ` END`
}

// partClosed. A push event kuso could not handle names no project; only
// "closes" ends it.
var partClosed = `CASE
	WHEN deploy THEN CASE WHEN p = '' AND "NotificationEvent"."type" = 'build.failed' THEN FALSE
		ELSE ` + closedLater(`'deploy|' || ps || part`) + ` OR ` + closedLater(`'deploy|' || ps`) + `
		  OR "NotificationEvent"."type" = 'deploy.regressed' AND ` + closedLaterInEnv(`'rollback|' || ps`, ``) + ` END
	ELSE CASE "NotificationEvent"."type"
	WHEN 'run.failed' THEN CASE WHEN x->>'command' IS NULL THEN ` + closedLaterInEnv(`'run|' || ps`, ` || '|*'`) + `
		ELSE ` + closedLaterInEnv(`'run|' || ps`, ` || '|c' || (x->>'command')`) + ` OR ` + closedLaterInEnv(`'run|' || ps`, ` || '|n'`) + ` END
	WHEN 'pod.crashed' THEN ` + closedLaterInEnv(`'pod|' || ps`, ``) + `
	WHEN 'uptime.down' THEN ` + closedLaterInEnv(`'up|' || p || '|' || part || '|'`, ``) + `
	WHEN 'alert.fired' THEN ` + closedLater(`'alert|' || p || '|' || `+alertRuleID) + ` OR ` + closedLater(`'target|' || (x->>'rule_id') || '|' || part`) + `
	WHEN 'backup.failed' THEN ` + closedLater(`COALESCE(`+backupKey+`, 'backup|' || p)`) + `
	WHEN 'cron.failed' THEN ` + closedLater(`'cron|' || ps || COALESCE(x->>'cron', regexp_replace("NotificationEvent"."title", '^.*/', ''))`) + `
	WHEN 'deps.failing' THEN ` + closedLater(`'bump|' || ps || `+bumpBranch) + `
	WHEN 'node.unreachable' THEN ` + closedLater(`'node|' || ps || (x->>'node')`) + `
	WHEN 'node.updates-available' THEN ` + closedLater(`'updates|' || p`) + `
	WHEN 'node.updates-applied' THEN ` + closedLater(`'nodeup|' || p || '|' || (x->>'node')`) + `
	WHEN 'security.vulnerabilities_found' THEN ` + closedLater(`'cves'`) + `
	WHEN 'addon.crashed' THEN ` + closedLater(`'addon|' || p || '|' || (x->>'addon')`) + `
	WHEN 'security.addon_image_updated' THEN COALESCE(x->>'reindex', '') = '' AND "NotificationEvent"."title" NOT LIKE '%indexes need a rebuild%'
	  AND ` + closedLater(`'image|' || p || '|' || (x->>'addon')`) + `
	WHEN 'preview.reclaim_soon' THEN ` + closedLater(`'preview|' || p || '|' || e`) + `
	WHEN 'update.available' THEN ` + closedLater(`'update|available'`) + `
	WHEN 'update.rejected' THEN ` + closedLater(`'update|available'`) + `
	WHEN 'update.failed' THEN ` + closedLater(`'update|failed'`) + `
	WHEN 'update.partial' THEN ` + closedLater(`'update|partial'`) + `
	ELSE "NotificationEvent"."type" IN ('platform.unhealthy', 'ingress.down', 'alert.engine_degraded')
	  AND ` + closedLater(`'platform|' || ps || `+platformRecoveryComponent) + ` END END`

// closedByID: a later row named this one in "closes".
const closedByID = `COALESCE(closer ? 'closes' AND closer ? ('id|' || "NotificationEvent"."id"), FALSE)`

// staleNotice, asked of rows over a week old: problems that may never get a
// closing row stop needing attention with age. An alert without a rule and a
// push event the sender no longer offers to send again (GitHub keeps them 3
// days) do so after a week. A bump branch or a preview that may be gone, and a
// command nobody ran again, after two.
const staleNotice = `CASE
	WHEN "NotificationEvent"."type" = 'alert.fired' THEN ` + alertRuleID + ` IS NULL
	WHEN "NotificationEvent"."type" = 'build.failed' AND p = '' THEN TRUE
	WHEN (` + bumpBranch + `) IS NOT NULL OR "NotificationEvent"."type" = 'run.failed' OR CASE WHEN deploy THEN part ELSE e END LIKE 'preview-%'
	  THEN "NotificationEvent"."createdAt" < CURRENT_TIMESTAMP - INTERVAL '14 days'
	ELSE FALSE END`

// alertRuleID is what an alert's all-clear is matched on. Built-in alerts
// sent before v0.58 carry no rule_id; theirs is worked out from what they
// do carry, so the all-clear a newer server sends closes them too.
const alertRuleID = `COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'rule_id', CASE
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb->>'kind' = 'capacity.forecast' THEN
		  COALESCE('forecast:pvc:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'namespace') || '/' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'pvc'),
		    'forecast:node:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'node') || ':disk')
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb ? 'queued' THEN 'builds:backlog'
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb ? 'pvc' THEN
		  COALESCE('dbpvc:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'namespace') || '/' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'pvc'),
		    'pvc:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'pvc') || ':full')
		WHEN NULLIF("NotificationEvent"."extra", '')::jsonb ? 'node' THEN 'node:' || (NULLIF("NotificationEvent"."extra", '')::jsonb->>'node') || ':disk-pressure'
		WHEN "NotificationEvent"."title" LIKE '% Alert · Missing objects%' THEN 'missing-objects:' || split_part("NotificationEvent"."body", ' ', 1)
	END)`

// bumpBranch is the branch of a dependency bump that doesn't build, NULL
// for any other row. Rows from before v0.58 name it only in the body.
const bumpBranch = `CASE WHEN "NotificationEvent"."type" = 'deps.failing' THEN COALESCE(
		NULLIF("NotificationEvent"."extra", '')::jsonb->>'branch',
		CASE WHEN "NotificationEvent"."body" LIKE '% doesn''t build: %' THEN split_part("NotificationEvent"."body", ' ', 1) END) END`

// platformRecoveryComponent is the platform.recovered component that
// closes a platform.unhealthy, ingress.down or alert.engine_degraded row.
// platform.unhealthy recovers under its own component; the ingress and
// alert-engine emitters recover under fixed names (alerts/platform.go,
// uptime/ingress.go, uptime/external.go), keyed here by the down event's
// source.
const platformRecoveryComponent = `CASE "NotificationEvent"."type"
		  WHEN 'platform.unhealthy' THEN NULLIF("NotificationEvent"."extra", '')::jsonb->>'component'
		  WHEN 'alert.engine_degraded' THEN CASE NULLIF("NotificationEvent"."extra", '')::jsonb->>'source'
		    WHEN 'rules' THEN 'alert engine (rules)' ELSE 'alert engine (Prometheus)' END
		  ELSE CASE NULLIF("NotificationEvent"."extra", '')::jsonb->>'source'
		    WHEN 'traffic stopped' THEN 'ingress traffic'
		    WHEN '5xx on every host' THEN 'ingress (5xx on every host)'
		    WHEN 'probe through Traefik' THEN 'ingress (Traefik)'
		    WHEN 'external path' THEN 'ingress (external path)'
		  END
		END`

// ListNotificationEvents returns the newest `limit` events (clamped
// to the table cap). When unreadOnly is true, only events with
// readAt IS NULL are returned.
func (d *DB) ListNotificationEvents(ctx context.Context, limit int, unreadOnly bool) ([]NotificationEvent, error) {
	return d.listNotificationEvents(ctx, limit, unreadOnly, false, "")
}

// ListNotificationEventsInProject is the newest `limit` events of one
// project, filtered in SQL so a busy instance can't push the project's
// events out of the page.
func (d *DB) ListNotificationEventsInProject(ctx context.Context, project string, limit int, attentionOnly bool) ([]NotificationEvent, error) {
	if project == "" {
		return []NotificationEvent{}, nil
	}
	return d.listNotificationEvents(ctx, limit, false, attentionOnly, project)
}

// ListAttentionNotificationEvents is ListNotificationEvents narrowed to
// attentionPredicate, so the bell's "Needs attention" view isn't
// crowded out of its page by a burst of successes.
func (d *DB) ListAttentionNotificationEvents(ctx context.Context, limit int) ([]NotificationEvent, error) {
	return d.listNotificationEvents(ctx, limit, false, true, "")
}

// ListOpenNotificationEvents returns the events of the given types that
// still need attention (no later recovery closed them), newest first. A
// leader that keeps the matching "is down" state in memory seeds it from
// here, so a restart doesn't lose the recovery that closes the row.
func (d *DB) ListOpenNotificationEvents(ctx context.Context, types []string) ([]NotificationEvent, error) {
	if len(types) == 0 {
		return []NotificationEvent{}, nil
	}
	return d.listNotificationEventsWhere(ctx, notificationEventCap, false, true, nil, types)
}

// ListAllOpenNotificationEvents returns every event that still needs
// attention, whatever its type and however many there are.
func (d *DB) ListAllOpenNotificationEvents(ctx context.Context) ([]NotificationEvent, error) {
	return d.listNotificationEventsWhere(ctx, openEventsMax, false, true, nil, nil)
}

// ListOpenNotificationEventsInProject is ListOpenNotificationEvents of one
// project, "" being the platform's own events.
func (d *DB) ListOpenNotificationEventsInProject(ctx context.Context, project string, types []string) ([]NotificationEvent, error) {
	return d.listNotificationEventsWhere(ctx, notificationEventCap, false, true, &project, types)
}

// OpenAlert is a fired alert that still needs attention.
type OpenAlert struct {
	RuleID, Project, Severity string
}

// OpenAlerts returns the alert.fired rows that still need attention and
// have a rule, newest first.
func (d *DB) OpenAlerts(ctx context.Context) ([]OpenAlert, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+alertRuleID+`, COALESCE("project", ''), "severity" FROM "NotificationEvent"
		WHERE "type" = 'alert.fired' AND `+alertRuleID+` IS NOT NULL AND `+attentionPredicate+` ORDER BY "id" DESC LIMIT 500`)
	if err != nil {
		return nil, fmt.Errorf("list open alerts: %w", err)
	}
	defer rows.Close()
	var out []OpenAlert
	for rows.Next() {
		var a OpenAlert
		if err := rows.Scan(&a.RuleID, &a.Project, &a.Severity); err != nil {
			return nil, fmt.Errorf("scan open alert: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// listNotificationEvents: project "" = every project.
func (d *DB) listNotificationEvents(ctx context.Context, limit int, unreadOnly, attentionOnly bool, project string) ([]NotificationEvent, error) {
	var in *string
	if project != "" {
		in = &project
	}
	return d.listNotificationEventsWhere(ctx, limit, unreadOnly, attentionOnly, in, nil)
}

// listNotificationEventsWhere: project nil = every project.
func (d *DB) listNotificationEventsWhere(ctx context.Context, limit int, unreadOnly, attentionOnly bool, project *string, types []string) ([]NotificationEvent, error) {
	if limit != openEventsMax && (limit <= 0 || limit > notificationEventCap) {
		limit = notificationEventCap
	}
	q := `SELECT "id","type","title","body","severity","project","service","url","extra","createdAt","readAt","classification"
	      FROM "NotificationEvent" WHERE TRUE`
	if unreadOnly {
		q += ` AND "readAt" IS NULL`
	}
	if attentionOnly {
		q += ` AND ` + attentionPredicate
	}
	args := []any{limit}
	if project != nil {
		args = append(args, *project)
		if *project == "" {
			q += fmt.Sprintf(` AND COALESCE("project", '') = $%d`, len(args))
		} else {
			q += fmt.Sprintf(` AND "project" = $%d`, len(args))
		}
	}
	if types != nil {
		args = append(args, pq.Array(types))
		q += fmt.Sprintf(` AND "type" = ANY($%d)`, len(args))
	}
	q += ` ORDER BY "id" DESC LIMIT $1`
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list notification events: %w", err)
	}
	defer rows.Close()
	out := []NotificationEvent{}
	for rows.Next() {
		var e NotificationEvent
		var body, project, service, url, extra, classification sql.NullString
		var created, read sql.NullTime
		if err := rows.Scan(&e.ID, &e.Type, &e.Title, &body, &e.Severity,
			&project, &service, &url, &extra, &created, &read, &classification); err != nil {
			return nil, fmt.Errorf("scan notification event: %w", err)
		}
		e.Body = body.String
		e.Project = project.String
		e.Service = service.String
		e.URL = url.String
		if extra.Valid && extra.String != "" {
			_ = json.Unmarshal([]byte(extra.String), &e.Extra)
		}
		if classification.Valid && classification.String != "" {
			e.Classification = json.RawMessage(classification.String)
		}
		if created.Valid {
			e.CreatedAt = created.Time
		}
		if read.Valid {
			t := read.Time
			e.ReadAt = &t
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ListNotificationEventsForProjects returns the newest `limit` events
// whose project is in the given allowlist. Non-admin callers see
// only events scoped to projects they're a member of; admins should
// use ListNotificationEvents to see everything. Empty projects =>
// empty result.
//
// readAt is dropped from the projection because the per-user read
// model doesn't exist yet (the column is a single global flag); a
// non-admin feed is fire-and-forget so we don't show stale read
// state from another user's clicks.
func (d *DB) ListNotificationEventsForProjects(ctx context.Context, limit int, projects []string, attentionOnly bool) ([]NotificationEvent, error) {
	if limit <= 0 || limit > notificationEventCap {
		limit = notificationEventCap
	}
	if len(projects) == 0 {
		return []NotificationEvent{}, nil
	}
	// Cap the IN-clause size. Postgres's max_function_args is
	// 32,767 — far above realistic project memberships in a single-
	// tenant install (tens at most). But an attacker who somehow
	// inflates the tenancy table could trigger a degraded query
	// plan; truncate to the first 500 projects (alphabetised, so
	// the cut is deterministic). B8 in followup review.
	const maxIN = 500
	if len(projects) > maxIN {
		projects = projects[:maxIN]
	}
	// Build a $N placeholder list. We use sql.NamedArg-style numbered
	// placeholders inline because the prismaTime/lib-pq driver
	// rewriter doesn't expand IN ? with a slice for us.
	placeholders := make([]string, len(projects))
	args := make([]any, 0, len(projects)+1)
	for i, p := range projects {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args = append(args, p)
	}
	args = append(args, limit)
	q := fmt.Sprintf(`
		SELECT "id","type","title","body","severity","project","service","url","extra","createdAt","readAt","classification"
		FROM "NotificationEvent"
		WHERE "project" IN (%s)%s
		ORDER BY "id" DESC
		LIMIT $%d
	`, joinComma(placeholders), attentionClause(attentionOnly), len(projects)+1)
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list scoped notification events: %w", err)
	}
	defer rows.Close()
	out := []NotificationEvent{}
	for rows.Next() {
		var e NotificationEvent
		var body, project, service, url, extra, classification sql.NullString
		var created, read sql.NullTime
		if err := rows.Scan(&e.ID, &e.Type, &e.Title, &body, &e.Severity,
			&project, &service, &url, &extra, &created, &read, &classification); err != nil {
			return nil, fmt.Errorf("scan notification event: %w", err)
		}
		e.Body = body.String
		e.Project = project.String
		e.Service = service.String
		e.URL = url.String
		if extra.Valid && extra.String != "" {
			_ = json.Unmarshal([]byte(extra.String), &e.Extra)
		}
		if classification.Valid && classification.String != "" {
			e.Classification = json.RawMessage(classification.String)
		}
		if created.Valid {
			e.CreatedAt = created.Time
		}
		if read.Valid {
			t := read.Time
			e.ReadAt = &t
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountUnreadNotificationEvents is the cheap query the bell icon
// uses to render the unread badge.
func (d *DB) CountUnreadNotificationEvents(ctx context.Context) (int, error) {
	row := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM "NotificationEvent" WHERE "readAt" IS NULL`)
	var n int
	if err := row.Scan(&n); err != nil {
		return 0, fmt.Errorf("count unread: %w", err)
	}
	return n, nil
}

// MarkAllNotificationEventsRead stamps readAt=now() on every unread
// row. Called when the user opens the bell popover.
func (d *DB) MarkAllNotificationEventsRead(ctx context.Context) error {
	_, err := d.ExecContext(ctx, `UPDATE "NotificationEvent" SET "readAt" = CURRENT_TIMESTAMP WHERE "readAt" IS NULL`)
	if err != nil {
		return fmt.Errorf("mark all read: %w", err)
	}
	return nil
}

// ClearAllNotificationEvents wipes the entire feed. Called from the
// "Clear" button in the bell popover. The next event the dispatcher
// emits will land cleanly into an empty table — no race with the
// per-insert prune since that prune only looks at id-cap, not by
// timestamp.
func (d *DB) ClearAllNotificationEvents(ctx context.Context) (int64, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM "NotificationEvent"`)
	if err != nil {
		return 0, fmt.Errorf("clear all notification events: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// Per-user read state for the bell feed. The NotificationEvent.readAt
// column is one global flag, so one admin opening the bell cleared the
// unread dot for every admin. Each user instead keeps a watermark in the
// Setting table: events with id <= the mark are read for that user.
const notificationReadMarkPrefix = "notifications.readUpTo."

// notificationReadMark returns userID's watermark and when it was set.
// No row = nothing read.
func (d *DB) notificationReadMark(ctx context.Context, userID string) (int64, time.Time, error) {
	var v string
	var at time.Time
	err := d.QueryRowContext(ctx, `SELECT value, "updatedAt" FROM "Setting" WHERE key = $1`,
		notificationReadMarkPrefix+userID).Scan(&v, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, time.Time{}, nil
	}
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read notification mark: %w", err)
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, time.Time{}, nil
	}
	return id, at, nil
}

// ListNotificationEventsForUser is ListNotificationEvents with readAt
// (and the unread filter) taken from userID's own watermark.
func (d *DB) ListNotificationEventsForUser(ctx context.Context, userID string, limit int, unreadOnly, attentionOnly bool) ([]NotificationEvent, error) {
	return d.ListNotificationEventsForUserInProject(ctx, userID, "", limit, unreadOnly, attentionOnly)
}

// ListNotificationEventsForUserInProject narrows ListNotificationEventsForUser
// to one project ("" = all).
func (d *DB) ListNotificationEventsForUserInProject(ctx context.Context, userID, project string, limit int, unreadOnly, attentionOnly bool) ([]NotificationEvent, error) {
	mark, at, err := d.notificationReadMark(ctx, userID)
	if err != nil {
		return nil, err
	}
	all, err := d.listNotificationEvents(ctx, limit, false, attentionOnly, project)
	if err != nil {
		return nil, err
	}
	out := make([]NotificationEvent, 0, len(all))
	for _, e := range all {
		e.ReadAt = nil
		if e.ID <= mark {
			if unreadOnly {
				continue
			}
			t := at
			e.ReadAt = &t
		}
		out = append(out, e)
	}
	return out, nil
}

// CountUnreadNotificationEventsForUser counts events above userID's
// mark; attentionOnly leaves successes out of the count.
func (d *DB) CountUnreadNotificationEventsForUser(ctx context.Context, userID string, attentionOnly bool) (int, error) {
	mark, _, err := d.notificationReadMark(ctx, userID)
	if err != nil {
		return 0, err
	}
	var n int
	q := `SELECT COUNT(*) FROM "NotificationEvent" WHERE "id" > $1` + attentionClause(attentionOnly)
	if err := d.QueryRowContext(ctx, q, mark).Scan(&n); err != nil {
		return 0, fmt.Errorf("count unread: %w", err)
	}
	return n, nil
}

func attentionClause(on bool) string {
	if on {
		return ` AND ` + attentionPredicate
	}
	return ""
}

// MarkNotificationEventsReadForUser moves userID's mark to the newest
// event.
func (d *DB) MarkNotificationEventsReadForUser(ctx context.Context, userID string) error {
	_, err := d.ExecContext(ctx, `
		INSERT INTO "Setting" (key, value, "updatedAt", "updatedBy")
		SELECT $1, COALESCE(MAX("id"), 0)::text, $2, $3 FROM "NotificationEvent"
		ON CONFLICT (key) DO UPDATE
		   SET value = EXCLUDED.value, "updatedAt" = EXCLUDED."updatedAt", "updatedBy" = EXCLUDED."updatedBy"`,
		notificationReadMarkPrefix+userID, time.Now().UTC(), userID)
	if err != nil {
		return fmt.Errorf("mark read: %w", err)
	}
	return nil
}
