package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/lib/pq"
)

// DeployVerdict is one row of "DeployVerdict" (see schema.sql).
type DeployVerdict struct {
	ID            int64
	Namespace     string
	EnvName       string
	Project       string
	Service       string // short name
	Env           string // env group
	Build         string
	PreviousBuild string
	Image         string
	PreviousImage string
	DeployedAt    time.Time
	ServingSince  time.Time
	WindowEndsAt  time.Time
	State         string
	Summary       string
	Evidence      json.RawMessage
	Signals       json.RawMessage
	Checks        json.RawMessage
	Guard         string
	GuardDetail   string
	DecidedAt     time.Time // zero while watching
	CreatedAt     time.Time
}

const deployVerdictCols = `"id","namespace","envName","project","service","env","build","previousBuild","image","previousImage",
	"deployedAt","servingSince","windowEndsAt","state","summary","evidence","signals","checks","guard","guardDetail","decidedAt","createdAt"`

func scanDeployVerdict(sc interface{ Scan(...any) error }) (DeployVerdict, error) {
	var v DeployVerdict
	var decided sql.NullTime
	var evidence, signals, checks []byte
	err := sc.Scan(&v.ID, &v.Namespace, &v.EnvName, &v.Project, &v.Service, &v.Env, &v.Build, &v.PreviousBuild, &v.Image, &v.PreviousImage,
		&v.DeployedAt, &v.ServingSince, &v.WindowEndsAt, &v.State, &v.Summary, &evidence, &signals, &checks, &v.Guard, &v.GuardDetail, &decided, &v.CreatedAt)
	if err != nil {
		return v, err
	}
	v.Evidence, v.Signals, v.Checks = evidence, signals, checks
	if decided.Valid {
		v.DecidedAt = decided.Time
	}
	return v, nil
}

func jsonOr(raw json.RawMessage, def string) string {
	if len(raw) == 0 {
		return def
	}
	return string(raw)
}

// InsertDeployVerdict adds v unless a row for the same rollout exists.
// inserted is false when one did; v.ID is set either way.
func (d *DB) InsertDeployVerdict(ctx context.Context, v *DeployVerdict) (inserted bool, err error) {
	err = d.QueryRowContext(ctx, `
		INSERT INTO "DeployVerdict" ("namespace","envName","project","service","env","build","previousBuild","image","previousImage",
			"deployedAt","servingSince","windowEndsAt","state","summary","evidence","signals","checks","guard","guardDetail")
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)
		ON CONFLICT ("namespace","envName","servingSince") DO NOTHING
		RETURNING "id"`,
		v.Namespace, v.EnvName, v.Project, v.Service, v.Env, v.Build, v.PreviousBuild, v.Image, v.PreviousImage,
		v.DeployedAt.UTC(), v.ServingSince.UTC(), v.WindowEndsAt.UTC(), v.State, v.Summary,
		jsonOr(v.Evidence, "[]"), jsonOr(v.Signals, "{}"), jsonOr(v.Checks, "[]"), v.Guard, v.GuardDetail,
	).Scan(&v.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("insert deploy verdict: %w", err)
	}
	return true, nil
}

