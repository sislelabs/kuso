package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// BootstrapAdmin ensures an admin role + user exist on first boot.
// Idempotent: if either already exists, the call is a no-op.
//
//   - role "admin" gets a wildcard permission set covering every kuso
//     resource the UI gates on.
//   - user is inserted with the supplied username + email + bcrypt of
//     password, role pointing at "admin", isActive=true, provider=local.
//
// Returns nil on no-op and on success; only DB-layer errors propagate.
func (d *DB) BootstrapAdmin(ctx context.Context, username, email, passwordHash string) error {
	if username == "" || passwordHash == "" {
		return errors.New("db: bootstrap admin: username + passwordHash required")
	}
	if email == "" {
		email = username + "@kuso.local"
	}

	return d.inTx(ctx, "bootstrap admin", func(tx *Tx) error {
		return bootstrapAdmin(ctx, tx, username, email, passwordHash)
	})
}

func bootstrapAdmin(ctx context.Context, tx *Tx, username, email, passwordHash string) error {
	// Two replicas can start on the same empty database.
	if err := adminGateLock(ctx, tx); err != nil {
		return err
	}
	// Skip if any user already exists — only seed on a virgin DB.
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM "User"`).Scan(&n); err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if n > 0 {
		return nil
	}

	now := dbNow()
	// The role outlives its users: with every account deleted it is still
	// here, and keeps the permissions it has.
	var roleID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM "Role" WHERE name = 'admin'`).Scan(&roleID)
	if errors.Is(err, sql.ErrNoRows) {
		roleID, err = insertAdminRole(ctx, tx, now)
	}
	if err != nil {
		return fmt.Errorf("admin role: %w", err)
	}

	userID := mustRandomID()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO "User" (id, username, email, password, "twoFaEnabled", "isActive", "roleId", provider, "createdAt", "updatedAt")
VALUES ($1, $2, $3, $4, false, true, $5, 'local', $6, $7)`,
		userID, username, email, passwordHash, roleID, now, now); err != nil {
		return fmt.Errorf("insert user: %w", err)
	}
	return nil
}

func insertAdminRole(ctx context.Context, tx *Tx, now dbTime) (string, error) {
	roleID := mustRandomID()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO "Role" (id, name, description, "createdAt", "updatedAt")
VALUES ($1, 'admin', 'Full access (auto-seeded on first boot)', $2, $3)`,
		roleID, now, now); err != nil {
		return "", fmt.Errorf("insert role: %w", err)
	}

	// Permissions modelled as one row per (resource, action) pair, linked
	// via _PermissionToRole. Wildcard set covers what the UI guards
	// most often — admins can do everything anyway, but the JWT carries
	// these so the UI panel-gating logic short-circuits cleanly.
	type perm struct {
		Resource string
		Action   string
	}
	wildcard := []perm{
		{"app", "read"}, {"app", "write"},
		{"pipeline", "read"}, {"pipeline", "write"},
		{"user", "read"}, {"user", "write"},
		{"config", "read"}, {"config", "write"},
		{"audit", "read"}, {"audit", "write"},
		{"token", "read"}, {"token", "write"},
		{"security", "read"}, {"security", "write"},
		{"settings", "read"}, {"settings", "write"},
		{"console", "ok"}, {"logs", "ok"}, {"reboot", "ok"},
	}
	for _, p := range wildcard {
		permID := mustRandomID()
		if _, err := tx.ExecContext(ctx, `
INSERT INTO "Permission" (id, resource, action, "createdAt", "updatedAt") VALUES ($1, $2, $3, $4, $5)`,
			permID, p.Resource, p.Action, now, now); err != nil {
			return "", fmt.Errorf("insert permission: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO "_PermissionToRole" ("A", "B") VALUES ($1, $2)`, permID, roleID); err != nil {
			return "", fmt.Errorf("link permission: %w", err)
		}
	}

	return roleID, nil
}

