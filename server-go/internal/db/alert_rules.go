// Alert rule storage. Rules are evaluated by the alerts.Engine on a
// 1-minute ticker; a fired rule emits a notify.Event of the configured
// severity and stamps lastFiredAt to throttle re-firing.

package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AlertRule kinds. We keep this list short on purpose — every kind
// needs corresponding eval logic in the alert engine.
const (
	AlertKindLogMatch = "log_match" // count log lines matching .Query >= ThresholdInt
	AlertKindNodeCPU  = "node_cpu"  // any node CPU > ThresholdFloat (%)
	AlertKindNodeMem  = "node_mem"  // any node mem > ThresholdFloat (%)
	AlertKindNodeDisk = "node_disk" // any node disk > ThresholdFloat (%)

	// Episodic kinds: fire once when a condition starts, send a
	// resolution when it clears (FiringSince tracks the open episode).
	AlertKindHTTP5xxRate    = "http_5xx_rate"    // 5xx share of requests >= ThresholdFloat (%), needs >= ThresholdInt requests
	AlertKindHTTPP95Latency = "http_p95_latency" // p95 latency >= ThresholdFloat (ms), needs >= ThresholdInt requests
	AlertKindCertExpiry     = "cert_expiry"      // TLS cert expires within ThresholdInt days, or its Certificate isn't Ready
	AlertKindDNSMismatch    = "dns_mismatch"     // env host doesn't resolve to the cluster's ingress IPs
	// Workload kinds, also episodic.
	AlertKindCrashloop          = "crashloop"           // a container is in CrashLoopBackOff, or restarted >= ThresholdInt times with the last restart inside the window
	AlertKindDeployFailed       = "deploy_failed"       // a service's newest finished build failed or its release hook failed
	AlertKindHealthcheckFailing = "healthcheck_failing" // the uptime check has failed for >= ThresholdInt minutes
	AlertKindRolloutFailing     = "rollout_failing"     // a rollout's new pods fail (health check, crash, image pull) while the previous version keeps serving
)

// IsEpisodicAlertKind reports whether kind uses fire-once + resolve
// semantics instead of the throttled re-fire of the original kinds.
func IsEpisodicAlertKind(kind string) bool {
	switch kind {
	case AlertKindHTTP5xxRate, AlertKindHTTPP95Latency, AlertKindCertExpiry, AlertKindDNSMismatch,
		AlertKindCrashloop, AlertKindDeployFailed, AlertKindHealthcheckFailing, AlertKindRolloutFailing:
		return true
	}
	return false
}

// IsAlertKind reports whether kind is one a user's rule can have.
func IsAlertKind(kind string) bool {
	switch kind {
	case AlertKindLogMatch, AlertKindNodeCPU, AlertKindNodeMem, AlertKindNodeDisk:
		return true
	}
	return IsEpisodicAlertKind(kind)
}

// AlertTargetState is one target of an episodic rule.
type AlertTargetState struct {
	// Fired is when it last notified.
	Fired time.Time `json:"fired"`
	// Held: breaching, but inside the cooldown of its last notification.
	Held bool `json:"held,omitempty"`
}

type AlertRule struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Enabled         bool       `json:"enabled"`
	Kind            string     `json:"kind"`
	Project         string     `json:"project,omitempty"`
	Service         string     `json:"service,omitempty"`
	Env             string     `json:"env,omitempty"`
	Query           string     `json:"query,omitempty"`
	ThresholdInt    *int64     `json:"thresholdInt,omitempty"`
	ThresholdFloat  *float64   `json:"thresholdFloat,omitempty"`
	WindowSeconds   int        `json:"windowSeconds"`
	Severity        string     `json:"severity"`
	ThrottleSeconds int        `json:"throttleSeconds"`
	LastFiredAt     *time.Time `json:"lastFiredAt,omitempty"`
	// FiringSince is set while an episodic rule's condition holds;
	// FiringTargets names what's breaching (env names, hosts) so a new
	// target joining an open episode can still page.
	FiringSince   *time.Time `json:"firingSince,omitempty"`
	FiringTargets []string   `json:"firingTargets,omitempty"`
	// TargetState is when each target last notified, so one service's alert
	// doesn't hold back another's.
	TargetState map[string]AlertTargetState `json:"-"`
	CreatedAt   time.Time                   `json:"createdAt"`
	UpdatedAt   time.Time                   `json:"updatedAt"`
}

var ErrAlertNotFound = errors.New("alert rule not found")

