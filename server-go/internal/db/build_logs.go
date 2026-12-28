// Build log archive. The kaniko Job pod's logs are reaped when the Job
// hits its ttlSecondsAfterFinished (1h post-completion). After that,
// the deployments-tab "expand" reveals nothing — the user can't read
// why a yesterday's build failed without ssh'ing the cluster. We
// snapshot the last N lines at terminal-phase transition (succeeded /
// failed / cancelled) so historical logs survive pod GC.
//
// One row per build, keyed on the KusoBuild CR name (stable, unique
// per build). `logs` is the joined tail; ~200 lines × ~120 chars each
// caps each row at ~25 KB. With cluster-cap 50 active services × 100
// builds retained, total worst-case is ~125 MB — trivial for the
// Postgres control-plane DB.

package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

// SaveBuildLog upserts the log tail for a build. Called from the build
// status poller on the queued→done edge.
func (d *DB) SaveBuildLog(ctx context.Context, buildName, project, service, phase, logs string) error {
	if buildName == "" {
		return fmt.Errorf("SaveBuildLog: empty buildName")
	}
	// Postgres TEXT refuses NULs and invalid UTF-8, and this is the only copy.
	logs = strings.ToValidUTF8(strings.ReplaceAll(logs, "\x00", ""), "\uFFFD")
	_, err := d.ExecContext(ctx, `
		INSERT INTO "BuildLog"("buildName","project","service","phase","logs")
		VALUES($1, $2, $3, $4, $5)
		ON CONFLICT("buildName") DO UPDATE SET
			"project"=excluded."project",
			"service"=excluded."service",
			"phase"=excluded."phase",
			"logs"=excluded."logs"
	`, buildName, project, service, phase, logs)
	if err != nil {
		return fmt.Errorf("SaveBuildLog: %w", err)
	}
	return nil
}

// GetBuildLog returns the archived tail for a build. Returns "" if
// no row exists (the pod might still be alive — caller should fall
// back to streaming).
//
// SECURITY: the query is scoped by project as well as buildName. The
// build name is a predictable `<project>-<service>-<ref>` string
// (builds.BuildName), so keying on it alone let any caller with a
// role on ANY project read another project's archived build logs by
// naming their build — env vars and build args included. The caller's
// project is authorized upstream (the WS handler checks the caller
// holds a role on it); adding it here makes the row lookup agree with
// that authorization instead of trusting an attacker-supplied name.
// project is REQUIRED — an empty value matches nothing rather than
// falling back to a name-only lookup.
func (d *DB) GetBuildLog(ctx context.Context, project, buildName string) (string, error) {
	if project == "" || buildName == "" {
		return "", nil
	}
	var logs string
	err := d.QueryRowContext(ctx,
		`SELECT "logs" FROM "BuildLog" WHERE "buildName"=$1 AND "project"=$2`,
		buildName, project,
	).Scan(&logs)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("GetBuildLog: %w", err)
	}
	return logs, nil
}

// BuildLogProject returns the project that owns an archived build's
// row, or "" when no row exists. It's the tenancy oracle for builds
// whose KusoBuild CR has already been reaped by the retention sweep:
// the CR is the authoritative owner while it lives, and this row —
// written by the build poller from the CR's own spec — outlives it.
//
// Callers MUST compare the result to the project the caller was
// authorized against; "" means "unknown owner" and must be treated as
// access denied, not as a pass.
func (d *DB) BuildLogProject(ctx context.Context, buildName string) (string, error) {
	if buildName == "" {
		return "", nil
	}
	var project string
	err := d.QueryRowContext(ctx,
		`SELECT "project" FROM "BuildLog" WHERE "buildName"=$1`, buildName,
	).Scan(&project)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("BuildLogProject: %w", err)
	}
	return project, nil
}

// DeleteBuildLogsForService removes archived logs for a service —
// called when the service is deleted so we don't keep dead rows
// pointing at a service the user has forgotten about.
func (d *DB) DeleteBuildLogsForService(ctx context.Context, project, service string) error {
	_, err := d.ExecContext(ctx,
		`DELETE FROM "BuildLog" WHERE "project"=$1 AND "service"=$2`,
		project, service,
	)
	if err != nil {
		return fmt.Errorf("DeleteBuildLogsForService: %w", err)
	}
	return nil
}

// PruneBuildLogs removes archived logs whose createdAt is older than
// `before`. Returns the number of rows removed. Called from the daily
// cleanup goroutine. Without this, the BuildLog table grows
// monotonically — a busy install accumulates ~25 KB per build × N
// builds; over months that compounds into 100s of MB the user
// usually doesn't need (failed-build logs older than the retention
// window are not actionable). Builds named in keep survive regardless of
// age: those are the builds currently live, whose log is the one you
// reach for when production misbehaves.
func (d *DB) PruneBuildLogs(ctx context.Context, before time.Time, keep []string) (int, error) {
	if keep == nil {
		keep = []string{}
	}
	res, err := d.ExecContext(ctx,
		`DELETE FROM "BuildLog" WHERE "createdAt" < $1 AND NOT ("buildName" = ANY($2))`,
		before.UTC(), pq.Array(keep),
	)
	if err != nil {
		return 0, fmt.Errorf("PruneBuildLogs: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("PruneBuildLogs rows: %w", err)
	}
	return int(n), nil
}

// DeleteBuildLogsForProject removes every archived build log under a
// project name. Mirrors DeleteBuildRecordsForProject.
func (d *DB) DeleteBuildLogsForProject(ctx context.Context, project string) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM "BuildLog" WHERE "project"=$1`, project); err != nil {
		return fmt.Errorf("DeleteBuildLogsForProject: %w", err)
	}
	return nil
}