// EnsureAdminGroup makes sure there's always an admin escape hatch
// in the cluster. Called from main on every boot:
//
//   - If no group has instanceRole=admin, create "kuso-admins" with
//     that role.
//   - If the admin group has zero members but a local "admin"-style
//     seed user exists (created by the KUSO_ADMIN_PASSWORD bootstrap
//     flow), attach that user. Without this, a fresh install ends
//     up with an admin account that isn't in the admin group and
//     can't administer anything.
//
// Idempotent. Safe to call on every boot.
func (d *DB) EnsureAdminGroup(ctx context.Context, seedUsername string) error {
	// 1. Find or create the admin group.
	var groupID string
	row := d.QueryRowContext(ctx,
		`SELECT id FROM "UserGroup" WHERE "instanceRole" = 'admin' LIMIT 1`)
	err := row.Scan(&groupID)
	if err == sql.ErrNoRows {
		groupID = "grp-bootstrap-admins"
		now := dbNow()
		if _, err := d.ExecContext(ctx, `
INSERT INTO "UserGroup" (id, name, description, "instanceRole", "projectMemberships", "createdAt", "updatedAt")
VALUES ($1, 'kuso-admins', 'instance administrators (auto-created)', 'admin', '[]', $2, $3) ON CONFLICT DO NOTHING`,
			groupID, now, now); err != nil {
			return fmt.Errorf("db: ensure admin group: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("db: scan admin group: %w", err)
	}

	// 2. If the group is empty AND a seed user exists, attach them.
	var memberCount int
	if err := d.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM "_UserToUserGroup" WHERE "B" = $1`, groupID).Scan(&memberCount); err != nil {
		return fmt.Errorf("db: count admin group members: %w", err)
	}
	if memberCount == 0 && seedUsername != "" {
		var seedID string
		err := d.QueryRowContext(ctx,
			`SELECT id FROM "User" WHERE username = $1`, seedUsername).Scan(&seedID)
		if err == nil {
			if _, err := d.ExecContext(ctx,
				`INSERT INTO "_UserToUserGroup" ("A", "B") VALUES ($1, $2) ON CONFLICT DO NOTHING`,
				seedID, groupID); err != nil {
				return fmt.Errorf("db: attach seed admin: %w", err)
			}
		}
		// If no seed user — fine. The first OAuth login will land
		// in this group via the disaster-recovery promotion in the
		// auth handler.
	}
	return d.consumeOAuthBootstrapIfRealAdmin(ctx)
}

// oauthBootstrapConsumedKey is the Setting row that closes OAuth
// bootstrap promotion for good. Its presence is all that matters.
const oauthBootstrapConsumedKey = "auth.oauthBootstrapConsumed"

type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// countRealAdmins counts instance admins other than the password-seeded
// local 'admin' account. BOTH admin sources count: membership of an
// admin group, and User.instanceRole set directly via
// PUT /api/users/{userId}/instance-role (ListUserTenancy ranks the two
// identically).
func countRealAdmins(ctx context.Context, q rowQueryer) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, `
SELECT
  (SELECT COUNT(*) FROM "_UserToUserGroup" m
     JOIN "UserGroup" g ON g.id = m."B"
     JOIN "User" u ON u.id = m."A"
    WHERE g."instanceRole" = 'admin'
      AND NOT (u.provider = 'local' AND u.username = 'admin'))
+ (SELECT COUNT(*) FROM "User" u
    WHERE u."instanceRole" = 'admin'
      AND NOT (u.provider = 'local' AND u.username = 'admin'))`).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count admins: %w", err)
	}
	return n, nil
}

func oauthBootstrapConsumed(ctx context.Context, q rowQueryer) (bool, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM "Setting" WHERE key = $1`, oauthBootstrapConsumedKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("db: oauth bootstrap marker: %w", err)
	}
	return true, nil
}

func markOAuthBootstrapConsumed(ctx context.Context, q rowQueryer, reason string) error {
	if _, err := q.ExecContext(ctx, `
INSERT INTO "Setting" (key, value, "updatedAt", "updatedBy")
VALUES ($1, $2, $3, $4)
ON CONFLICT (key) DO NOTHING`,
		oauthBootstrapConsumedKey, reason, time.Now().UTC(), "oauth-bootstrap"); err != nil {
		return fmt.Errorf("db: mark oauth bootstrap consumed: %w", err)
	}
	return nil
}

// consumeOAuthBootstrapIfRealAdmin closes OAuth bootstrap promotion on
// an instance that already has a real admin, so installs that predate
// the marker (or never took the OAuth path) are closed at boot.
func (d *DB) consumeOAuthBootstrapIfRealAdmin(ctx context.Context) error {
	n, err := countRealAdmins(ctx, d)
	if err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	return markOAuthBootstrapConsumed(ctx, d, "admin-exists")
}

// PromoteUserToAdminIfNoAdmin atomically checks "does the cluster
// have any non-seed admin-group member?" and, if not, attaches
// userID to the admin group. Used by the login flow as a
// disaster-recovery path AND as the first-real-human onboarding:
// the install seeds a local admin account for password recovery,
// but the first person who actually OAuth-logs-in should also be
// admin — they're the operator. Subsequent OAuth users land in
// pending until granted explicitly.
//
// "Non-seed" means: any admin whose provider is NOT 'local', OR
// whose email is set AND not the synthetic seed email
// ($KUSO_ADMIN_EMAIL). Once a real human is admin, this returns
// false and pending-onboarding takes over.
//
// One-shot: the first promotion, or the first time a real admin is seen
// (here, or at boot via EnsureAdminGroup), persists a Setting marker and
// promotion never happens again. Counting admins alone let the gate
// re-arm once every real admin was demoted or deleted, handing instance
// admin to whoever signed in next.
//
// Returns true when promotion happened, false otherwise.
func (d *DB) PromoteUserToAdminIfNoAdmin(ctx context.Context, userID string) (bool, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("db: promote: begin: %w", err)
	}
	defer tx.Rollback()

	// Serialise concurrent first-boot logins on a transaction-scoped
	// advisory lock. Without it, two parallel OAuth callbacks could
	// both pass the COUNT(*)=0 check and both think they got
	// promoted, leaving an inconsistent membership snapshot. The
	// lock is auto-released on commit/rollback.
	if err := adminGateLock(ctx, tx); err != nil {
		return false, fmt.Errorf("db: promote: %w", err)
	}

	consumed, err := oauthBootstrapConsumed(ctx, tx)
	if err != nil {
		return false, err
	}
	if consumed {
		return false, nil
	}
	n, err := countRealAdmins(ctx, tx)
	if err != nil {
		return false, err
	}
	if n > 0 {
		// A real admin exists: this instance is past bootstrap for good.
		// Persist that so removing every admin later can't re-arm it.
		if err := markOAuthBootstrapConsumed(ctx, tx, "admin-exists"); err != nil {
			return false, err
		}
		if err := tx.Commit(); err != nil {
			return false, fmt.Errorf("db: promote: commit: %w", err)
		}
		return false, nil
	}
	// Find or create the admin group inside the transaction.
	var groupID string
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM "UserGroup" WHERE "instanceRole" = 'admin' LIMIT 1`).Scan(&groupID); err == sql.ErrNoRows {
		groupID = "grp-bootstrap-admins"
		now := dbNow()
		if _, err := tx.ExecContext(ctx, `
INSERT INTO "UserGroup" (id, name, description, "instanceRole", "projectMemberships", "createdAt", "updatedAt")
VALUES ($1, 'kuso-admins', 'instance administrators (auto-created on first login)', 'admin', '[]', $2, $3)`,
			groupID, now, now); err != nil {
			return false, fmt.Errorf("db: promote: create group: %w", err)
		}
	} else if err != nil {
		return false, fmt.Errorf("db: promote: find group: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO "_UserToUserGroup" ("A", "B") VALUES ($1, $2)`,
		userID, groupID); err != nil {
		return false, fmt.Errorf("db: promote: attach: %w", err)
	}
	if err := markOAuthBootstrapConsumed(ctx, tx, "promoted:"+userID); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("db: promote: commit: %w", err)
	}
	return true, nil
}

