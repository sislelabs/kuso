package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PodSize is a named resource preset. The API serves it untagged, so the
// field names are the wire keys.
type PodSize struct {
	ID            string
	Name          string
	CPULimit      string
	MemoryLimit   string
	CPURequest    string
	MemoryRequest string
	Description   sql.NullString
}

// ListPodSizes returns the presets by name.
func (d *DB) ListPodSizes(ctx context.Context) ([]PodSize, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "id", "name", "description", "cpuRequest", "cpuLimit", "memoryRequest", "memoryLimit"
		FROM "PodSize"
		ORDER BY "name"`)
	if err != nil {
		return nil, fmt.Errorf("db: list pod sizes: %w", err)
	}
	defer rows.Close()

	var sizes []PodSize
	for rows.Next() {
		var s PodSize
		if err := rows.Scan(&s.ID, &s.Name, &s.Description,
			&s.CPURequest, &s.CPULimit, &s.MemoryRequest, &s.MemoryLimit); err != nil {
			return nil, fmt.Errorf("db: scan pod size: %w", err)
		}
		sizes = append(sizes, s)
	}
	return sizes, rows.Err()
}

// CreatePodSize adds a preset under the id the caller picked.
func (d *DB) CreatePodSize(ctx context.Context, s *PodSize) error {
	if s.ID == "" {
		return errors.New("db: pod size id required")
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "PodSize"
			("id", "name", "description", "cpuRequest", "cpuLimit", "memoryRequest", "memoryLimit")
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		s.ID, s.Name, s.Description, s.CPURequest, s.CPULimit, s.MemoryRequest, s.MemoryLimit); err != nil {
		return fmt.Errorf("db: create pod size %s: %w", s.Name, err)
	}
	return nil
}

// UpdatePodSize overwrites every field of the preset with s.ID.
func (d *DB) UpdatePodSize(ctx context.Context, s *PodSize) error {
	return d.execOne(ctx, "update pod size", `
		UPDATE "PodSize"
		SET "name" = $2, "description" = $3, "cpuRequest" = $4, "cpuLimit" = $5,
			"memoryRequest" = $6, "memoryLimit" = $7, "updatedAt" = $8
		WHERE "id" = $1`,
		s.ID, s.Name, s.Description, s.CPURequest, s.CPULimit, s.MemoryRequest, s.MemoryLimit, time.Now().UTC())
}

// DeletePodSize removes a preset. Services sized with it keep their resources.
func (d *DB) DeletePodSize(ctx context.Context, id string) error {
	return d.execOne(ctx, "delete pod size", `DELETE FROM "PodSize" WHERE "id" = $1`, id)
}
