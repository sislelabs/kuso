// Notification outbox — durable queue for webhook fan-out.
//
// The in-memory dispatcher channel was best-effort: a flaky Slack URL
// would drop events with a warn log + a kuso_notify_dropped_total
// counter increment. That's fine for the bell-icon feed (which goes
// through NotificationEvent directly), but for users who wire up a
// webhook + expect "every deploy lands in our channel" it's not.
//
// The outbox flips webhook delivery from at-most-once to at-least-
// once: Emit enqueues one row per matching channel; an N-worker pool
// drains with exponential backoff; rows past the retry cap stay as
// a dead-letter trail visible via SELECT * FROM "NotificationOutbox"
// WHERE deliveredAt IS NULL AND attempts >= 10.

package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// OutboxRow is one outstanding delivery attempt. Workers, in-process and
// across replicas, claim one row at a time (ClaimOutboxRow).
type OutboxRow struct {
	ID             int64
	NotificationID string // FK to Notification.id (kuso uses cuid-shaped strings, not int)
	EventType      string
	Payload        []byte // raw JSON; the worker unmarshals into a notify.Event
	Attempts       int
	LastError      string
	NextAttemptAt  time.Time
	DeliveredAt    *time.Time
	CreatedAt      time.Time
}

// MaxOutboxAttempts caps retries before a row becomes dead-letter.
// 10 attempts with exponential backoff covers ~17 minutes of
// recovery time — enough for transient incidents (Slack throttling,
// brief DNS hiccups) without permanently spinning on a wedged URL.
const MaxOutboxAttempts = 10

// OutboxClaimLease is how far into the future ClaimOutboxRow pushes a
// claimed row's nextAttemptAt (and its channel's hold) while delivery is in flight. This is the
// lock that replaces holding the DB transaction open across the HTTP/
// SMTP call: the claim commits immediately (releasing the connection),
// but the pushed-out nextAttemptAt stops any other worker re-claiming
// the row until the lease expires. It MUST exceed the worst-case
// delivery timeout so a slow-but-succeeding delivery isn't double-sent.
// If a worker crashes mid-delivery the lease expires and another worker
// re-claims — that's the at-least-once guarantee. 2min comfortably
// covers the per-channel HTTP/SMTP timeouts (seconds, not minutes).
const OutboxClaimLease = 2 * time.Minute

// ErrNoOutboxRow signals the worker that the table has no due rows
// right now — sleep and try again, not an error to log.
var ErrNoOutboxRow = errors.New("notification outbox: no due row")

// EnqueueOutbox appends one delivery row per channel that matches an
// emitted event. The dispatcher computes the channel set (whitelist
// + leader-gate) and hands us the JSON-serialised event. Returns the
// row id of the first inserted row for tracing; subsequent rows are
// inserted in the same transaction.
func (d *DB) EnqueueOutbox(ctx context.Context, notificationID string, eventType string, payload []byte) (int64, error) {
	return enqueueOutbox(ctx, d, notificationID, eventType, payload)
}

func enqueueOutbox(ctx context.Context, d notificationWriter, notificationID, eventType string, payload []byte) (int64, error) {
	var id int64
	err := d.QueryRowContext(ctx, `
		INSERT INTO "NotificationOutbox"
			("notificationId", "eventType", "payload")
		VALUES ($1, $2, $3)
		RETURNING "id"
	`, notificationID, eventType, payload).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("enqueue outbox: %w", err)
	}
	return id, nil
}

// outboxLive is a row still to be delivered. The 10 is MaxOutboxAttempts, a
// literal so that it matches the predicate of outboxTurnIndex.
const outboxLive = `"deliveredAt" IS NULL AND "attempts" < 10`

const outboxProject = `COALESCE("payload"->>'project', '')`

