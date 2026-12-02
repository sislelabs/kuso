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

// Rehearsal statuses. Pending and running are live; the rest are final.
const (
	RehearsalPending = "pending"
	RehearsalRunning = "running"
	RehearsalPassed  = "passed"
	RehearsalFailed  = "failed"
	// RehearsalError: the rehearsal could not be run (no copy could be
	// made, the env can't be isolated). Blocks the deploy like a failure.
	RehearsalError = "error"
)

// ErrRehearsalNotFound is returned for an id that doesn't exist.
var ErrRehearsalNotFound = errors.New("rehearsal not found")

// RehearsalLock is one write-blocking table lock the hook held.
type RehearsalLock struct {
	Table string `json:"table"`
	Mode  string `json:"mode"`
	// HeldSeconds is from the first to the last sample that saw it.
	HeldSeconds int `json:"heldSeconds"`
}

// RehearsalCopy pairs a production addon with its throwaway copy (short
// names).
type RehearsalCopy struct {
	Source string `json:"source"`
	Copy   string `json:"copy"`
	// Method is how the data got there: "point-in-time" or "dump".
	Method   string     `json:"method,omitempty"`
	DataAsOf *time.Time `json:"dataAsOf,omitempty"`
}

// RehearsalResult is the evidence a rehearsal collects.
type RehearsalResult struct {
	Copies []RehearsalCopy `json:"copies,omitempty"`
	// NotMounted are production addons the hook ran without, so it could
	// not write to them.
	NotMounted []string        `json:"notMounted,omitempty"`
	Job        string          `json:"job,omitempty"`
	ExitCode   *int32          `json:"exitCode,omitempty"`
	DurationMs int64           `json:"durationMs,omitempty"`
	Output     string          `json:"output,omitempty"`
	Locks      []RehearsalLock `json:"locks,omitempty"`
	// LongestTransactionSeconds is the oldest open transaction seen.
	LongestTransactionSeconds int `json:"longestTransactionSeconds,omitempty"`
	// Samples counts the lock samples taken; 0 means nothing was observed.
	Samples int `json:"samples,omitempty"`
}

// Rehearsal is one row of "ReleaseRehearsal".
type Rehearsal struct {
	ID          int64           `json:"id"`
	Project     string          `json:"project"`
	Service     string          `json:"service"`
	Env         string          `json:"env"`
	Namespace   string          `json:"-"`
	Image       string          `json:"image"`
	ImageSpec   json.RawMessage `json:"-"`
	Build       string          `json:"build,omitempty"`
	Status      string          `json:"status"`
	Step        string          `json:"step,omitempty"`
	Message     string          `json:"message,omitempty"`
	Result      RehearsalResult `json:"result"`
	Superseded  bool            `json:"superseded,omitempty"`
	Cleaned     bool            `json:"cleaned"`
	RequestedBy string          `json:"requestedBy,omitempty"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
	FinishedAt  *time.Time      `json:"finishedAt,omitempty"`
}

// Live reports whether the rehearsal is still pending or running.
func (r *Rehearsal) Live() bool {
	return r.Status == RehearsalPending || r.Status == RehearsalRunning
}

const rehearsalCols = `"id","project","service","env","namespace","image","imageSpec","build","status","step","message","result","superseded","cleaned","requestedBy","createdAt","updatedAt","finishedAt"`

func scanRehearsal(row interface{ Scan(...any) error }) (Rehearsal, error) {
	var r Rehearsal
	var spec, result []byte
	var finished sql.NullTime
	err := row.Scan(&r.ID, &r.Project, &r.Service, &r.Env, &r.Namespace, &r.Image, &spec, &r.Build,
		&r.Status, &r.Step, &r.Message, &result, &r.Superseded, &r.Cleaned, &r.RequestedBy,
		&r.CreatedAt, &r.UpdatedAt, &finished)
	if err != nil {
		return Rehearsal{}, err
	}
	r.ImageSpec = spec
	if err := json.Unmarshal(result, &r.Result); err != nil {
		return Rehearsal{}, fmt.Errorf("decode rehearsal %d result: %w", r.ID, err)
	}
	if finished.Valid {
		r.FinishedAt = &finished.Time
	}
	return r, nil
}

// StartRehearsal inserts a pending rehearsal, or returns the live one for
// the same env and image (created=false). Final rehearsals of that image
// are marked superseded: the newest one decides.
func (d *DB) StartRehearsal(ctx context.Context, in Rehearsal) (_ Rehearsal, created bool, err error) {
	if len(in.ImageSpec) == 0 {
		return Rehearsal{}, false, errors.New("rehearsal needs an image spec")
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return Rehearsal{}, false, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	row := tx.QueryRowContext(ctx, `
INSERT INTO "ReleaseRehearsal" ("project","service","env","namespace","image","imageSpec","build","status","requestedBy")
VALUES ($1,$2,$3,$4,$5,$6,$7,'pending',$8)
ON CONFLICT ("env","image") WHERE "status" IN ('pending','running') DO NOTHING
RETURNING `+rehearsalCols,
		in.Project, in.Service, in.Env, in.Namespace, in.Image, []byte(in.ImageSpec), in.Build, in.RequestedBy)
	r, err := scanRehearsal(row)
	if errors.Is(err, sql.ErrNoRows) {
		row = tx.QueryRowContext(ctx, `SELECT `+rehearsalCols+` FROM "ReleaseRehearsal"
WHERE "env" = $1 AND "image" = $2 AND "status" IN ('pending','running')`, in.Env, in.Image)
		if r, err = scanRehearsal(row); err != nil {
			return Rehearsal{}, false, fmt.Errorf("read live rehearsal: %w", err)
		}
		return r, false, tx.Commit()
	}
	if err != nil {
		return Rehearsal{}, false, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE "ReleaseRehearsal" SET "superseded" = true
WHERE "env" = $1 AND "image" = $2 AND "id" <> $3 AND "status" NOT IN ('pending','running')`, in.Env, in.Image, r.ID); err != nil {
		return Rehearsal{}, false, err
	}
	return r, true, tx.Commit()
}

