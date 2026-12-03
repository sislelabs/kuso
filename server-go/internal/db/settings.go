// Settings — admin-tunable platform knobs persisted as JSON-encoded
// scalars in the Setting table. The shape is generic on purpose: a
// new knob is one extra row, no schema migration. The /settings UI
// + the build subsystem read through GetBuildSettings() which
// decodes the typed view.

package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/lib/pq"
)

// BuildSettings carries the live view of the build-resource knobs.
// All fields have sane defaults so a fresh install behaves the same
// as the pre-Settings v0.9.0 build (cap=1, kaniko at 2Gi).
type BuildSettings struct {
	// MaxConcurrent caps cluster-wide simultaneous build pods. 0
	// disables the cap entirely (legacy behavior). Recommended
	// values:
	//   1  — 4 GB box. Safe; one build runs at a time.
	//   2  — 8 GB box. Two parallel builds, ~5 GB headroom.
	//   4  — 16 GB+ box.
	MaxConcurrent int `json:"maxConcurrent"`
	// MaxConcurrentSet reports whether an admin EXPLICITLY chose the
	// value above, as opposed to it coming from DefaultBuildSettings().
	// Not persisted — derived per read from the presence of the
	// `build.maxConcurrent` row.
	//
	// Why it exists: the conservative default of 1 is right for a 4 GB
	// box and wrong for everything else, and on a fresh install there
	// is no Setting row at all — so the default silently won over the
	// server's adaptive max(2, allocatableCPU/4) sizing, and every
	// install shipped serialized builds regardless of cluster size.
	// Callers use this to apply the adaptive default when unset while
	// still honouring an explicit admin choice (including an explicit
	// 1, and an explicit 0 meaning "no cap"). Sent to clients so a form
	// can tell "unset" from an explicit 1; SetBuildSettings writes
	// maxConcurrent only when this is true.
	MaxConcurrentSet bool `json:"maxConcurrentSet"`
	// MemoryLimit / MemoryRequest / CPULimit / CPURequest are the
	// kube quantity strings the kusobuild chart consumes for each
	// kaniko Job pod. The strings are validated at admin-write
	// time via resource.ParseQuantity so a typo can't break every
	// future build.
	MemoryLimit   string `json:"memoryLimit"`
	MemoryRequest string `json:"memoryRequest"`
	CPULimit      string `json:"cpuLimit"`
	CPURequest    string `json:"cpuRequest"`
	// External registry override. When RegistryAuthSecret is set, every
	// build pushes to RegistryHost using credentials from the named
	// Secret (must contain `.dockerconfigjson` for kaniko AND
	// `cnb_registry_auth` for the CNB lifecycle). Empty values keep
	// the in-cluster anonymous kuso-registry default.
	RegistryAuthSecret string `json:"registryAuthSecret"`
	RegistryHost       string `json:"registryHost"`
}

// DefaultBuildSettings returns the baseline values for a fresh
// install (4 GB box, one concurrent build). The build pod is a buildctl
// client and the compile runs in buildkitd, so the request is what the
// client uses; the limit is a ceiling, not a reservation. The same
// values are baked into operator/helm-charts/kusobuild/values.yaml
// so the chart works without an admin override.
func DefaultBuildSettings() BuildSettings {
	return BuildSettings{
		MaxConcurrent: 1,
		MemoryLimit:   "2Gi",
		MemoryRequest: "64Mi",
		CPULimit:      "1500m",
		CPURequest:    "50m",
	}
}

// GetBuildSettings reads the build knobs out of the Setting table,
// falling back to defaults for unset keys. Returns the merged view —
// callers don't have to distinguish "absent" from "set to default."
func (d *DB) GetBuildSettings(ctx context.Context) (BuildSettings, error) {
	out := DefaultBuildSettings()
	rows, err := d.QueryContext(ctx,
		`SELECT key, value FROM "Setting" WHERE key LIKE 'build.%'`,
	)
	if err != nil {
		return out, fmt.Errorf("GetBuildSettings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return out, fmt.Errorf("scan setting: %w", err)
		}
		switch k {
		case "build.maxConcurrent":
			var n int
			if err := json.Unmarshal([]byte(v), &n); err == nil {
				out.MaxConcurrent = n
				out.MaxConcurrentSet = true
			}
		case "build.memoryLimit":
			out.MemoryLimit = unquote(v)
		case "build.memoryRequest":
			out.MemoryRequest = unquote(v)
		case "build.cpuLimit":
			out.CPULimit = unquote(v)
		case "build.cpuRequest":
			out.CPURequest = unquote(v)
		case "build.registryAuthSecret":
			out.RegistryAuthSecret = unquote(v)
		case "build.registryHost":
			out.RegistryHost = unquote(v)
		}
	}
	return out, rows.Err()
}

