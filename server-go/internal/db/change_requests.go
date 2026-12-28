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

// Change request states. A pending request past its expiry reads as
// expired. Applying is the moment between an approval and its outcome.
const (
	ChangePending   = "pending"
	ChangeApplying  = "applying"
	ChangeApplied   = "applied"
	ChangeFailed    = "failed"
	ChangeRejected  = "rejected"
	ChangeWithdrawn = "withdrawn"
	ChangeExpired   = "expired"
	ChangeStale     = "stale"
)

// ErrChangeDecided is a decision on a request that is no longer pending.
var ErrChangeDecided = errors.New("this change request is no longer pending")

// ChangeTarget is an object the change acts on, as it was when proposed.
// Generation 0 is an object that wasn't there.
type ChangeTarget struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
	// Value fingerprints the stored values of the variables the change
	// names, which live in a Secret and move no generation. "" on requests
	// that name none and on those from before it was kept. It never leaves
	// the server: whoever sees a request may not be allowed the value.
	Value string `json:"-"`
}

// storedTarget is a ChangeTarget as the "targets" column keeps it.
type storedTarget struct {
	ChangeTarget
	Value string `json:"value,omitempty"`
}

// ChangeRequest is one row of "ChangeRequest" (schema.sql).
type ChangeRequest struct {
	ID            string         `json:"id"`
	Project       string         `json:"project"`
	Method        string         `json:"method"`
	Path          string         `json:"path"`
	Query         string         `json:"query,omitempty"`
	Route         string         `json:"route"`
	Body          string         `json:"body,omitempty"`
	Summary       string         `json:"summary"`
	Reason        string         `json:"reason,omitempty"`
	Targets       []ChangeTarget `json:"targets"`
	RequestedBy   string         `json:"requestedBy"`
	RequesterName string         `json:"requesterName"`
	Status        string         `json:"status"`
	DecidedBy     string         `json:"decidedBy,omitempty"`
	DeciderName   string         `json:"deciderName,omitempty"`
	DecidedAt     *time.Time     `json:"decidedAt,omitempty"`
	Note          string         `json:"note,omitempty"`
	ResultStatus  int            `json:"resultStatus,omitempty"`
	ResultMessage string         `json:"resultMessage,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
	ExpiresAt     time.Time      `json:"expiresAt"`
}

const changeColumns = `"id","project","method","path","query","route","body","summary","reason","targets","requestedBy","requesterName",
	"status","decidedBy","deciderName","decidedAt","note","resultStatus","resultMessage","createdAt","expiresAt"`

// ChangeApplyingTimeout is how long after its approval a request may still
// read as applying. The replay gives up after two minutes, so a row older
// than this is one whose server stopped before recording the outcome.
const ChangeApplyingTimeout = 10 * time.Minute

// expireChanges marks pending requests past their expiry, and applying
// ones past ChangeApplyingTimeout failed.
func (d *DB) expireChanges(ctx context.Context) error {
	if _, err := d.ExecContext(ctx, `UPDATE "ChangeRequest" SET "status"=$1 WHERE "status"=$2 AND "expiresAt" <= now()`, ChangeExpired, ChangePending); err != nil {
		return err
	}
	_, err := d.ExecContext(ctx, `UPDATE "ChangeRequest" SET "status"=$1, "resultMessage"=$2
		WHERE "status"=$3 AND "decidedAt" <= now() - make_interval(secs => $4)`,
		ChangeFailed, "the server stopped while applying it, so part of it may have been made; check, and ask for a new request if it is still needed",
		ChangeApplying, ChangeApplyingTimeout.Seconds())
	return err
}

// InsertChangeRequest stores c as pending.
func (d *DB) InsertChangeRequest(ctx context.Context, c *ChangeRequest) error {
	if c.ID == "" {
		c.ID = randomHexID(8)
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	c.Status = ChangePending
	stored := make([]storedTarget, len(c.Targets))
	for i, t := range c.Targets {
		stored[i] = storedTarget{ChangeTarget: t, Value: t.Value}
	}
	targets, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	_, err = d.ExecContext(ctx, `INSERT INTO "ChangeRequest"
		("id","project","method","path","query","route","body","summary","reason","targets","requestedBy","requesterName","status","createdAt","expiresAt")
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		c.ID, c.Project, c.Method, c.Path, c.Query, c.Route, c.Body, c.Summary, c.Reason, targets,
		c.RequestedBy, c.RequesterName, c.Status, c.CreatedAt, c.ExpiresAt)
	if err != nil {
		return fmt.Errorf("insert change request: %w", err)
	}
	return nil
}

