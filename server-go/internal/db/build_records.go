// Build summary archive (deployment history). Companion to
// build_logs.go: where BuildLog keeps the log tail, BuildRecord keeps
// the build's SUMMARY (commit, image, status, timing, who triggered)
// so the Deployments tab can show past builds after the retention
// cleanup deletes the KusoBuild CR. One row per build, keyed on the CR
// name (stable, unique per build). The summary is tiny (~a few hundred
// bytes), so retention here is generous — we keep the record long after
// the CR and even the log tail are gone.

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// BuildRecord is the archived summary of one finished build. Field set
// mirrors the handler's buildSummary so the read path can reconstruct a
// row identical to a live-CR-derived one.
type BuildRecord struct {
	BuildName string
	Project   string
	Service   string
	// BuiltAs is the service's name when the image was pushed, "" when that
	// is Service. The image is in the registry under it.
	BuiltAs         string
	Branch          string
	CommitSha       string
	CommitMessage   string
	ImageTag        string
	Status          string
	StartedAt       string
	FinishedAt      string
	TriggeredBy     string
	TriggeredByUser string
	ErrorMessage    string
	CreatedAt       time.Time
	// PreviewEnv, PreviewPR and TargetEnv say what the build was made for
	// (builds.AnnPreviewEnv and friends). The per-service and per-project
	// lists leave them empty.
	PreviewEnv string
	PreviewPR  string
	TargetEnv  string
	// BuildCheck: the build only checked that a dependency bump builds and
	// was never deployed. nil for a record saved before the column existed.
	BuildCheck *bool
}

// SaveBuildRecord upserts a build's summary. Called from the build
// status poller at the same terminal-phase transition that archives the
// log tail. Upsert (not insert) so a re-poll of the same terminal build
// refreshes the row rather than erroring.
func (d *DB) SaveBuildRecord(ctx context.Context, r BuildRecord) error {
	if r.BuildName == "" {
		return fmt.Errorf("SaveBuildRecord: empty buildName")
	}
	_, err := d.ExecContext(ctx, `
		INSERT INTO "BuildRecord"(
			"buildName","project","service","branch","commitSha","commitMessage",
			"imageTag","status","startedAt","finishedAt","triggeredBy",
			"triggeredByUser","errorMessage","previewEnv","previewPR","targetEnv","buildCheck","builtAs")
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		ON CONFLICT("buildName") DO UPDATE SET
			"project"=excluded."project",
			-- A poller still holding the build from before a rename must not
			-- take the row back to the old name.
			"service"=CASE WHEN "BuildRecord"."builtAs"<>'' THEN "BuildRecord"."service" ELSE excluded."service" END,
			"builtAs"=CASE WHEN "BuildRecord"."builtAs"<>'' THEN "BuildRecord"."builtAs" ELSE excluded."builtAs" END,
			"branch"=excluded."branch",
			"commitSha"=excluded."commitSha",
			"commitMessage"=excluded."commitMessage",
			"imageTag"=excluded."imageTag",
			"status"=excluded."status",
			"startedAt"=excluded."startedAt",
			"finishedAt"=excluded."finishedAt",
			"triggeredBy"=excluded."triggeredBy",
			"triggeredByUser"=excluded."triggeredByUser",
			"errorMessage"=excluded."errorMessage",
			"previewEnv"=excluded."previewEnv",
			"previewPR"=excluded."previewPR",
			"targetEnv"=excluded."targetEnv",
			"buildCheck"=excluded."buildCheck"
	`, r.BuildName, r.Project, r.Service, r.Branch, r.CommitSha, r.CommitMessage,
		r.ImageTag, r.Status, r.StartedAt, r.FinishedAt, r.TriggeredBy,
		r.TriggeredByUser, r.ErrorMessage, r.PreviewEnv, r.PreviewPR, r.TargetEnv, r.BuildCheck, r.BuiltAs)
	if err != nil {
		return fmt.Errorf("SaveBuildRecord: %w", err)
	}
	return nil
}

// buildRecordCap bounds ListBuildRecords. BuildRecord is the permanent
// post-GC archive; a service on continuous deploys accumulates thousands
// of rows, and the Deployments tab fetched ALL of them on every open
// (then dedup'd in Go against live CRs). The newest ~100 cover every
// realistic "scroll back through recent deploys / roll back" need; the
// archive isn't a forensic log.
const buildRecordCap = 100