// outboxSubject is what a row is about, within its project: a service, or ”
// for the whole project. Without a project it is the alert rule, the node or
// the platform component, so that a problem and its recovery share it and
// two unrelated problems don't.
const outboxSubject = `CASE
	WHEN COALESCE("payload"->>'project', '') <> '' THEN COALESCE("payload"->>'service', '')
	WHEN "eventType" LIKE 'uptime.%' THEN 'uptime'
	WHEN "eventType" LIKE 'ingress.%' OR "payload"->'extra'->>'component' LIKE 'ingress%' THEN 'ingress'
	WHEN "eventType" = 'alert.engine_degraded' OR "payload"->'extra'->>'component' LIKE 'alert engine%' THEN 'alert engine'
	ELSE COALESCE("payload"->'extra'->>'rule_id', "payload"->'extra'->>'component', "payload"->'extra'->>'node', split_part("eventType", '.', 1))
	END`

// outboxTurnIndex finds the first live row of every subject without reading
// the whole backlog. It is built after boot (deferredIndexes); until then,
// and on a database that can't build it, the backlog is read.
const outboxTurnIndex = "NotificationOutbox_turn_idx"

const outboxTurnIndexDef = `("notificationId", (` + outboxProject + `), (` + outboxSubject + `), "id") WHERE ` + outboxLive

const outboxHeadRow = `SELECT "notificationId" AS channel, ` + outboxProject + ` AS project, ` + outboxSubject + ` AS subject,
	"id", "eventType", "nextAttemptAt", "holdUntil" FROM "NotificationOutbox" WHERE ` + outboxLive

const outboxHeadOrder = ` ORDER BY "notificationId", ` + outboxProject + `, ` + outboxSubject + `, "id"`

const outboxHeadsScan = `SELECT DISTINCT ON (channel, project, subject) * FROM (` + outboxHeadRow + `) live ORDER BY channel, project, subject, "id"`

// outboxHeadsIndexed steps from one subject's first row to the next one's.
const outboxHeadsIndexed = `(` + outboxHeadRow + outboxHeadOrder + ` LIMIT 1)
	UNION ALL
	SELECT n.* FROM head h CROSS JOIN LATERAL (` + outboxHeadRow + `
		AND ("notificationId", ` + outboxProject + `, ` + outboxSubject + `) > (h.channel, h.project, h.subject)` + outboxHeadOrder + ` LIMIT 1) n`

