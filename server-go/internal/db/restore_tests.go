package db

import (
	"context"
	"time"
)

// Restore test statuses. Error: the test couldn't be run, which says nothing
// about the backup.
const (
	RestoreTestRunning = "running"
	RestoreTestPassed  = "passed"
	RestoreTestFailed  = "failed"
	RestoreTestError   = "error"
)

// RestoreTest is one scheduled restore of an addon's newest backup into a
// throwaway copy.
type RestoreTest struct {
	ID        int64
	Project   string
	Addon     string // CR name
	Namespace string
	Key       string
	Copy      string // short name of the throwaway addon, "" until there is one
	Job       string
	Status    string
	Message   string
	StartedAt time.Time
	// FinishedAt is zero while it runs.
	FinishedAt time.Time
}

// StartRestoreTest records a running test and returns its id. Tests older
// than half a year go.
func (d *DB) StartRestoreTest(ctx context.Context, t RestoreTest) (id int64, err error) {
	if _, err := d.ExecContext(ctx, `DELETE FROM "RestoreTest" WHERE "startedAt" < now() - interval '180 days'`); err != nil {
		return 0, err
	}
	err = d.QueryRowContext(ctx, `INSERT INTO "RestoreTest" ("project","addon","namespace","key","status") VALUES ($1,$2,$3,$4,'running') RETURNING "id"`,
		t.Project, t.Addon, t.Namespace, t.Key).Scan(&id)
	return id, err
}

// SaveRestoreTest updates what a running test has reached.
func (d *DB) SaveRestoreTest(ctx context.Context, t RestoreTest) error {
	_, err := d.ExecContext(ctx, `UPDATE "RestoreTest" SET "copy"=$2, "job"=$3, "status"=$4, "message"=$5,
		"finishedAt" = CASE WHEN $4 = 'running' THEN NULL ELSE now() END WHERE "id"=$1`, t.ID, t.Copy, t.Job, t.Status, t.Message)
	return err
}

// LatestRestoreTests returns every addon's newest test.
func (d *DB) LatestRestoreTests(ctx context.Context) ([]RestoreTest, error) {
	rows, err := d.QueryContext(ctx, `SELECT DISTINCT ON ("project","addon") "id","project","addon","namespace","key","copy","job","status","message","startedAt",
		COALESCE("finishedAt", '0001-01-01') FROM "RestoreTest" ORDER BY "project","addon","id" DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RestoreTest
	for rows.Next() {
		var t RestoreTest
		if err := rows.Scan(&t.ID, &t.Project, &t.Addon, &t.Namespace, &t.Key, &t.Copy, &t.Job, &t.Status, &t.Message, &t.StartedAt, &t.FinishedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
