package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrTrashExists is a second move of one object into the recycle bin.
var ErrTrashExists = errors.New("already in the recycle bin")

// ErrTrashBusy: another restore or purge holds the item.
var ErrTrashBusy = errors.New("being restored or purged already")

// trashClaimTTL is how long a claim holds; one older than this belongs to
// a server that died mid-way, and the next claim takes it over.
const trashClaimTTL = time.Hour

// TrashChange is one object a move into the bin stopped: Kind is
// "service", "environment", "addon", "cron" or "project", Name its CR name,
// Was whether it was stopped (suspended) already, so a restore leaves it so.
type TrashChange struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Was  bool   `json:"was,omitempty"`
}

// TrashItem is one row of "TrashItem" (schema.sql).
type TrashItem struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind"`
	Project   string        `json:"project"`
	Name      string        `json:"name"`
	Namespace string        `json:"-"`
	PurgeData bool          `json:"purgeData"`
	Changes   []TrashChange `json:"-"`
	DeletedBy string        `json:"deletedBy"`
	// DeletedByName is DeletedBy's username; "" when the user is gone.
	DeletedByName string    `json:"deletedByName,omitempty"`
	DeletedAt     time.Time `json:"deletedAt"`
	PurgeAt       time.Time `json:"purgeAt"`
	LastError     string    `json:"lastError,omitempty"`
}

const trashColumns = `"id","kind","project","name","namespace","purgeData","changes","deletedBy","deletedAt","purgeAt","lastError"`

// trashSelect reads trashColumns plus the deleter's username.
const trashSelect = `SELECT t."id",t."kind",t."project",t."name",t."namespace",t."purgeData",t."changes",t."deletedBy",
	t."deletedAt",t."purgeAt",t."lastError",COALESCE(u."username",'')
	FROM "TrashItem" t LEFT JOIN "User" u ON u."id" = t."deletedBy"`

// InsertTrashItem records it; ErrTrashExists when the object is in the bin.
func (d *DB) InsertTrashItem(ctx context.Context, it *TrashItem) error {
	return d.insertTrashItem(ctx, it, false)
}

// InsertClaimedTrashItem records it already claimed, for the delete that is
// still moving the object in: a restore or purge meanwhile gets ErrTrashBusy
// until ReleaseTrashItem.
func (d *DB) InsertClaimedTrashItem(ctx context.Context, it *TrashItem) error {
	return d.insertTrashItem(ctx, it, true)
}

func (d *DB) insertTrashItem(ctx context.Context, it *TrashItem, claimed bool) error {
	if it.ID == "" {
		it.ID = randomHexID(8)
	}
	changes, err := json.Marshal(it.Changes)
	if err != nil {
		return err
	}
	res, err := d.ExecContext(ctx, `INSERT INTO "TrashItem" (`+trashColumns+`,"claimedAt")
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'',CASE WHEN $11 THEN now() END)
		ON CONFLICT ("project","kind","name") DO NOTHING`,
		it.ID, it.Kind, it.Project, it.Name, it.Namespace, it.PurgeData, changes, it.DeletedBy, it.DeletedAt, it.PurgeAt, claimed)
	if err != nil {
		return fmt.Errorf("insert trash item: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTrashExists
	}
	return nil
}

// UpdateTrashChanges replaces what the item records as stopped.
func (d *DB) UpdateTrashChanges(ctx context.Context, id string, changes []TrashChange) error {
	raw, err := json.Marshal(changes)
	if err != nil {
		return err
	}
	_, err = d.ExecContext(ctx, `UPDATE "TrashItem" SET "changes"=$2 WHERE "id"=$1`, id, raw)
	return err
}

// SetTrashError records why the last purge of the item failed.
func (d *DB) SetTrashError(ctx context.Context, id, msg string) error {
	_, err := d.ExecContext(ctx, `UPDATE "TrashItem" SET "lastError"=$2 WHERE "id"=$1`, id, msg)
	return err
}

// ClaimTrashItem takes the item for one restore or purge: ErrTrashBusy
// when another holds it, sql.ErrNoRows when it is gone.
func (d *DB) ClaimTrashItem(ctx context.Context, id string) error {
	var got string
	err := d.QueryRowContext(ctx, `UPDATE "TrashItem" SET "claimedAt"=now()
		WHERE "id"=$1 AND ("claimedAt" IS NULL OR "claimedAt" < now() - make_interval(secs => $2))
		RETURNING "id"`, id, trashClaimTTL.Seconds()).Scan(&got)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var exists bool
	if err := d.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM "TrashItem" WHERE "id"=$1)`, id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrTrashBusy
	}
	return sql.ErrNoRows
}

// ReleaseTrashItem lets the next restore or purge claim the item.
func (d *DB) ReleaseTrashItem(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, `UPDATE "TrashItem" SET "claimedAt"=NULL WHERE "id"=$1`, id)
	return err
}

// DeleteTrashItem removes the row; it reports whether there was one.
func (d *DB) DeleteTrashItem(ctx context.Context, id string) (bool, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM "TrashItem" WHERE "id"=$1`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// GetTrashItem returns sql.ErrNoRows when there is none.
func (d *DB) GetTrashItem(ctx context.Context, id string) (*TrashItem, error) {
	rows, err := d.QueryContext(ctx, trashSelect+` WHERE t."id"=$1`, id)
	if err != nil {
		return nil, err
	}
	out, err := scanTrash(rows)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, sql.ErrNoRows
	}
	return &out[0], nil
}

// ListTrash lists the bin of project, or of every project when "".
func (d *DB) ListTrash(ctx context.Context, project string) ([]TrashItem, error) {
	rows, err := d.QueryContext(ctx, trashSelect+`
		WHERE $1 = '' OR t."project" = $1 ORDER BY t."deletedAt" DESC`, project)
	if err != nil {
		return nil, err
	}
	return scanTrash(rows)
}

// DueTrash lists items whose time in the bin is up at now.
func (d *DB) DueTrash(ctx context.Context, now time.Time) ([]TrashItem, error) {
	rows, err := d.QueryContext(ctx, trashSelect+` WHERE t."purgeAt" <= $1 ORDER BY t."purgeAt"`, now)
	if err != nil {
		return nil, err
	}
	return scanTrash(rows)
}

func scanTrash(rows *sql.Rows) ([]TrashItem, error) {
	defer rows.Close()
	out := []TrashItem{}
	for rows.Next() {
		var it TrashItem
		var changes []byte
		if err := rows.Scan(&it.ID, &it.Kind, &it.Project, &it.Name, &it.Namespace, &it.PurgeData, &changes,
			&it.DeletedBy, &it.DeletedAt, &it.PurgeAt, &it.LastError, &it.DeletedByName); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(changes, &it.Changes); err != nil {
			return nil, fmt.Errorf("trash item %s: %w", it.ID, err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}