// DecideDeployVerdict writes the verdict onto a row still watching. ok is
// false when another writer decided it first, so its side effects (notify,
// guard) must not run twice.
func (d *DB) DecideDeployVerdict(ctx context.Context, v DeployVerdict) (ok bool, err error) {
	res, err := d.ExecContext(ctx, `
		UPDATE "DeployVerdict" SET "state"=$2, "summary"=$3, "evidence"=$4, "signals"=$5, "checks"=$6, "decidedAt"=$7
		WHERE "id"=$1 AND "state"='watching'`,
		v.ID, v.State, v.Summary, jsonOr(v.Evidence, "[]"), jsonOr(v.Signals, "{}"), jsonOr(v.Checks, "[]"), v.DecidedAt.UTC())
	if err != nil {
		return false, fmt.Errorf("decide deploy verdict: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetDeployVerdictGuard records what the guard did.
func (d *DB) SetDeployVerdictGuard(ctx context.Context, id int64, guard, detail string) error {
	if _, err := d.ExecContext(ctx, `UPDATE "DeployVerdict" SET "guard"=$2, "guardDetail"=$3 WHERE "id"=$1`, id, guard, detail); err != nil {
		return fmt.Errorf("set deploy verdict guard: %w", err)
	}
	return nil
}

// SupersedeDeployVerdicts ends the checks of an environment's rollouts from
// before servingSince that never got a verdict.
func (d *DB) SupersedeDeployVerdicts(ctx context.Context, namespace, envName string, servingSince time.Time, state, summary string, at time.Time) error {
	if _, err := d.ExecContext(ctx, `
		UPDATE "DeployVerdict" SET "state"=$4, "summary"=$5, "decidedAt"=$6
		WHERE "namespace"=$1 AND "envName"=$2 AND "servingSince" < $3 AND "state"='watching'`,
		namespace, envName, servingSince.UTC(), state, summary, at.UTC()); err != nil {
		return fmt.Errorf("supersede deploy verdicts: %w", err)
	}
	return nil
}

// LatestDeployVerdicts returns the newest row of every environment, keyed
// "<namespace>/<envName>". It steps from one environment to the next on
// DeployVerdict_env_idx instead of reading every row: it runs on each tick
// over 90 days of rows.
func (d *DB) LatestDeployVerdicts(ctx context.Context) (map[string]DeployVerdict, error) {
	rows, err := d.QueryContext(ctx, `
		WITH RECURSIVE env AS (
			(SELECT "namespace","envName" FROM "DeployVerdict" ORDER BY "namespace","envName" LIMIT 1)
			UNION ALL
			SELECT n."namespace", n."envName" FROM env CROSS JOIN LATERAL (
				SELECT "namespace","envName" FROM "DeployVerdict"
				WHERE ("namespace","envName") > (env."namespace", env."envName")
				ORDER BY "namespace","envName" LIMIT 1) n
		)
		SELECT v.* FROM env CROSS JOIN LATERAL (
			SELECT `+deployVerdictCols+` FROM "DeployVerdict" d
			WHERE d."namespace" = env."namespace" AND d."envName" = env."envName"
			ORDER BY d."servingSince" DESC LIMIT 1) v`)
	if err != nil {
		return nil, fmt.Errorf("latest deploy verdicts: %w", err)
	}
	defer rows.Close()
	out := map[string]DeployVerdict{}
	for rows.Next() {
		v, err := scanDeployVerdict(rows)
		if err != nil {
			return nil, fmt.Errorf("scan deploy verdict: %w", err)
		}
		out[v.Namespace+"/"+v.EnvName] = v
	}
	return out, rows.Err()
}

// ListDeployVerdicts returns a service's rows, newest first. env "" means
// every environment; the first-seen baseline rows are left out.
func (d *DB) ListDeployVerdicts(ctx context.Context, project, service, env string, limit int) ([]DeployVerdict, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := d.QueryContext(ctx, `
		SELECT `+deployVerdictCols+` FROM "DeployVerdict"
		WHERE "project"=$1 AND "service"=$2 AND ($3='' OR "env"=$3) AND "state" <> 'baseline'
		ORDER BY "servingSince" DESC LIMIT $4`, project, service, env, limit)
	if err != nil {
		return nil, fmt.Errorf("list deploy verdicts: %w", err)
	}
	defer rows.Close()
	out := []DeployVerdict{}
	for rows.Next() {
		v, err := scanDeployVerdict(rows)
		if err != nil {
			return nil, fmt.Errorf("scan deploy verdict: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// LatestDeployVerdictsForEnv returns the newest verdict of every service
// of project in one env group (a pull request's preview), by service.
func (d *DB) LatestDeployVerdictsForEnv(ctx context.Context, project, env string) ([]DeployVerdict, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT DISTINCT ON ("service") `+deployVerdictCols+` FROM "DeployVerdict"
		WHERE "project"=$1 AND "env"=$2 AND "state" <> 'baseline'
		ORDER BY "service", "servingSince" DESC`, project, env)
	if err != nil {
		return nil, fmt.Errorf("latest deploy verdicts of %s: %w", env, err)
	}
	defer rows.Close()
	out := []DeployVerdict{}
	for rows.Next() {
		v, err := scanDeployVerdict(rows)
		if err != nil {
			return nil, fmt.Errorf("scan deploy verdict: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeployVerdictsByBuild returns, for each build of the service that has
// one, its newest verdict per environment.
func (d *DB) DeployVerdictsByBuild(ctx context.Context, project, service string, builds []string) (map[string][]DeployVerdict, error) {
	out := map[string][]DeployVerdict{}
	if len(builds) == 0 {
		return out, nil
	}
	rows, err := d.QueryContext(ctx, `
		SELECT DISTINCT ON ("build","env") `+deployVerdictCols+` FROM "DeployVerdict"
		WHERE "project"=$1 AND "service"=$2 AND "build" = ANY($3) AND "state" <> 'baseline'
		ORDER BY "build","env","servingSince" DESC`, project, service, pq.Array(builds))
	if err != nil {
		return nil, fmt.Errorf("deploy verdicts by build: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scanDeployVerdict(rows)
		if err != nil {
			return nil, fmt.Errorf("scan deploy verdict: %w", err)
		}
		out[v.Build] = append(out[v.Build], v)
	}
	for _, vs := range out {
		sort.Slice(vs, func(i, j int) bool { return vs[i].Env < vs[j].Env })
	}
	return out, rows.Err()
}

// PruneDeployVerdicts deletes rows older than before, keeping each
// environment's newest (the next rollout compares against it).
func (d *DB) PruneDeployVerdicts(ctx context.Context, before time.Time) (int64, error) {
	res, err := d.ExecContext(ctx, `
		DELETE FROM "DeployVerdict" v WHERE v."servingSince" < $1
		AND EXISTS (SELECT 1 FROM "DeployVerdict" n WHERE n."namespace"=v."namespace" AND n."envName"=v."envName" AND n."servingSince" > v."servingSince")`,
		before.UTC())
	if err != nil {
		return 0, fmt.Errorf("prune deploy verdicts: %w", err)
	}
	return res.RowsAffected()
}

// NewErrorGroup is an error fingerprint first seen in a window.
type NewErrorGroup struct {
	Fingerprint string    `json:"fingerprint"`
	Message     string    `json:"message"`
	Count       int64     `json:"count"`
	FirstSeen   time.Time `json:"firstSeen"`
}

// ReplicaSetRef names a Deployment's current ReplicaSet; Name "" when it
// isn't known.
type ReplicaSetRef struct{ Deployment, Name string }

// maxPodPrefix is what the API server keeps of a generateName: the name
// limit less its five random characters.
const maxPodPrefix = 58

// NewErrorFingerprints returns the error groups of an environment seen in
// [from, to) and never in the lookback before from, most frequent first.
// Pods of the Deployment's other ReplicaSets are left out: what a pod logs
// while it is replaced says nothing about the version that replaces it.
func (d *DB) NewErrorFingerprints(ctx context.Context, project, serviceFQN, env string, current ReplicaSetRef, from, to time.Time, lookback time.Duration, limit int) ([]NewErrorGroup, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}
	currentPods, anyPods := "", ""
	if current.Name != "" {
		currentPods, anyPods = current.Name+"-", current.Deployment+"-"
		currentPods = currentPods[:min(len(currentPods), maxPodPrefix)]
	}
	rows, err := d.QueryContext(ctx, `
		SELECT e.fingerprint, MIN(e.message), SUM(e."count"), MIN(e.ts)
		FROM "ErrorEvent" e
		WHERE e.project=$1 AND e.service=$2 AND e.env=$3 AND e.ts >= $4 AND e.ts < $5 AND e."minute" IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM "ErrorEvent" p
		      WHERE p.project=e.project AND p.service=e.service AND p.fingerprint=e.fingerprint
		        AND p.ts >= $6 AND p.ts < $4)
		  AND ($8 = '' OR starts_with(e.pod, $8) OR NOT starts_with(e.pod, $9)
		       OR substr(e.pod, length($9) + 1) !~ '^[a-z0-9]{1,10}-?[a-z0-9]{5}$')
		GROUP BY e.fingerprint
		ORDER BY SUM(e."count") DESC, MIN(e.ts)
		LIMIT $7`,
		project, serviceFQN, env, from.UTC(), to.UTC(), from.Add(-lookback).UTC(), limit, currentPods, anyPods)
	if err != nil {
		return nil, fmt.Errorf("new error fingerprints: %w", err)
	}
	defer rows.Close()
	out := []NewErrorGroup{}
	for rows.Next() {
		var g NewErrorGroup
		if err := rows.Scan(&g.Fingerprint, &g.Message, &g.Count, &g.FirstSeen); err != nil {
			return nil, fmt.Errorf("scan new error group: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// RequestSample is one stored request, reduced to what the deploy check
// weighs: Sampled rows stand for SampleEvery requests each.
type RequestSample struct {
	Status     int
	DurationMs int64
	Sampled    bool
}

// RequestSamples returns an environment's stored requests in [from, to),
// at most limit of them (the newest).
func (d *LogDB) RequestSamples(ctx context.Context, project, serviceFQN, env string, from, to time.Time, limit int) ([]RequestSample, error) {
	out := []RequestSample{}
	err := d.withLogQueryTimeout(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT "status","durationMs","sampled" FROM "HttpRequest"
			WHERE "project"=$1 AND "service"=$2 AND "env"=$3 AND "ts" >= $4 AND "ts" < $5
			ORDER BY "id" DESC LIMIT $6`, project, serviceFQN, env, from.UTC(), to.UTC(), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r RequestSample
			if err := rows.Scan(&r.Status, &r.DurationMs, &r.Sampled); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("request samples: %w", err)
	}
	return out, nil
}
