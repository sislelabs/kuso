// Incident storage for the autonomous incident-response agent. One row
// per incident; the incidents.Manager owns the lifecycle and the HTTP
// handlers read/append to it. All queries use Postgres $N placeholders.
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// Incident states. The non-terminal set is the "open" set used for dedup.
const (
	IncidentInvestigating    = "investigating"
	IncidentAwaitingFeedback = "awaiting_feedback"
	IncidentImplementing     = "implementing"
	IncidentPROpen           = "pr_open"
	IncidentResolved         = "resolved"
	IncidentRejected         = "rejected"
	IncidentDropped          = "dropped"
	// IncidentTimedOut is the terminal state the reaper
	// (incidents.Manager.Run) applies to an incident stuck in
	// "investigating" past the agent timeout — the agent Job crashed or
	// vanished before posting findings. Terminal (stamps closedAt) so
	// the incident leaves the open set: the MaxConcurrent slot frees and
	// the next matching event respawns an agent instead of attaching to
	// a corpse forever.
	IncidentTimedOut = "timed_out"
)

// IncidentOpenStates are the non-terminal states — an incident in any of
// these is still being worked, so a matching event attaches rather than
// spawning a new agent.
var IncidentOpenStates = []string{
	IncidentInvestigating, IncidentAwaitingFeedback, IncidentImplementing, IncidentPROpen,
}

// ErrIncidentNotFound is returned by Get when the id doesn't exist.
var ErrIncidentNotFound = errors.New("incident not found")

// ErrIncidentMoved: the incident is not in a state the change is for, or no
// longer.
var ErrIncidentMoved = errors.New("the incident has moved on")

// IncidentFeedback is one operator message in the feedback log. Exactly
// one of Text / Decision is set; Decision ∈ {"go","reject"}.
type IncidentFeedback struct {
	At       time.Time `json:"at"`
	Text     string    `json:"text,omitempty"`
	Decision string    `json:"decision,omitempty"`
}

// Incident is the lifecycle row.
type Incident struct {
	ID             string             `json:"id"`
	EventType      string             `json:"eventType"`
	Project        string             `json:"project"`
	Service        string             `json:"service"`
	TargetKey      string             `json:"targetKey"`
	State          string             `json:"state"`
	Title          string             `json:"title"`
	Severity       string             `json:"severity"`
	ContextPack    json.RawMessage    `json:"contextPack"`
	Findings       string             `json:"findings"`
	Feedback       []IncidentFeedback `json:"feedback"`
	DiscordThread  string             `json:"discordThread"`
	PRUrl          string             `json:"prUrl"`
	PRNumber       int                `json:"prNumber"`
	InvestigateJob string             `json:"investigateJob"`
	ImplementJob   string             `json:"implementJob"`
	AgentToken     string             `json:"-"` // never serialized to the UI
	CreatedAt      time.Time          `json:"createdAt"`
	UpdatedAt      time.Time          `json:"updatedAt"`
	ClosedAt       *time.Time         `json:"closedAt,omitempty"`
}

// incidentCols is the canonical SELECT column list / scan order.
const incidentCols = `"id","eventType","project","service","targetKey","state","title","severity",` +
	`"contextPack","findings","feedback","discordThread","prUrl","prNumber",` +
	`"investigateJob","implementJob","agentToken","createdAt","updatedAt","closedAt"`

func scanIncident(row interface{ Scan(...any) error }) (Incident, error) {
	var in Incident
	var ctxPack, feedback []byte
	if err := row.Scan(
		&in.ID, &in.EventType, &in.Project, &in.Service, &in.TargetKey, &in.State, &in.Title, &in.Severity,
		&ctxPack, &in.Findings, &feedback, &in.DiscordThread, &in.PRUrl, &in.PRNumber,
		&in.InvestigateJob, &in.ImplementJob, &in.AgentToken, &in.CreatedAt, &in.UpdatedAt, &in.ClosedAt,
	); err != nil {
		return Incident{}, err
	}
	in.ContextPack = json.RawMessage(ctxPack)
	if len(feedback) > 0 {
		_ = json.Unmarshal(feedback, &in.Feedback)
	}
	return in, nil
}

// CreateIncident inserts a new incident row.
func (d *DB) CreateIncident(ctx context.Context, in Incident) error {
	if in.ContextPack == nil {
		in.ContextPack = json.RawMessage(`{}`)
	}
	// A nil slice marshals to the 4-byte string "null", not "" — and
	// jsonb `null` poisons AppendIncidentFeedback's `feedback || $2`:
	// Postgres treats the scalar null as a one-element array, so the
	// first real append produced [null, entry] and every incident's
	// feedback log led with a phantom empty entry.
	fb, _ := json.Marshal(in.Feedback)
	if len(fb) == 0 || string(fb) == "null" {
		fb = []byte(`[]`)
	}
	_, err := d.ExecContext(ctx, `
INSERT INTO "Incident" (`+incidentCols+`)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,now(),now(),NULL)`,
		in.ID, in.EventType, in.Project, in.Service, in.TargetKey, in.State, in.Title, in.Severity,
		[]byte(in.ContextPack), in.Findings, fb, in.DiscordThread, in.PRUrl, in.PRNumber,
		in.InvestigateJob, in.ImplementJob, in.AgentToken,
	)
	return err
}

