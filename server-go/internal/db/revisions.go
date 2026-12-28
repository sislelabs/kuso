// Revision history for KusoService / KusoAddon / KusoEnvironment
// spec edits. Every UI save calls InsertRevision after a successful
// kube write so the History tab can render a chronological list of
// "what this CR looked like at each save", and Revert can replay the
// stored snapshot back through the existing update endpoint.
//
// Retention: rows older than RevisionRetention are deleted by the
// per-tick prune in the audit-trim loop (we piggyback on its
// scheduling rather than spinning up a third leader-elected ticker).

package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"kuso/server/internal/actor"
)

// RevisionRetention bounds how far back the history goes. 90 days is
// long enough for "what did I change last quarter?" and short enough
// that the table stays small even on chatty SaaS instances.
const RevisionRetention = 90 * 24 * time.Hour

// RevisionMaxPerCR caps the number of revisions we keep per CR. A
// runaway "save every keystroke" client could otherwise explode the
// table; this gives us a hard wall.
const RevisionMaxPerCR = 200

// Revision is one row. Snapshot is the full CR.spec as JSON — what
// the server would write to kube to reproduce this state.
type Revision struct {
	ID        string          `json:"id"`
	Project   string          `json:"project"`
	Kind      string          `json:"kind"`
	Name      string          `json:"name"`
	Actor     string          `json:"actor,omitempty"`
	Summary   string          `json:"summary,omitempty"`
	Snapshot  json.RawMessage `json:"snapshot"`
	CreatedAt time.Time       `json:"createdAt"`
	// Session is the agent session that made the change (internal/actor),
	// filled from the request by InsertRevision.
	Session string `json:"session,omitempty"`
	// ChangedKeys names the env keys a secret write touched. Derived by
	// the handler from the snapshot on read; never stored, never values.
	ChangedKeys []string `json:"changedKeys,omitempty"`
	// Undoable: a variable change whose earlier values are still stored,
	// so revert?mode=undo can restore them. Set by the handler on read.
	Undoable bool `json:"undoable,omitempty"`
}

// InsertRevision appends a row. The caller already validated the
// snapshot before writing it to kube; we don't re-parse here. Best-
// effort: a DB write failure logs but doesn't fail the user-facing
// save (the kube write already succeeded).
func (d *DB) InsertRevision(ctx context.Context, r Revision) error {
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	if r.Session == "" {
		r.Session = actor.From(ctx).Session
	}
	_, err := d.ExecContext(ctx, `
		INSERT INTO "Revision"("id", "project", "kind", "name", "actor", "summary", "snapshot", "createdAt", "session")
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, r.ID, r.Project, r.Kind, r.Name, r.Actor, r.Summary, []byte(r.Snapshot), r.CreatedAt, r.Session)
	if err != nil {
		return fmt.Errorf("insert revision: %w", err)
	}
	// Cap per-CR rows. Cheap: index lookup + single DELETE statement.
	_, _ = d.ExecContext(ctx, `
		DELETE FROM "Revision"
		WHERE "id" IN (
			SELECT "id" FROM "Revision"
			WHERE "project" = $1 AND "kind" = $2 AND "name" = $3
			ORDER BY "createdAt" DESC
			OFFSET $4
		)
	`, r.Project, r.Kind, r.Name, RevisionMaxPerCR)
	return nil
}

// ListRevisions returns the most recent revisions for one CR, newest
// first. Bound at limit so the History tab can paginate.
func (d *DB) ListRevisions(ctx context.Context, project, kind, name string, limit int) ([]Revision, error) {
	if limit <= 0 || limit > RevisionMaxPerCR {
		limit = 50
	}
	rows, err := d.QueryContext(ctx, `
		SELECT `+revisionCols+`
		FROM "Revision"
		WHERE "project" = $1 AND "kind" = $2 AND "name" = $3
		ORDER BY "createdAt" DESC
		LIMIT $4
	`, project, kind, name, limit)
	if err != nil {
		return nil, fmt.Errorf("list revisions: %w", err)
	}
	defer rows.Close()
	return scanRevisions(rows, limit)
}

const revisionCols = `"id", "project", "kind", "name", "actor", "summary", "snapshot", "createdAt", "session"`

func scanRevision(sc interface{ Scan(...any) error }, r *Revision) error {
	var snap []byte
	if err := sc.Scan(&r.ID, &r.Project, &r.Kind, &r.Name, &r.Actor, &r.Summary, &snap, &r.CreatedAt, &r.Session); err != nil {
		return err
	}
	r.Snapshot = json.RawMessage(snap)
	return nil
}

func scanRevisions(rows *sql.Rows, size int) ([]Revision, error) {
	out := make([]Revision, 0, size)
	for rows.Next() {
		var r Revision
		if err := scanRevision(rows, &r); err != nil {
			return nil, fmt.Errorf("scan revision: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListSessionRevisions returns the revisions one agent session recorded,
// newest first.
func (d *DB) ListSessionRevisions(ctx context.Context, session string) ([]Revision, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT `+revisionCols+`
		FROM "Revision" WHERE "session" = $1 AND "session" <> ''
		ORDER BY "createdAt" DESC, "id" DESC
		LIMIT 500
	`, session)
	if err != nil {
		return nil, fmt.Errorf("list session revisions: %w", err)
	}
	defer rows.Close()
	return scanRevisions(rows, 16)
}