// ListBuildRecords returns up to `limit` archived build summaries for a
// service, newest-first by createdAt. limit<=0 (or >cap) clamps to
// buildRecordCap. Used by the Deployments list to backfill builds whose
// live CR has been GC'd.
func (d *DB) ListBuildRecords(ctx context.Context, project, service string, limit int) ([]BuildRecord, error) {
	if limit <= 0 || limit > buildRecordCap {
		limit = buildRecordCap
	}
	rows, err := d.QueryContext(ctx, `
		SELECT "buildName","project","service","branch","commitSha","commitMessage",
		       "imageTag","status","startedAt","finishedAt","triggeredBy",
		       "triggeredByUser","errorMessage","createdAt","builtAs"
		  FROM "BuildRecord"
		 WHERE "project"=$1 AND "service"=$2
		 ORDER BY "createdAt" DESC
		 LIMIT $3`, project, service, limit)
	if err != nil {
		return nil, fmt.Errorf("ListBuildRecords: %w", err)
	}
	defer rows.Close()
	var out []BuildRecord
	for rows.Next() {
		var r BuildRecord
		if err := rows.Scan(&r.BuildName, &r.Project, &r.Service, &r.Branch,
			&r.CommitSha, &r.CommitMessage, &r.ImageTag, &r.Status, &r.StartedAt,
			&r.FinishedAt, &r.TriggeredBy, &r.TriggeredByUser, &r.ErrorMessage,
			&r.CreatedAt, &r.BuiltAs); err != nil {
			return nil, fmt.Errorf("ListBuildRecords scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestProjectBuildRecords returns the newest archived build of every
// (service, branch) of a project, newest first. The canvas's
// latest-per-service endpoint backfills from it once the retention sweep
// deleted a service's live CRs; a service that builds rarely must not
// drop out because its siblings build often.
func (d *DB) LatestProjectBuildRecords(ctx context.Context, project string) ([]BuildRecord, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT * FROM (
			SELECT DISTINCT ON ("service","branch")
			       "buildName","project","service","branch","commitSha","commitMessage",
			       "imageTag","status","startedAt","finishedAt","triggeredBy",
			       "triggeredByUser","errorMessage","createdAt"
			  FROM "BuildRecord"
			 WHERE "project"=$1
			 ORDER BY "service","branch","createdAt" DESC
		) latest
		 ORDER BY "createdAt" DESC`, project)
	if err != nil {
		return nil, fmt.Errorf("LatestProjectBuildRecords: %w", err)
	}
	defer rows.Close()
	var out []BuildRecord
	for rows.Next() {
		var r BuildRecord
		if err := rows.Scan(&r.BuildName, &r.Project, &r.Service, &r.Branch,
			&r.CommitSha, &r.CommitMessage, &r.ImageTag, &r.Status, &r.StartedAt,
			&r.FinishedAt, &r.TriggeredBy, &r.TriggeredByUser, &r.ErrorMessage,
			&r.CreatedAt); err != nil {
			return nil, fmt.Errorf("LatestProjectBuildRecords scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// fleetBuildRecordCap bounds ListSucceededBuildRecordsSince. A day of
// deploys across every project is a few hundred rows at most; the cap
// only stops a pathological range from reading the whole archive.
const fleetBuildRecordCap = 2000

// ListSucceededBuildRecordsSince returns successful builds archived at
// or after since, across every project, newest-first. createdAt is the
// insert at the build's terminal transition, so it is the deploy time.
// Callers filter by project visibility.
func (d *DB) ListSucceededBuildRecordsSince(ctx context.Context, since time.Time) ([]BuildRecord, error) {
	return d.ListBuildRecordsSince(ctx, since, "succeeded")
}

// ListBuildRecordsSince is ListSucceededBuildRecordsSince for any
// terminal status ("succeeded", "failed", ...).
func (d *DB) ListBuildRecordsSince(ctx context.Context, since time.Time, status string) ([]BuildRecord, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "buildName","project","service","branch","commitSha","commitMessage",
		       "imageTag","status","startedAt","finishedAt","triggeredBy",
		       "triggeredByUser","errorMessage","createdAt",
		       COALESCE("previewEnv",''),"targetEnv","buildCheck"
		  FROM "BuildRecord"
		 WHERE "createdAt" >= $1 AND "status" = $2
		 ORDER BY "createdAt" DESC
		 LIMIT $3`, since, status, fleetBuildRecordCap)
	if err != nil {
		return nil, fmt.Errorf("ListBuildRecordsSince: %w", err)
	}
	defer rows.Close()
	var out []BuildRecord
	for rows.Next() {
		var r BuildRecord
		if err := rows.Scan(&r.BuildName, &r.Project, &r.Service, &r.Branch,
			&r.CommitSha, &r.CommitMessage, &r.ImageTag, &r.Status, &r.StartedAt,
			&r.FinishedAt, &r.TriggeredBy, &r.TriggeredByUser, &r.ErrorMessage,
			&r.CreatedAt, &r.PreviewEnv, &r.TargetEnv, &r.BuildCheck); err != nil {
			return nil, fmt.Errorf("ListSucceededBuildRecordsSince scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetBuildImage returns the archived service short-name + image tag +
// status for one build, for the rollback fallback when the live CR is
// gone. ok=false when no record exists. The image's repository is
// "<registry>/<project>/<BuildProvenance.BuiltAs>".
func (d *DB) GetBuildImage(ctx context.Context, project, buildName string) (service, tag, phase string, ok bool, err error) {
	row := d.QueryRowContext(ctx,
		`SELECT "service","imageTag","status" FROM "BuildRecord" WHERE "buildName"=$1 AND "project"=$2`,
		buildName, project)
	if scanErr := row.Scan(&service, &tag, &phase); scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return "", "", "", false, nil
		}
		return "", "", "", false, fmt.Errorf("GetBuildImage: %w", scanErr)
	}
	return service, tag, phase, true, nil
}

// BuildProvenance is what an archived build was built from and for, so a
// rollback to it passes the same checks as one to a live build. PreviewEnv
// is nil for a record saved before the column existed.
type BuildProvenance struct {
	Branch               string
	PreviewEnv           *string
	PreviewPR, TargetEnv string
	// BuiltAs is the service's name when the image was pushed.
	BuiltAs string
}

// GetBuildProvenance returns the zero value when the record is missing.
func (d *DB) GetBuildProvenance(ctx context.Context, project, buildName string) (BuildProvenance, error) {
	var p BuildProvenance
	var preview sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT "branch","previewEnv","previewPR","targetEnv",COALESCE(NULLIF("builtAs",''),"service") FROM "BuildRecord" WHERE "buildName"=$1 AND "project"=$2`,
		buildName, project).Scan(&p.Branch, &preview, &p.PreviewPR, &p.TargetEnv, &p.BuiltAs)
	if errors.Is(err, sql.ErrNoRows) {
		return BuildProvenance{}, nil
	}
	if err != nil {
		return BuildProvenance{}, fmt.Errorf("GetBuildProvenance: %w", err)
	}
	if preview.Valid {
		p.PreviewEnv = &preview.String
	}
	return p, nil
}

// DeleteBuildRecordsForProject removes every archived summary under a
// project name, including those of services that no longer exist.
func (d *DB) DeleteBuildRecordsForProject(ctx context.Context, project string) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM "BuildRecord" WHERE "project"=$1`, project); err != nil {
		return fmt.Errorf("DeleteBuildRecordsForProject: %w", err)
	}
	return nil
}

// ListArchivedImages returns one row per archived build in a project (or
// all projects when project==""), carrying the fields the image-
// retention sweep needs. Used to extend the rollback-window sweep over
// builds whose CR is already GC'd.
func (d *DB) ListArchivedImages(ctx context.Context, project string) ([]ArchivedImage, error) {
	var rows *sql.Rows
	var err error
	if project == "" {
		rows, err = d.QueryContext(ctx, `
			SELECT "buildName","project","service",COALESCE(NULLIF("builtAs",''),"service"),"imageTag","status","createdAt","branch",COALESCE("previewEnv",''),"targetEnv",COALESCE("buildCheck",false)
			  FROM "BuildRecord" WHERE "imageTag" <> ''`)
	} else {
		rows, err = d.QueryContext(ctx, `
			SELECT "buildName","project","service",COALESCE(NULLIF("builtAs",''),"service"),"imageTag","status","createdAt","branch",COALESCE("previewEnv",''),"targetEnv",COALESCE("buildCheck",false)
			  FROM "BuildRecord" WHERE "project"=$1 AND "imageTag" <> ''`, project)
	}
	if err != nil {
		return nil, fmt.Errorf("ListArchivedImages: %w", err)
	}
	defer rows.Close()
	var out []ArchivedImage
	for rows.Next() {
		var a ArchivedImage
		if err := rows.Scan(&a.BuildName, &a.Project, &a.Service, &a.BuiltAs, &a.ImageTag, &a.Status, &a.CreatedAt,
			&a.Branch, &a.PreviewEnv, &a.TargetEnv, &a.BuildCheck); err != nil {
			return nil, fmt.Errorf("ListArchivedImages scan: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ArchivedImage is the image-retention projection of a BuildRecord.
type ArchivedImage struct {
	BuildName string
	Project   string
	Service   string
	BuiltAs   string // the image's repository is <project>/<BuiltAs>
	ImageTag  string
	Status    string
	CreatedAt time.Time
	// Branch, PreviewEnv, TargetEnv and BuildCheck say what the build was
	// made for, as on BuildRecord.
	Branch     string
	PreviewEnv string
	TargetEnv  string
	BuildCheck bool
}

// ClearImageTag blanks the imageTag on a record after its registry
// image has been pruned (aged past the rollback window). The record
// stays in the Deployments list as history, but a cleared imageTag
// signals "no longer rollback-able" to the UI and the rollback handler.
func (d *DB) ClearImageTag(ctx context.Context, project, buildName string) error {
	_, err := d.ExecContext(ctx,
		`UPDATE "BuildRecord" SET "imageTag"='' WHERE "project"=$1 AND "buildName"=$2`,
		project, buildName)
	if err != nil {
		return fmt.Errorf("ClearImageTag: %w", err)
	}
	return nil
}

// PruneBuildRecords drops archived build summaries older than `before`,
// EXCEPT any row whose imageTag is still set — those are the rows the
// image-retention sweep has not yet untagged, i.e. still rollback-able,
// and dropping one would strand its registry image with no record that it
// exists.
//
// BuildRecord was the only unbounded table on the hot deploy path: every
// build writes a row, nothing ever removed one, and the image-retention
// sweep reads the WHOLE table once per namespace every 6 minutes. At
// 22 projects that is merely wasteful; at 10x it is the first thing to
// fall over.
//
// Keeps the newest `keepPerService` rows per (project, service)
// regardless of age, so a service that hasn't deployed in months still
// shows its deployment history.
func (d *DB) PruneBuildRecords(ctx context.Context, before time.Time, keepPerService int) (int, error) {
	if keepPerService < 0 {
		keepPerService = 0
	}
	res, err := d.ExecContext(ctx, `
DELETE FROM "BuildRecord" b
 USING (
         SELECT "buildName",
                row_number() OVER (
                  PARTITION BY "project", "service"
                  ORDER BY "createdAt" DESC
                ) AS rn
           FROM "BuildRecord"
       ) ranked
 WHERE ranked."buildName" = b."buildName"
   AND ranked.rn > $2
   AND b."createdAt" < $1
   AND COALESCE(b."imageTag", '') = ''`, before.UTC(), keepPerService)
	if err != nil {
		return 0, fmt.Errorf("PruneBuildRecords: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// DeleteBuildRecordsForService removes archived summaries for a service
// — called on service delete so history doesn't outlive the service.
// Mirrors DeleteBuildLogsForService.
func (d *DB) DeleteBuildRecordsForService(ctx context.Context, project, service string) error {
	_, err := d.ExecContext(ctx,
		`DELETE FROM "BuildRecord" WHERE "project"=$1 AND "service"=$2`,
		project, service)
	if err != nil {
		return fmt.Errorf("DeleteBuildRecordsForService: %w", err)
	}
	return nil
}