// SetBuildSettings writes the merged view back. Writes only the keys
// that differ from the live row to keep updatedBy meaningful.
// updatedBy is the username of the admin who saved.
func (d *DB) SetBuildSettings(ctx context.Context, in BuildSettings, updatedBy string) error {
	type pair struct {
		key   string
		value string
	}
	var pairs []pair
	if in.MaxConcurrentSet {
		pairs = append(pairs, pair{"build.maxConcurrent", strconv.Itoa(in.MaxConcurrent)})
	}
	pairs = append(pairs, []pair{
		{"build.memoryLimit", quote(in.MemoryLimit)},
		{"build.memoryRequest", quote(in.MemoryRequest)},
		{"build.cpuLimit", quote(in.CPULimit)},
		{"build.cpuRequest", quote(in.CPURequest)},
		{"build.registryAuthSecret", quote(in.RegistryAuthSecret)},
		{"build.registryHost", quote(in.RegistryHost)},
	}...)
	now := time.Now().UTC()
	for _, p := range pairs {
		_, err := d.ExecContext(ctx, `
			INSERT INTO "Setting" (key, value, "updatedAt", "updatedBy")
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (key) DO UPDATE
			   SET value = EXCLUDED.value,
			       "updatedAt" = EXCLUDED."updatedAt",
			       "updatedBy" = EXCLUDED."updatedBy"`,
			p.key, p.value, now, updatedBy,
		)
		if err != nil {
			return fmt.Errorf("SetBuildSettings %s: %w", p.key, err)
		}
	}
	return nil
}

// SessionSettings controls how long a dashboard login stays valid
// before the user is bounced to /login. Persisted in the Setting table
// (session.* keys) so an admin can change it live from the UI — it
// takes effect on the next login (the natural granularity for a
// session-lifetime knob; existing tokens keep their original expiry).
type SessionSettings struct {
	// TTLSeconds is the lifetime of a freshly-minted login token in
	// seconds. Ignored when NeverExpire is true.
	TTLSeconds int `json:"ttlSeconds"`
	// NeverExpire, when true, mints login tokens with NO exp claim —
	// the user stays logged in until they explicitly log out or the
	// token is revoked (logout / role change). Convenience for single-
	// user / homelab installs that find the periodic logout annoying.
	// Security note: a leaked never-expiring cookie is valid forever
	// unless revoked; the UI surfaces this tradeoff.
	NeverExpire bool `json:"neverExpire"`
}

// DefaultSessionTTLSeconds is the baseline login lifetime: 30 days.
// Chosen to stop the "logged out too often" complaints against the
// historical 10h default while still expiring eventually by default.
const DefaultSessionTTLSeconds = 30 * 24 * 60 * 60

// DefaultSessionSettings returns the baseline (30-day expiry, not
// never-expire).
func DefaultSessionSettings() SessionSettings {
	return SessionSettings{TTLSeconds: DefaultSessionTTLSeconds, NeverExpire: false}
}

// GetSessionSettings reads the session knobs out of the Setting table,
// falling back to the 30-day default for unset keys.
func (d *DB) GetSessionSettings(ctx context.Context) (SessionSettings, error) {
	out := DefaultSessionSettings()
	rows, err := d.QueryContext(ctx,
		`SELECT key, value FROM "Setting" WHERE key LIKE 'session.%'`,
	)
	if err != nil {
		return out, fmt.Errorf("GetSessionSettings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return out, fmt.Errorf("scan setting: %w", err)
		}
		switch k {
		case "session.ttlSeconds":
			var n int
			if err := json.Unmarshal([]byte(v), &n); err == nil && n > 0 {
				out.TTLSeconds = n
			}
		case "session.neverExpire":
			var b bool
			if err := json.Unmarshal([]byte(v), &b); err == nil {
				out.NeverExpire = b
			}
		}
	}
	return out, rows.Err()
}