func (d *DB) CreateAlertRule(ctx context.Context, r AlertRule) error {
	_, err := d.ExecContext(ctx, `
		INSERT INTO "AlertRule"
		  ("id","name","enabled","kind","project","service","env","query","thresholdInt","thresholdFloat","windowSeconds","severity","throttleSeconds")
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		r.ID, r.Name, r.Enabled, r.Kind, r.Project, r.Service, r.Env, r.Query,
		nullableInt(r.ThresholdInt), nullableFloat(r.ThresholdFloat),
		r.WindowSeconds, r.Severity, r.ThrottleSeconds,
	)
	if err != nil {
		return fmt.Errorf("insert alert rule: %w", err)
	}
	return nil
}

func (d *DB) ListAlertRules(ctx context.Context) ([]AlertRule, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "id","name","enabled","kind",COALESCE("project",''),COALESCE("service",''),COALESCE("env",''),"query","thresholdInt","thresholdFloat","windowSeconds","severity","throttleSeconds","lastFiredAt","firingSince","firingTargets","targetState","createdAt","updatedAt"
		FROM "AlertRule"
		ORDER BY "name" ASC`)
	if err != nil {
		return nil, fmt.Errorf("list alert rules: %w", err)
	}
	defer rows.Close()
	out := []AlertRule{}
	for rows.Next() {
		var r AlertRule
		var ti sql.NullInt64
		var tf sql.NullFloat64
		var lastFired, firingSince, created, updated sql.NullTime
		var targets, state string
		if err := rows.Scan(&r.ID, &r.Name, &r.Enabled, &r.Kind, &r.Project, &r.Service, &r.Env,
			&r.Query, &ti, &tf, &r.WindowSeconds, &r.Severity, &r.ThrottleSeconds,
			&lastFired, &firingSince, &targets, &state, &created, &updated); err != nil {
			return nil, fmt.Errorf("scan alert rule: %w", err)
		}
		if ti.Valid {
			v := ti.Int64
			r.ThresholdInt = &v
		}
		if tf.Valid {
			v := tf.Float64
			r.ThresholdFloat = &v
		}
		if lastFired.Valid {
			t := lastFired.Time
			r.LastFiredAt = &t
		}
		if firingSince.Valid {
			t := firingSince.Time
			r.FiringSince = &t
		}
		if targets != "" {
			r.FiringTargets = strings.Split(targets, ",")
		}
		if state != "" {
			_ = json.Unmarshal([]byte(state), &r.TargetState)
		}
		if created.Valid {
			r.CreatedAt = created.Time
		}
		if updated.Valid {
			r.UpdatedAt = updated.Time
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetAlertRuleScope returns a rule's project ("" = cluster-wide) and
// kind, for the per-project permission check before a mutation.
func (d *DB) GetAlertRuleScope(ctx context.Context, id string) (project, kind string, err error) {
	err = d.QueryRowContext(ctx,
		`SELECT COALESCE("project",''), "kind" FROM "AlertRule" WHERE "id" = $1`, id,
	).Scan(&project, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrAlertNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("get alert rule scope: %w", err)
	}
	return project, kind, nil
}

func (d *DB) DeleteAlertRule(ctx context.Context, id string) error {
	res, err := d.ExecContext(ctx, `DELETE FROM "AlertRule" WHERE "id" = $1`, id)
	if err != nil {
		return fmt.Errorf("delete alert rule: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAlertNotFound
	}
	return nil
}

// MarkAlertFired stamps lastFiredAt for throttling.
func (d *DB) MarkAlertFired(ctx context.Context, id string, at time.Time) error {
	_, err := d.ExecContext(ctx, `UPDATE "AlertRule" SET "lastFiredAt" = $1, "updatedAt" = CURRENT_TIMESTAMP WHERE "id" = $2`, at.UTC(), id)
	if err != nil {
		return fmt.Errorf("mark fired: %w", err)
	}
	return nil
}

// SetAlertEpisode records an episodic rule's state: since=nil closes the
// episode. lastFired=nil leaves lastFiredAt untouched (a resolution
// keeps the last fire time so the cooldown still applies to a flap).
func (d *DB) SetAlertEpisode(ctx context.Context, id string, since *time.Time, targets []string, state map[string]AlertTargetState, lastFired *time.Time) error {
	stateArg := ""
	if len(state) > 0 {
		b, err := json.Marshal(state)
		if err != nil {
			return fmt.Errorf("set alert episode: %w", err)
		}
		stateArg = string(b)
	}
	var sinceArg, lastArg any
	if since != nil {
		sinceArg = since.UTC()
	}
	if lastFired != nil {
		lastArg = lastFired.UTC()
	}
	_, err := d.ExecContext(ctx, `
		UPDATE "AlertRule"
		SET "firingSince" = $1, "firingTargets" = $2,
		    "lastFiredAt" = COALESCE($3, "lastFiredAt"), "targetState" = $5, "updatedAt" = CURRENT_TIMESTAMP
		WHERE "id" = $4`,
		sinceArg, strings.Join(targets, ","), lastArg, id, stateArg)
	if err != nil {
		return fmt.Errorf("set alert episode: %w", err)
	}
	return nil
}

// UpdateAlertRule rewrites a rule's definition (everything Create sets but
// id and enabled). A changed kind or scope ends any open episode, since its
// firing targets were evaluated against the old definition.
func (d *DB) UpdateAlertRule(ctx context.Context, r AlertRule) error {
	res, err := d.ExecContext(ctx, `
		UPDATE "AlertRule" SET
		  "firingSince" = CASE WHEN "kind" = $3 AND COALESCE("project",'') = $4 AND COALESCE("service",'') = $5 AND COALESCE("env",'') = $6 THEN "firingSince" END,
		  "firingTargets" = CASE WHEN "kind" = $3 AND COALESCE("project",'') = $4 AND COALESCE("service",'') = $5 AND COALESCE("env",'') = $6 THEN "firingTargets" ELSE '' END,
		  "targetState" = CASE WHEN "kind" = $3 AND COALESCE("project",'') = $4 AND COALESCE("service",'') = $5 AND COALESCE("env",'') = $6 THEN "targetState" ELSE '' END,
		  "name" = $2, "kind" = $3, "project" = $4, "service" = $5, "env" = $6, "query" = $7,
		  "thresholdInt" = $8, "thresholdFloat" = $9, "windowSeconds" = $10, "severity" = $11,
		  "throttleSeconds" = $12, "updatedAt" = CURRENT_TIMESTAMP
		WHERE "id" = $1`,
		r.ID, r.Name, r.Kind, r.Project, r.Service, r.Env, r.Query,
		nullableInt(r.ThresholdInt), nullableFloat(r.ThresholdFloat),
		r.WindowSeconds, r.Severity, r.ThrottleSeconds,
	)
	if err != nil {
		return fmt.Errorf("update alert rule: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAlertNotFound
	}
	return nil
}

// GetAlertRule returns one rule.
func (d *DB) GetAlertRule(ctx context.Context, id string) (AlertRule, error) {
	rules, err := d.ListAlertRules(ctx)
	if err != nil {
		return AlertRule{}, err
	}
	for _, r := range rules {
		if r.ID == id {
			return r, nil
		}
	}
	return AlertRule{}, ErrAlertNotFound
}

// SetAlertEnabled toggles without rewriting other fields. Like a new scope,
// it ends an open episode: a rule turned back on reports what it finds then.
func (d *DB) SetAlertEnabled(ctx context.Context, id string, on bool) error {
	res, err := d.ExecContext(ctx, `
		UPDATE "AlertRule" SET
		  "firingSince" = CASE WHEN "enabled" = $1 THEN "firingSince" END,
		  "firingTargets" = CASE WHEN "enabled" = $1 THEN "firingTargets" ELSE '' END,
		  "targetState" = CASE WHEN "enabled" = $1 THEN "targetState" ELSE '' END,
		  "enabled" = $1, "updatedAt" = CURRENT_TIMESTAMP
		WHERE "id" = $2`, on, id)
	if err != nil {
		return fmt.Errorf("toggle alert: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAlertNotFound
	}
	return nil
}

func nullableInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// defaultRolloutFailingSeededKey marks that the default rollout_failing
// rule was offered once, so a rule the operator deletes stays deleted.
const defaultRolloutFailingSeededKey = "alerts.defaultRolloutFailingSeeded"

// EnsureDefaultAlertRules seeds an instance-wide rollout_failing rule the
// first time this runs on an instance. A surge pod that can't schedule,
// a ProgressDeadlineExceeded rollout or a never-ready new version is
// otherwise silent: the build reads green and the old version keeps
// serving. Like 0013's cert_expiry seed it is skipped when a
// rollout_failing rule already exists, and it never runs twice.
func (d *DB) EnsureDefaultAlertRules(ctx context.Context) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: seed default alert rules: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
INSERT INTO "Setting" (key, value, "updatedAt", "updatedBy")
VALUES ($1, 'true', $2, 'alerts-seed')
ON CONFLICT (key) DO NOTHING`, defaultRolloutFailingSeededKey, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("db: seed default alert rules marker: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO "AlertRule"
    ("id","name","enabled","kind","project","service","env","query","windowSeconds","severity","throttleSeconds")
SELECT 'default-rollout-failing', 'Rollout failing', true, $1, '', '', '', '', 300, 'warn', 3600
WHERE NOT EXISTS (SELECT 1 FROM "AlertRule" WHERE "kind" = $1)`, AlertKindRolloutFailing); err != nil {
		return fmt.Errorf("db: seed rollout_failing rule: %w", err)
	}
	return tx.Commit()
}
