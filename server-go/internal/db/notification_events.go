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
	// openProblemMaxAge: a problem nothing ever closed goes after this.
	openProblemMaxAge = 90 * 24 * time.Hour
)

// problemClass is the cheap part of attentionPredicate: rows that may need
// someone, whether or not a later row closed them.
const problemClass = `("severity" IN ('warn','error') OR "type" = 'alert.fired' OR "type" = 'update.available' OR "type" LIKE 'security.%')`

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

// attentionPredicate selects the events a person should act on:
// failures and warnings, fired alerts, security findings and kuso
// update notices. Successes (build succeeded, recovered, backup ok)
// are activity, not attention. Keep in sync with web
// lib/notification-attention.ts.
//
// A problem whose episode has since closed — a crash followed by its
// recovery, an alert followed by its resolution, an uptime failure
// followed by its recovery, a node back online, a platform component,
// ingress path or the alert engine recovered — is no longer attention,
// and neither is the closing row itself (an alert's all-clear keeps the
// alert.fired type for channel delivery). A rule firing for several
// targets closes a fire row once every target it named ("targets") has
// had its own all-clear, even while the rule keeps firing for others.
// The CASE pins the order: the single-probe full all-clear check runs
// first, so the per-target walk only sees the few fire rows it leaves.
// The rest closes by outcome (closedByOutcome): a failed build by the next
// deploy, a failed run or backup by the next good one.
const attentionPredicate = `(("severity" IN ('warn','error') OR "type" = 'alert.fired' OR "type" = 'update.available' OR "type" LIKE 'security.%')
	AND "type" NOT IN ('build.succeeded', 'build.superseded')
	AND COALESCE(NULLIF("extra", '')::jsonb->>'state', '') <> 'resolved'
	AND NOT ("type" = 'alert.fired' AND CASE WHEN EXISTS (
		SELECT 1 FROM "NotificationEvent" r
		WHERE r."type" = 'alert.fired'
		  AND NULLIF(r."extra", '')::jsonb->>'rule_id' = ` + alertRuleID + `
		  AND COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id"
		  AND r."project" IS NOT DISTINCT FROM "NotificationEvent"."project"
		  AND NULLIF(r."extra", '')::jsonb->>'state' = 'resolved'
		  AND COALESCE(NULLIF(r."extra", '')::jsonb->>'partial', '') = '')
	  THEN TRUE
	  ELSE COALESCE(NULLIF("extra", '')::jsonb->>'targets', '') <> ''
		AND NOT EXISTS (
			SELECT 1 FROM unnest(string_to_array(NULLIF("NotificationEvent"."extra", '')::jsonb->>'targets', ',')) AS tgt(name)
			WHERE NOT EXISTS (
				SELECT 1 FROM "NotificationEvent" p
				WHERE p."id" > "NotificationEvent"."id" AND p."type" = 'alert.fired'
				  AND NULLIF(p."extra", '')::jsonb->>'state' = 'resolved'
				  AND COALESCE(NULLIF(p."extra", '')::jsonb->>'targets', '') <> ''
				  AND NULLIF(p."extra", '')::jsonb->>'rule_id' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'rule_id'
				  AND tgt.name = ANY(string_to_array(NULLIF(p."extra", '')::jsonb->>'targets', ','))))
	  END)
	AND NOT EXISTS (
		SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."type" = CASE "NotificationEvent"."type"
		    WHEN 'pod.crashed' THEN 'pod.recovered'
		    WHEN 'uptime.down' THEN 'uptime.recovered'
		    WHEN 'node.unreachable' THEN 'node.recovered'
		    WHEN 'platform.unhealthy' THEN 'platform.recovered'
		    WHEN 'ingress.down' THEN 'platform.recovered'
		    WHEN 'alert.engine_degraded' THEN 'platform.recovered'
		  END
		  AND COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '')
		  AND r."id" > "NotificationEvent"."id"
		  AND r."project" IS NOT DISTINCT FROM "NotificationEvent"."project"
		  AND r."service" IS NOT DISTINCT FROM "NotificationEvent"."service"
		  AND (COALESCE(NULLIF(r."extra", '')::jsonb->>'env', '') = ''
		    OR COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', '') = ''
		    OR NULLIF(r."extra", '')::jsonb->>'env' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'env')
		  AND (r."type" <> 'node.recovered'
		    OR NULLIF(r."extra", '')::jsonb->>'node' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'node')
		  AND (r."type" <> 'platform.recovered'
		    OR NULLIF(r."extra", '')::jsonb->>'component' = ` + platformRecoveryComponent + `))
	AND NOT ` + closedByOutcome + `)`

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

// sameEnv: r is about the same environment, or one of the two names none.
const sameEnv = `(COALESCE(NULLIF(r."extra", '')::jsonb->>'env', '') IN ('', COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', ''))
		OR COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', '') = '')`

// laterRow finds a newer row r of the same project, by the closer index.
const laterRow = `EXISTS (SELECT 1 FROM "NotificationEvent" r
		WHERE COALESCE(r."project", '') = COALESCE("NotificationEvent"."project", '')
		  AND r."id" > "NotificationEvent"."id" AND `

const sameService = `COALESCE(r."service", '') = COALESCE("NotificationEvent"."service", '') AND `