// GetChangeRequest returns sql.ErrNoRows when there is none.
func (d *DB) GetChangeRequest(ctx context.Context, id string) (*ChangeRequest, error) {
	if err := d.expireChanges(ctx); err != nil {
		return nil, err
	}
	rows, err := d.QueryContext(ctx, `SELECT `+changeColumns+` FROM "ChangeRequest" WHERE "id"=$1`, id)
	if err != nil {
		return nil, err
	}
	out, err := scanChanges(rows)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, sql.ErrNoRows
	}
	return &out[0], nil
}

// ChangeFilter narrows ListChangeRequests. Empty fields match anything;
// Projects or RequestedBy, when both set, match either. RequestedIn, when
// set, limits the RequestedBy side to those projects.
type ChangeFilter struct {
	Projects    []string
	RequestedBy string
	RequestedIn []string
	Status      string
	Limit       int
}

// ListChangeRequests lists the newest requests first.
func (d *DB) ListChangeRequests(ctx context.Context, f ChangeFilter) ([]ChangeRequest, error) {
	if err := d.expireChanges(ctx); err != nil {
		return nil, err
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 200
	}
	projects := f.Projects
	if projects == nil {
		projects = []string{}
	}
	rows, err := d.QueryContext(ctx, `SELECT `+changeColumns+` FROM "ChangeRequest"
		WHERE ($1 = '' OR "status" = $1)
		  AND ("project" = ANY($2) OR ($3 <> '' AND "requestedBy" = $3
		       AND (cardinality($5::text[]) = 0 OR "project" = ANY($5))))
		ORDER BY "createdAt" DESC LIMIT $4`, f.Status, pq.Array(projects), f.RequestedBy, f.Limit, pq.Array(append([]string{}, f.RequestedIn...)))
	if err != nil {
		return nil, err
	}
	return scanChanges(rows)
}

// ClaimChangeRequest moves a pending, unexpired request to status (applying
// on approval, or a final state) and records who decided. ErrChangeDecided
// when it was not pending: two approvals never both replay it.
func (d *DB) ClaimChangeRequest(ctx context.Context, id, status, by, byName, note string) error {
	res, err := d.ExecContext(ctx, `UPDATE "ChangeRequest"
		SET "status"=$2, "decidedBy"=$3, "deciderName"=$4, "note"=$5, "decidedAt"=now()
		WHERE "id"=$1 AND "status"=$6 AND "expiresAt" > now()`, id, status, by, byName, note, ChangePending)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrChangeDecided
	}
	return nil
}

// FinishChangeRequest records the outcome of an approved request.
func (d *DB) FinishChangeRequest(ctx context.Context, id, status string, resultStatus int, msg string) error {
	_, err := d.ExecContext(ctx, `UPDATE "ChangeRequest" SET "status"=$2, "resultStatus"=$3, "resultMessage"=$4 WHERE "id"=$1`,
		id, status, resultStatus, msg)
	return err
}

func scanChanges(rows *sql.Rows) ([]ChangeRequest, error) {
	defer rows.Close()
	out := []ChangeRequest{}
	for rows.Next() {
		var c ChangeRequest
		var targets []byte
		var decided sql.NullTime
		if err := rows.Scan(&c.ID, &c.Project, &c.Method, &c.Path, &c.Query, &c.Route, &c.Body, &c.Summary, &c.Reason, &targets,
			&c.RequestedBy, &c.RequesterName, &c.Status, &c.DecidedBy, &c.DeciderName, &decided, &c.Note,
			&c.ResultStatus, &c.ResultMessage, &c.CreatedAt, &c.ExpiresAt); err != nil {
			return nil, err
		}
		if decided.Valid {
			t := decided.Time
			c.DecidedAt = &t
		}
		var stored []storedTarget
		if err := json.Unmarshal(targets, &stored); err != nil {
			return nil, fmt.Errorf("change request %s: %w", c.ID, err)
		}
		c.Targets = make([]ChangeTarget, len(stored))
		for i, t := range stored {
			c.Targets[i] = t.ChangeTarget
			c.Targets[i].Value = t.Value
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
