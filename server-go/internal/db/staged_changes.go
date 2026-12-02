package db

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// StagedChange is one author's staged edits to one service. Data is
// opaque JSON here; internal/staged owns its shape and blanks secrets
// before it reaches this table.
type StagedChange struct {
	Project   string          `json:"project"`
	Service   string          `json:"service"`
	UserID    string          `json:"userId"`
	Username  string          `json:"username"`
	Data      json.RawMessage `json:"data"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// stagedMaxAge: staged edits nobody touched for this long are stale
// (the deployed config moved on); they're dropped on the next write.
const stagedMaxAge = 30 * 24 * time.Hour

// ListStagedChanges returns every author's staged edits in a project,
// newest first.
func (d *DB) ListStagedChanges(ctx context.Context, project string) ([]StagedChange, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "project", "service", "userId", "username", "data", "updatedAt"
		FROM "StagedChange"
		WHERE "project" = $1 AND "updatedAt" > $2
		ORDER BY "updatedAt" DESC`, project, time.Now().Add(-stagedMaxAge))
	if err != nil {
		return nil, fmt.Errorf("list staged changes: %w", err)
	}
	defer rows.Close()
	out := []StagedChange{}
	for rows.Next() {
		var c StagedChange
		var data []byte
		if err := rows.Scan(&c.Project, &c.Service, &c.UserID, &c.Username, &data, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan staged change: %w", err)
		}
		c.Data = data
		out = append(out, c)
	}
	return out, rows.Err()
}

// PutStagedChange replaces one author's staged edits to a service.
func (d *DB) PutStagedChange(ctx context.Context, c StagedChange) error {
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "StagedChange" ("project", "service", "userId", "username", "data", "updatedAt")
		VALUES ($1, $2, $3, $4, $5, now())
		ON CONFLICT ("project", "service", "userId")
		DO UPDATE SET "username" = EXCLUDED."username", "data" = EXCLUDED."data", "updatedAt" = now()`,
		c.Project, c.Service, c.UserID, c.Username, []byte(c.Data)); err != nil {
		return fmt.Errorf("put staged change: %w", err)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM "StagedChange" WHERE "updatedAt" < $1`, time.Now().Add(-stagedMaxAge)); err != nil {
		return fmt.Errorf("prune staged changes: %w", err)
	}
	return nil
}

// DeleteStagedChanges drops one author's staged edits: for one service,
// or for the whole project when service is "".
func (d *DB) DeleteStagedChanges(ctx context.Context, project, service, userID string) error {
	q := `DELETE FROM "StagedChange" WHERE "project" = $1 AND "userId" = $2`
	args := []any{project, userID}
	if service != "" {
		q += ` AND "service" = $3`
		args = append(args, service)
	}
	if _, err := d.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("delete staged changes: %w", err)
	}
	return nil
}