// RevisionsAfter returns the revisions of one resource recorded after t,
// whoever made them, newest first.
func (d *DB) RevisionsAfter(ctx context.Context, project, kind, name string, t time.Time) ([]Revision, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT `+revisionCols+`
		FROM "Revision"
		WHERE "project" = $1 AND "kind" = $2 AND "name" = $3 AND "createdAt" > $4
		ORDER BY "createdAt" DESC
		LIMIT $5
	`, project, kind, name, t, RevisionMaxPerCR)
	if err != nil {
		return nil, fmt.Errorf("revisions after: %w", err)
	}
	defer rows.Close()
	return scanRevisions(rows, 4)
}

// ImageDeploy is one image a service or environment was pointed at. Image
// services never build, so these are their deploys.
type ImageDeploy struct {
	Project string
	Service string
	Tag     string
	At      time.Time
}

// ListImageDeploysSince returns the image changes recorded since t, newest
// first.
func (d *DB) ListImageDeploysSince(ctx context.Context, t time.Time) ([]ImageDeploy, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "project",
		       CASE WHEN "kind" = 'service' THEN "name" ELSE COALESCE("snapshot"->>'service', '') END,
		       COALESCE("snapshot"->'patch'->'image'->>'tag', "snapshot"->'image'->>'tag', ''),
		       "createdAt"
		FROM "Revision"
		WHERE "createdAt" >= $1
		  AND (("kind" = 'service' AND "snapshot"->'patch'->'image' IS NOT NULL)
		    OR ("kind" = 'environment' AND "snapshot"->>'op' = 'environment.image'))
		ORDER BY "createdAt" DESC
		LIMIT 1000
	`, t)
	if err != nil {
		return nil, fmt.Errorf("list image deploys: %w", err)
	}
	defer rows.Close()
	var out []ImageDeploy
	for rows.Next() {
		var r ImageDeploy
		if err := rows.Scan(&r.Project, &r.Service, &r.Tag, &r.At); err != nil {
			return nil, fmt.Errorf("scan image deploy: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRevision loads one revision by id. Returned err wraps sql.ErrNoRows
// when the id doesn't exist so callers can distinguish "missing" from
// "DB error" via errors.Is.
func (d *DB) GetRevision(ctx context.Context, id string) (*Revision, error) {
	row := d.QueryRowContext(ctx, `
		SELECT `+revisionCols+`
		FROM "Revision" WHERE "id" = $1
	`, id)
	var r Revision
	if err := scanRevision(row, &r); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		return nil, fmt.Errorf("get revision: %w", err)
	}
	return &r, nil
}

// PruneRevisions deletes rows older than RevisionRetention. Returns
// the number of rows removed. Called from the audit-trim ticker.
func (d *DB) PruneRevisions(ctx context.Context) (int64, error) {
	cutoff := time.Now().UTC().Add(-RevisionRetention)
	res, err := d.ExecContext(ctx, `DELETE FROM "Revision" WHERE "createdAt" < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune revisions: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ImageReplaced reports whether a recorded change of service in project
// replaced repository:tag, so the service ran that image before it.
func (d *DB) ImageReplaced(ctx context.Context, project, service, repository, tag string) (bool, error) {
	var ok bool
	err := d.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM "Revision"
		WHERE "project" = $1 AND "kind" = 'service' AND "name" = $2
		AND "snapshot"->'before'->'image'->>'repository' = $3 AND "snapshot"->'before'->'image'->>'tag' = $4)
	`, project, service, repository, tag).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("image replaced: %w", err)
	}
	return ok, nil
}

// ServiceRename is one recorded rename of a service.
type ServiceRename struct {
	From, To string
	At       time.Time
}

// ServiceRenames returns the renames of project's services, oldest first.
func (d *DB) ServiceRenames(ctx context.Context, project string) ([]ServiceRename, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "snapshot"->>'from', "name", "createdAt" FROM "Revision"
		WHERE "project" = $1 AND "kind" = 'service' AND "snapshot"->>'op' = 'service.rename' AND "snapshot"->>'from' <> ''
		ORDER BY "createdAt"
	`, project)
	if err != nil {
		return nil, fmt.Errorf("list renames: %w", err)
	}
	defer rows.Close()
	var out []ServiceRename
	for rows.Next() {
		var r ServiceRename
		if err := rows.Scan(&r.From, &r.To, &r.At); err != nil {
			return nil, fmt.Errorf("scan rename: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