// PromoteUsernameToAdmin is the env-flag escape hatch (see
// main.go's KUSO_PROMOTE_USER). Resolves the username to a User row
// and attaches it to the admin group, creating the group if it's
// missing. Also removes the user from any pending group so they
// don't get re-routed to /awaiting-access on next login.
//
// No-op when the user already belongs to the admin group.
func (d *DB) PromoteUsernameToAdmin(ctx context.Context, username string) error {
	if username == "" {
		return errors.New("db: promote: username required")
	}
	var userID string
	if err := d.QueryRowContext(ctx,
		`SELECT id FROM "User" WHERE username = $1`, username).Scan(&userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("db: promote: user %q not found", username)
		}
		return fmt.Errorf("db: promote: lookup: %w", err)
	}

	// Resolve / create admin group.
	var adminGroupID string
	if err := d.QueryRowContext(ctx,
		`SELECT id FROM "UserGroup" WHERE "instanceRole" = 'admin' LIMIT 1`).Scan(&adminGroupID); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("db: promote: find admin group: %w", err)
		}
		adminGroupID = "grp-bootstrap-admins"
		now := dbNow()
		if _, err := d.ExecContext(ctx, `
INSERT INTO "UserGroup" (id, name, description, "instanceRole", "projectMemberships", "createdAt", "updatedAt")
VALUES ($1, 'kuso-admins', 'instance administrators (auto-created)', 'admin', '[]', $2, $3) ON CONFLICT DO NOTHING`,
			adminGroupID, now, now); err != nil {
			return fmt.Errorf("db: promote: create admin group: %w", err)
		}
	}
	if _, err := d.ExecContext(ctx,
		`INSERT INTO "_UserToUserGroup" ("A", "B") VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		userID, adminGroupID); err != nil {
		return fmt.Errorf("db: promote: attach to admin: %w", err)
	}
	// Remove from pending — otherwise the user's tenancy resolver
	// still sees a pending row in their union and the perms compute
	// to "admin" anyway, but the awaiting-access redirect logic
	// could confuse them. Belt-and-suspenders: drop the pending row.
	if _, err := d.ExecContext(ctx, `
DELETE FROM "_UserToUserGroup"
WHERE "A" = $1
AND "B" IN (SELECT id FROM "UserGroup" WHERE "instanceRole" = 'pending')`,
		userID); err != nil {
		return fmt.Errorf("db: promote: clear pending: %w", err)
	}
	return d.consumeOAuthBootstrapIfRealAdmin(ctx)
}

// EnsureAdminPassword (re)sets the admin user's password. Idempotent —
// no-op when the bcrypt hash already matches. Used by the boot path so
// the live KUSO_ADMIN_PASSWORD always wins.
//
// when is the timestamp the row was last updated, surfaced for callers
// that want to log it.
func (d *DB) EnsureAdminPassword(ctx context.Context, username, passwordHash string) (when time.Time, err error) {
	now := dbNow()
	res, err := d.ExecContext(ctx, `
UPDATE "User" SET password = $1, "updatedAt" = $2 WHERE username = $3`, passwordHash, now, username)
	if err != nil {
		return time.Time{}, fmt.Errorf("db: ensure admin password: %w", err)
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return time.Time{}, ErrNotFound
	}
	return now.Time, nil
}