// failedEnvs are the environments a failed deploy is about: "envs" for a
// build that lands in several. A row that names none, from before v0.58 or
// with targets kuso could not read, counts as production's.
const failedEnvs = `string_to_array(COALESCE(NULLIF(NULLIF("NotificationEvent"."extra", '')::jsonb->>'envs', ''),
		NULLIF(NULLIF("NotificationEvent"."extra", '')::jsonb->>'env', ''), 'production'), ',')`

// deployedLater: later builds deployed the service to every environment of
// the failure. A success that names none is from before v0.58. A
// push that built several services posts one row without a service, whose
// "deployed" lists every "service/env" it reached.
const deployedLater = `NOT EXISTS (SELECT 1 FROM unnest(` + failedEnvs + `) AS failed(env) WHERE NOT (
		  ` + laterRow + `r."type" = 'build.succeeded' AND ` + sameService + `COALESCE(NULLIF(r."extra", '')::jsonb->>'env', '') IN ('', failed.env)
		    AND NOT COALESCE(NULLIF(r."extra", '')::jsonb, '{}') ?| ARRAY['deployed', 'notDeployed'])
		  OR ` + laterRow + `r."type" = 'build.succeeded' AND COALESCE(r."service", '') IN (COALESCE("NotificationEvent"."service", ''), '')
		    AND EXISTS (SELECT 1 FROM unnest(string_to_array(NULLIF(r."extra", '')::jsonb->>'deployed', ',')) AS dep(target)
		      WHERE split_part(dep.target, '/', 1) = "NotificationEvent"."service"
		        AND split_part(dep.target, '/', 2) = failed.env))))`

// closedByOutcome covers the problems without a recovery event of their
// own. A notice nothing can ever close (an alert without a rule, a bump
// branch that was deleted) stops needing attention with age.
const closedByOutcome = `CASE
	WHEN "type" IN ('build.failed', 'build.cancelled', 'security.deploy_blocked')
	  OR ("type" = 'run.failed' AND NULLIF("extra", '')::jsonb->>'kind' = 'release') THEN ` + deployedLater + `
	WHEN "type" = 'deploy.regressed' THEN ` + deployedLater + `
	  OR ` + laterRow + `r."type" = 'deploy.rolledback' AND ` + sameService + sameEnv + `)
	WHEN "type" = 'deps.failing' AND (` + bumpBranch + `) IS NOT NULL THEN "createdAt" < CURRENT_TIMESTAMP - INTERVAL '14 days'
	  OR ` + laterRow + `r."type" = 'deps.failing' AND ` + sameService + `NULLIF(r."extra", '')::jsonb->>'branch' = (` + bumpBranch + `))
	WHEN "type" = 'deps.failing' THEN ` + deployedLater + `
	WHEN "type" = 'run.failed' THEN ` + laterRow + `r."type" = 'run.succeeded' AND ` + sameService + sameEnv + `
	  AND COALESCE(NULLIF(r."extra", '')::jsonb->>'command' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'command', TRUE))
	WHEN "type" = 'cron.failed' THEN ` + laterRow + `r."type" = 'cron.failed' AND ` + sameService + `NULLIF(r."extra", '')::jsonb->>'state' = 'resolved'
	  AND NULLIF(r."extra", '')::jsonb->>'cron' = COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb->>'cron', regexp_replace("NotificationEvent"."title", '^.*/', '')))
	WHEN "type" = 'backup.failed' THEN ` + laterRow + `r."type" = 'backup.succeeded'
	  AND (NOT COALESCE(NULLIF("NotificationEvent"."extra", '')::jsonb, '{}') ? 'kind'
	    OR (COALESCE(NULLIF(r."extra", '')::jsonb, '{}') - 'job') @> (NULLIF("NotificationEvent"."extra", '')::jsonb - 'job')))
	WHEN "type" = 'security.vulnerabilities_found' THEN EXISTS (SELECT 1 FROM "NotificationEvent" r WHERE COALESCE(r."project", '') = '' AND r."type" = 'security.vulnerabilities_found'
	    AND COALESCE(r."service", '') = '' AND r."id" > "NotificationEvent"."id" AND NULLIF(r."extra", '')::jsonb ? 'digest')
	WHEN "type" = 'node.updates-available' THEN ` + laterRow + `r."type" = 'node.updates-available')
	WHEN "type" = 'node.updates-applied' THEN ` + laterRow + `r."type" IN ('node.updates-applied', 'node.recovered') AND r."severity" = 'info'
	  AND NULLIF(r."extra", '')::jsonb->>'node' = NULLIF("NotificationEvent"."extra", '')::jsonb->>'node')
	WHEN "type" = 'alert.fired' THEN "createdAt" < CURRENT_TIMESTAMP - INTERVAL '7 days' AND ` + alertRuleID + ` IS NULL
	ELSE FALSE END`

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
	return d.listNotificationEventsWhere(ctx, notificationEventCap, false, true, "", types)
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
	return d.listNotificationEventsWhere(ctx, limit, unreadOnly, attentionOnly, project, nil)
}

func (d *DB) listNotificationEventsWhere(ctx context.Context, limit int, unreadOnly, attentionOnly bool, project string, types []string) ([]NotificationEvent, error) {
	if limit <= 0 || limit > notificationEventCap {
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
	if project != "" {
		args = append(args, project)
		q += fmt.Sprintf(` AND "project" = $%d`, len(args))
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