// GetIncident returns one incident by id (ErrIncidentNotFound if absent).
func (d *DB) GetIncident(ctx context.Context, id string) (Incident, error) {
	row := d.QueryRowContext(ctx, `SELECT `+incidentCols+` FROM "Incident" WHERE "id" = $1`, id)
	in, err := scanIncident(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Incident{}, ErrIncidentNotFound
	}
	return in, err
}

// OpenIncidentForTarget returns the open incident for a target_key, or
// ErrIncidentNotFound if none is open. Used for dedup.
func (d *DB) OpenIncidentForTarget(ctx context.Context, targetKey string) (Incident, error) {
	row := d.QueryRowContext(ctx, `
SELECT `+incidentCols+` FROM "Incident"
WHERE "targetKey" = $1 AND "state" IN ('investigating','awaiting_feedback','implementing','pr_open')
ORDER BY "createdAt" DESC LIMIT 1`, targetKey)
	in, err := scanIncident(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Incident{}, ErrIncidentNotFound
	}
	return in, err
}

// LastClosedAtForTarget returns when the most-recent incident for a target
// closed (for the cooldown check). Returns ok=false when none has closed.
func (d *DB) LastClosedAtForTarget(ctx context.Context, targetKey string) (time.Time, bool, error) {
	var t sql.NullTime
	err := d.QueryRowContext(ctx, `
SELECT max("closedAt") FROM "Incident" WHERE "targetKey" = $1`, targetKey).Scan(&t)
	if err != nil {
		return time.Time{}, false, err
	}
	return t.Time, t.Valid, nil
}

// CountOpenIncidents returns how many incidents are in a non-terminal
// state (the global concurrency cap consults this).
func (d *DB) CountOpenIncidents(ctx context.Context) (int, error) {
	var n int
	err := d.QueryRowContext(ctx, `
SELECT count(*) FROM "Incident"
WHERE "state" IN ('investigating','awaiting_feedback','implementing','pr_open')`).Scan(&n)
	return n, err
}

// CountActiveIncidents returns how many incidents have an agent Job in
// flight (investigating / implementing). awaiting_feedback and pr_open
// wait on a human, so they don't count toward MaxConcurrent.
func (d *DB) CountActiveIncidents(ctx context.Context) (int, error) {
	var n int
	err := d.QueryRowContext(ctx, `
SELECT count(*) FROM "Incident" WHERE "state" IN ($1, $2)`,
		IncidentInvestigating, IncidentImplementing).Scan(&n)
	return n, err
}