// ClaimOutboxRow leases the next due row and returns it with no transaction
// held, so a slow webhook pins no DB connection. The caller delivers and then
// records the outcome with one of the methods below; if it dies first, the
// lease runs out and the row is claimed again.
//
// Rows leave in the order they were written, as far as a reader can tell:
//   - One channel gets one message at a time. While one is being sent, or the
//     channel asked for a pause (HoldOutboxChannel), "holdUntil" on that row
//     keeps the channel's other rows back on every replica.
//   - A row that failed keeps the later ones about the same thing back until
//     it is delivered or given up, so "Back up" can't overtake "Down". The
//     same thing is outboxSubject; a row about a whole project ("2 services
//     down") and one about any of its services wait for each other, and so do
//     a cluster-wide outage and any service's.
//
// Returns ErrNoOutboxRow when nothing is due.
func (d *DB) ClaimOutboxRow(ctx context.Context) (*OutboxRow, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("claim outbox: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Two claims at once would not see each other's hold.
	var indexed bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM pg_index WHERE indexrelid = to_regclass($2) AND indisvalid)
		FROM pg_advisory_xact_lock(hashtext($1))
	`, "notification-outbox-claim", quoteIdent(outboxTurnIndex)).Scan(&indexed); err != nil {
		return nil, fmt.Errorf("claim outbox: lock: %w", err)
	}
	heads := outboxHeadsScan
	if indexed {
		heads = outboxHeadsIndexed
	}
	var r OutboxRow
	var deliveredAt sql.NullTime
	err = tx.QueryRowContext(ctx, `
		WITH RECURSIVE head AS (`+heads+`), turn AS (
			SELECT *,
			  MIN("id") OVER (PARTITION BY channel, project) AS first,
			  MIN("id") FILTER (WHERE subject = '') OVER (PARTITION BY channel, project) AS whole,
			  MIN("id") FILTER (WHERE project = '' AND subject = 'uptime') OVER (PARTITION BY channel) AS storm,
			  COALESCE(BOOL_OR("holdUntil" > CURRENT_TIMESTAMP) OVER (PARTITION BY channel), FALSE) AS held
			FROM head
		)
		UPDATE "NotificationOutbox"
		SET "nextAttemptAt" = CURRENT_TIMESTAMP + make_interval(secs => $1),
		    "holdUntil" = CURRENT_TIMESTAMP + make_interval(secs => $1)
		WHERE "id" = (
			SELECT "id" FROM turn t
			WHERE NOT held AND "nextAttemptAt" <= CURRENT_TIMESTAMP
			  AND (project = '' OR (COALESCE(whole, "id") >= "id" AND (subject <> '' OR first >= "id")))
			  AND ("eventType" NOT LIKE 'uptime.%' OR COALESCE(storm, "id") >= "id")
			  AND CASE WHEN project = '' AND subject = 'uptime' THEN NOT EXISTS (
				SELECT 1 FROM "NotificationOutbox" o
				WHERE `+outboxLive+` AND o."notificationId" = t.channel AND o."eventType" LIKE 'uptime.%' AND o."id" < t."id") ELSE TRUE END
			ORDER BY "id" LIMIT 1
		) AND "deliveredAt" IS NULL AND "nextAttemptAt" <= CURRENT_TIMESTAMP
		RETURNING "id", "notificationId", "eventType", "payload",
		          "attempts", COALESCE("lastError", ''),
		          "nextAttemptAt", "deliveredAt", "createdAt"
	`, OutboxClaimLease.Seconds()).Scan(&r.ID, &r.NotificationID, &r.EventType, &r.Payload,
		&r.Attempts, &r.LastError, &r.NextAttemptAt, &deliveredAt, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoOutboxRow
	}
	if err != nil {
		return nil, fmt.Errorf("claim outbox: %w", err)
	}
	if deliveredAt.Valid {
		t := deliveredAt.Time
		r.DeliveredAt = &t
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("claim outbox: commit lease: %w", err)
	}
	return &r, nil
}

// HoldOutboxChannel puts a claimed row back until `until` and sends nothing
// else to its channel before then: the receiver asked for a pause, which
// says nothing about the message, so it costs no attempt.
func (d *DB) HoldOutboxChannel(ctx context.Context, id int64, reason string, until time.Time) error {
	if _, err := d.ExecContext(ctx, `
		UPDATE "NotificationOutbox"
		SET "lastError" = $1, "nextAttemptAt" = $2, "holdUntil" = $2
		WHERE "id" = $3
	`, reason, until.UTC().Format("2006-01-02 15:04:05.999999"), id); err != nil {
		return fmt.Errorf("hold outbox channel: %w", err)
	}
	return nil
}

// ExpireOutboxRows gives up on a channel's undelivered rows written before
// `before` and returns how many there were.
func (d *DB) ExpireOutboxRows(ctx context.Context, notificationID, reason string, before time.Time) (int64, error) {
	res, err := d.ExecContext(ctx, `
		UPDATE "NotificationOutbox"
		SET "attempts" = $1, "lastError" = $2
		WHERE "notificationId" = $3 AND "deliveredAt" IS NULL AND "attempts" < $1 AND "createdAt" < $4
	`, MaxOutboxAttempts, reason, notificationID, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("expire outbox rows: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// MarkOutboxDelivered stamps deliveredAt=now() on a claimed+delivered
// row in its own short statement — no caller-held transaction. Runs
// AFTER the (out-of-band) delivery succeeded, superseding the claim
// lease ClaimOutboxRow stamped. The row stays in the table (operators
// can audit successful deliveries) until the daily cleanup prunes it.
func (d *DB) MarkOutboxDelivered(ctx context.Context, id int64) error {
	if _, err := d.ExecContext(ctx, `
		UPDATE "NotificationOutbox"
		SET "deliveredAt" = CURRENT_TIMESTAMP,
		    "lastError" = NULL
		WHERE "id" = $1
	`, id); err != nil {
		return fmt.Errorf("mark delivered: %w", err)
	}
	return nil
}

// MarkOutboxAttempt records a failed delivery: attempts++ + lastError +
// nextAttemptAt advanced by the caller's backoff. Runs in its own short
// statement after the out-of-band delivery failed, overwriting the claim
// lease with the real backoff schedule so the retry lands when intended.
func (d *DB) MarkOutboxAttempt(ctx context.Context, id int64, errMsg string, nextAttemptAt time.Time) error {
	if _, err := d.ExecContext(ctx, `
		UPDATE "NotificationOutbox"
		SET "attempts" = "attempts" + 1,
		    "lastError" = $1,
		    "nextAttemptAt" = $2,
		    "holdUntil" = NULL
		WHERE "id" = $3
	`, errMsg, nextAttemptAt.UTC().Format("2006-01-02 15:04:05.999999"), id); err != nil {
		return fmt.Errorf("mark attempt: %w", err)
	}
	return nil
}

// PruneOutboxDelivered drops successfully-delivered rows older than
// `before`. Called from the daily cleanup tick. Dead-letter rows
// (attempts >= cap, deliveredAt IS NULL) are the audit trail after a
// webhook outage and get a longer window (PruneOutboxDeadLetters).
func (d *DB) PruneOutboxDelivered(ctx context.Context, before time.Time) (int64, error) {
	res, err := d.ExecContext(ctx, `
		DELETE FROM "NotificationOutbox"
		WHERE "deliveredAt" IS NOT NULL
		  AND "deliveredAt" < $1
	`, before.UTC().Format("2006-01-02 15:04:05"))
	if err != nil {
		return 0, fmt.Errorf("prune outbox: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// PruneOutboxDeadLetters drops rows that exhausted their attempts and
// were created before `before`. Each carries the full event JSON (log
// tails, URLs), so a channel left broken would otherwise collect every
// event forever.
func (d *DB) PruneOutboxDeadLetters(ctx context.Context, before time.Time) (int64, error) {
	res, err := d.ExecContext(ctx, `
		DELETE FROM "NotificationOutbox"
		WHERE "deliveredAt" IS NULL
		  AND "attempts" >= $1
		  AND "createdAt" < $2
	`, MaxOutboxAttempts, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("prune outbox dead letters: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// CountOutboxPending returns the number of rows awaiting delivery
// (deliveredAt IS NULL, attempts < cap). Used by the metrics
// exporter to surface kuso_notify_outbox_pending as a gauge — alert
// when this stays above zero for minutes, indicating a stuck
// webhook.
func (d *DB) CountOutboxPending(ctx context.Context) (int, error) {
	row := d.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM "NotificationOutbox"
		WHERE "deliveredAt" IS NULL
		  AND "attempts" < $1
	`, MaxOutboxAttempts)
	var n int
	if err := row.Scan(&n); err != nil {
		return 0, fmt.Errorf("count outbox pending: %w", err)
	}
	return n, nil
}

// CountOutboxDead returns the number of rows past the retry cap.
// Operators alert on this; a non-zero value means at least one
// channel is permanently misconfigured (bad URL, revoked token).
func (d *DB) CountOutboxDead(ctx context.Context) (int, error) {
	row := d.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM "NotificationOutbox"
		WHERE "deliveredAt" IS NULL
		  AND "attempts" >= $1
	`, MaxOutboxAttempts)
	var n int
	if err := row.Scan(&n); err != nil {
		return 0, fmt.Errorf("count outbox dead: %w", err)
	}
	return n, nil
}

// MarshalOutboxPayload serialises the dispatcher's event shape for
// storage. Lives in the db package so storage callers don't have to
// import notify (notify already imports db, so the dep direction
// stays one-way). The dispatcher's enqueue path uses encoding/json
// with the same field names notify.Event publishes.
func MarshalOutboxPayload(v any) ([]byte, error) {
	return json.Marshal(v)
}