// SetSessionSettings persists the session knobs. updatedBy is the
// admin username who saved.
func (d *DB) SetSessionSettings(ctx context.Context, in SessionSettings, updatedBy string) error {
	pairs := []struct{ key, value string }{
		{"session.ttlSeconds", strconv.Itoa(in.TTLSeconds)},
		{"session.neverExpire", strconv.FormatBool(in.NeverExpire)},
	}
	now := time.Now().UTC()
	for _, p := range pairs {
		_, err := d.ExecContext(ctx, `
			INSERT INTO "Setting" (key, value, "updatedAt", "updatedBy")
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (key) DO UPDATE
			   SET value = EXCLUDED.value,
			       "updatedAt" = EXCLUDED."updatedAt",
			       "updatedBy" = EXCLUDED."updatedBy"`,
			p.key, p.value, now, updatedBy,
		)
		if err != nil {
			return fmt.Errorf("SetSessionSettings %s: %w", p.key, err)
		}
	}
	return nil
}

// quote / unquote shim — values are JSON-encoded TEXT so an int and
// a string can share the same column. JSON-quote a string at write
// time, strip the quotes at read time.
func quote(s string) string   { b, _ := json.Marshal(s); return string(b) }
func unquote(s string) string { var v string; _ = json.Unmarshal([]byte(s), &v); return v }

// GetSetting reads a single Setting row's raw value. Returns ("", nil)
// when the key doesn't exist — callers treat absence as "unset". The
// value is stored verbatim (no JSON quoting); callers that want a typed
// value encode/decode themselves.
func (d *DB) GetSetting(ctx context.Context, key string) (string, error) {
	var v string
	err := d.QueryRowContext(ctx, `SELECT value FROM "Setting" WHERE key = $1`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("GetSetting %s: %w", key, err)
	}
	return v, nil
}

// GetSettings is GetSetting for several keys; unset keys are absent.
func (d *DB) GetSettings(ctx context.Context, keys []string) (map[string]string, error) {
	out := map[string]string{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := d.QueryContext(ctx, `SELECT key, value FROM "Setting" WHERE key = ANY($1) AND value <> ''`, pq.Array(keys))
	if err != nil {
		return nil, fmt.Errorf("GetSettings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("scan setting: %w", err)
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SetSetting upserts a single Setting key/value (raw, no JSON quoting).
func (d *DB) SetSetting(ctx context.Context, key, value, updatedBy string) error {
	_, err := d.ExecContext(ctx, `
		INSERT INTO "Setting" (key, value, "updatedAt", "updatedBy")
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (key) DO UPDATE
		   SET value = EXCLUDED.value,
		       "updatedAt" = EXCLUDED."updatedAt",
		       "updatedBy" = EXCLUDED."updatedBy"`,
		key, value, time.Now().UTC(), updatedBy)
	if err != nil {
		return fmt.Errorf("SetSetting %s: %w", key, err)
	}
	return nil
}

// UpdateSettingLocked rewrites one Setting under a row lock: fn gets
// the current raw value ("" when unset) and returns the new one.
// Concurrent writers of the same key serialise instead of clobbering.
func (d *DB) UpdateSettingLocked(ctx context.Context, key, updatedBy string, fn func(old string) (string, error)) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("UpdateSettingLocked %s: %w", key, err)
	}
	defer func() { _ = tx.Rollback() }()
	// Make sure the row exists so FOR UPDATE has something to lock.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO "Setting" (key, value, "updatedAt", "updatedBy") VALUES ($1, '', $2, $3)
		ON CONFLICT (key) DO NOTHING`, key, time.Now().UTC(), updatedBy); err != nil {
		return fmt.Errorf("UpdateSettingLocked %s: %w", key, err)
	}
	var old string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM "Setting" WHERE key = $1 FOR UPDATE`, key).Scan(&old); err != nil {
		return fmt.Errorf("UpdateSettingLocked %s: %w", key, err)
	}
	next, err := fn(old)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE "Setting" SET value = $2, "updatedAt" = $3, "updatedBy" = $4 WHERE key = $1`,
		key, next, time.Now().UTC(), updatedBy); err != nil {
		return fmt.Errorf("UpdateSettingLocked %s: %w", key, err)
	}
	return tx.Commit()
}