// ListIncidents returns the newest `limit` incidents after skipping
// `offset` (UI feed). When state is non-empty, only incidents in that
// state are returned (the Discord bot filters to "awaiting_feedback").
// truncated reports that more rows exist past this page.
func (d *DB) ListIncidents(ctx context.Context, limit, offset int, state string) (out []Incident, truncated bool, err error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	q := `SELECT ` + incidentCols + ` FROM "Incident"`
	args := []any{}
	if state != "" {
		args = append(args, state)
		q += ` WHERE "state" = $1`
	}
	// One extra row tells us whether the page was cut short. id breaks
	// createdAt ties so pages never overlap or skip.
	args = append(args, limit+1, offset)
	q += fmt.Sprintf(` ORDER BY "createdAt" DESC, "id" DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args))
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		in, err := scanIncident(rows)
		if err != nil {
			return nil, false, err
		}
		out = append(out, in)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// StaleInvestigatingIncidents returns incidents still in "investigating"
// whose createdAt is before `cutoff`. Anchored on createdAt, NOT
// updatedAt: the attach path appends feedback (bumping updatedAt) every
// time the underlying event recurs, so a crash-looping pod would keep a
// dead incident's updatedAt eternally fresh — exactly the jam the reaper
// exists to clear. The investigate Job is spawned once at creation, so
// its whole lifetime is bounded from createdAt.
func (d *DB) StaleInvestigatingIncidents(ctx context.Context, cutoff time.Time) ([]Incident, error) {
	rows, err := d.QueryContext(ctx, `
SELECT `+incidentCols+` FROM "Incident"
WHERE "state" = $1 AND "createdAt" < $2
ORDER BY "createdAt" ASC`, IncidentInvestigating, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		in, err := scanIncident(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// IncidentsInState returns every incident currently in state.
func (d *DB) IncidentsInState(ctx context.Context, state string) ([]Incident, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+incidentCols+` FROM "Incident" WHERE "state" = $1`, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		in, err := scanIncident(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

// SetIncidentState transitions an incident, stamping closedAt when moving
// to a terminal state. Returns ErrIncidentNotFound if the id is gone.
func (d *DB) SetIncidentState(ctx context.Context, id, state string) error {
	terminal := state == IncidentResolved || state == IncidentRejected || state == IncidentDropped || state == IncidentTimedOut
	q := `UPDATE "Incident" SET "state"=$2, "updatedAt"=now()`
	if terminal {
		q += `, "closedAt"=now()`
	}
	q += ` WHERE "id"=$1`
	if !terminal {
		// Closed stays closed: an agent may still report to it.
		q += ` AND "closedAt" IS NULL`
	}
	res, err := d.ExecContext(ctx, q, id, state)
	if err != nil {
		return err
	}
	return d.incidentMoved(ctx, id, res)
}

// MoveIncident sets the state only if it still is from.
func (d *DB) MoveIncident(ctx context.Context, id, from, to string) error {
	res, err := d.ExecContext(ctx, `
UPDATE "Incident" SET "state"=$3, "updatedAt"=now(),
  "closedAt"=CASE WHEN $3 = ANY($4) THEN NULL ELSE now() END
WHERE "id"=$1 AND "state"=$2`, id, from, to, pq.Array(IncidentOpenStates))
	if err != nil {
		return err
	}
	return d.incidentMoved(ctx, id, res)
}

// incidentMoved says why an update of an incident matched nothing.
func (d *DB) incidentMoved(ctx context.Context, id string, res sql.Result) error {
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	if _, err := d.GetIncident(ctx, id); err != nil {
		return err
	}
	return ErrIncidentMoved
}

// SetIncidentFindings records the agent's writeup and moves an investigation
// to newState. Anything past that (approved meanwhile) keeps its state.
func (d *DB) SetIncidentFindings(ctx context.Context, id, findings, newState string) error {
	res, err := d.ExecContext(ctx, `
UPDATE "Incident" SET "findings"=$2, "updatedAt"=now(),
  "state"=CASE WHEN "state"=$4 THEN $3 ELSE "state" END
WHERE "id"=$1 AND "closedAt" IS NULL`,
		id, findings, newState, IncidentInvestigating)
	if err != nil {
		return err
	}
	return d.incidentMoved(ctx, id, res)
}

// AppendIncidentFeedback adds one feedback entry (atomic jsonb append).
func (d *DB) AppendIncidentFeedback(ctx context.Context, id string, fb IncidentFeedback) error {
	if fb.At.IsZero() {
		fb.At = time.Now().UTC()
	}
	b, err := json.Marshal(fb)
	if err != nil {
		return err
	}
	// CASE guard: `null || entry` would silently mint [null, entry]
	// (scalar-as-array concat), resurrecting the phantom-first-entry
	// bug if any writer ever stores a non-array again.
	res, err := d.ExecContext(ctx, `
UPDATE "Incident"
SET "feedback" = (CASE WHEN jsonb_typeof("feedback") = 'array'
                       THEN "feedback" ELSE '[]'::jsonb END) || $2::jsonb,
    "updatedAt"=now()
WHERE "id"=$1`, id, string(b))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrIncidentNotFound
	}
	return nil
}

// SetIncidentPR records the opened PR and moves to pr_open.
func (d *DB) SetIncidentPR(ctx context.Context, id, prURL string, prNumber int) error {
	res, err := d.ExecContext(ctx, `
UPDATE "Incident" SET "prUrl"=$2, "prNumber"=$3, "state"=$4, "updatedAt"=now()
WHERE "id"=$1 AND "closedAt" IS NULL`,
		id, prURL, prNumber, IncidentPROpen)
	if err != nil {
		return err
	}
	return d.incidentMoved(ctx, id, res)
}

// SetIncidentJob records a spawned Job name (investigate or implement).
func (d *DB) SetIncidentJob(ctx context.Context, id, phase, jobName string) error {
	col := `"investigateJob"`
	if phase == "implement" {
		col = `"implementJob"`
	}
	res, err := d.ExecContext(ctx, fmt.Sprintf(`
UPDATE "Incident" SET %s=$2, "updatedAt"=now() WHERE "id"=$1`, col), id, jobName)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrIncidentNotFound
	}
	return nil
}

// SetIncidentThread records the Discord thread id the bot created.
func (d *DB) SetIncidentThread(ctx context.Context, id, thread string) error {
	_, err := d.ExecContext(ctx, `UPDATE "Incident" SET "discordThread"=$2, "updatedAt"=now() WHERE "id"=$1`, id, thread)
	return err
}