// LatestRehearsal is the newest rehearsal of image for env that is not
// superseded; ErrRehearsalNotFound when there is none.
func (d *DB) LatestRehearsal(ctx context.Context, env, image string) (Rehearsal, error) {
	row := d.QueryRowContext(ctx, `SELECT `+rehearsalCols+` FROM "ReleaseRehearsal"
WHERE "env" = $1 AND "image" = $2 AND NOT "superseded" ORDER BY "id" DESC LIMIT 1`, env, image)
	r, err := scanRehearsal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Rehearsal{}, ErrRehearsalNotFound
	}
	return r, err
}

// GetRehearsal returns one rehearsal of a project's service.
func (d *DB) GetRehearsal(ctx context.Context, project, service string, id int64) (Rehearsal, error) {
	row := d.QueryRowContext(ctx, `SELECT `+rehearsalCols+` FROM "ReleaseRehearsal"
WHERE "id" = $1 AND "project" = $2 AND "service" = $3`, id, project, service)
	r, err := scanRehearsal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Rehearsal{}, ErrRehearsalNotFound
	}
	return r, err
}

// ListRehearsals returns a service's rehearsals, newest first.
func (d *DB) ListRehearsals(ctx context.Context, project, service string, limit int) ([]Rehearsal, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := d.QueryContext(ctx, `SELECT `+rehearsalCols+` FROM "ReleaseRehearsal"
WHERE "project" = $1 AND "service" = $2 ORDER BY "id" DESC LIMIT $3`, project, service, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Rehearsal{}
	for rows.Next() {
		r, err := scanRehearsal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UnfinishedRehearsals are the rehearsals whose copies may still exist:
// live ones and final ones not yet cleaned up, oldest first.
func (d *DB) UnfinishedRehearsals(ctx context.Context) ([]Rehearsal, error) {
	rows, err := d.QueryContext(ctx, `SELECT `+rehearsalCols+` FROM "ReleaseRehearsal"
WHERE NOT "cleaned" ORDER BY "id" LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rehearsal
	for rows.Next() {
		r, err := scanRehearsal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SaveRehearsal writes a rehearsal's progress. A final status stamps
// finishedAt once and is never left again: moving a final rehearsal to
// another status, like an unknown id, returns ErrRehearsalNotFound.
func (d *DB) SaveRehearsal(ctx context.Context, r Rehearsal) error {
	result, err := json.Marshal(r.Result)
	if err != nil {
		return err
	}
	res, err := d.ExecContext(ctx, `UPDATE "ReleaseRehearsal" SET
  "status" = $2, "step" = $3, "message" = $4, "result" = $5, "cleaned" = $6, "updatedAt" = now(),
  "finishedAt" = CASE WHEN $2 IN ('pending','running') THEN NULL ELSE COALESCE("finishedAt", now()) END
WHERE "id" = $1 AND ("status" IN ('pending','running') OR "status" = $2)`,
		r.ID, r.Status, r.Step, r.Message, result, r.Cleaned)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrRehearsalNotFound
	}
	return nil
}

// SupersedeFailedRehearsals marks a service's final, unsuccessful
// rehearsals of image as superseded, so the next deploy of it rehearses
// again.
func (d *DB) SupersedeFailedRehearsals(ctx context.Context, project, service, image string) error {
	_, err := d.ExecContext(ctx, `UPDATE "ReleaseRehearsal" SET "superseded" = true
WHERE "project" = $1 AND "service" = $2 AND "image" = $3 AND "status" = ANY($4)`,
		project, service, image, pq.Array([]string{RehearsalFailed, RehearsalError}))
	return err
}
