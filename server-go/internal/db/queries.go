package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// ListUsers returns every user as a slim profile shape suitable for the
// admin user-picker UI. Password is not selected.
type UserSummary struct {
	ID        string
	Username  string
	Email     string
	FirstName sql.NullString
	LastName  sql.NullString
	IsActive  bool
	RoleName  sql.NullString
	// InstanceRole is the v2 direct instance role (admin/editor/viewer),
	// NULL/"" when the user inherits from their groups. Distinct from
	// RoleName (the legacy Role join) — the admin UI edits this.
	InstanceRole sql.NullString
	Provider     sql.NullString
	LastLogin    sql.NullTime
	CreatedAt    time.Time
	// Groups is the names of the user's groups, sorted.
	Groups []string
	// Projects are the ones granted to the user or one of their groups.
	// AllProjects: an instance admin, directly or through a group.
	Projects    []string
	AllProjects bool
}

// ListUsers returns the slim admin-list shape.
func (d *DB) ListUsers(ctx context.Context) ([]UserSummary, error) {
	rows, err := d.QueryContext(ctx, `
SELECT u.id, u.username, u.email, u."firstName", u."lastName", u."isActive", r.name, u."instanceRole",
       u.provider, u."lastLogin", u."createdAt",
       COALESCE((SELECT array_agg(g.name ORDER BY g.name)
                   FROM "_UserToUserGroup" m JOIN "UserGroup" g ON g.id = m."B"
                  WHERE m."A" = u.id), '{}'),
       COALESCE((SELECT array_agg(DISTINCT pg.project ORDER BY pg.project)
                   FROM "ProjectGrant" pg
                  WHERE pg."userId" = u.id
                     OR pg."groupId" IN (SELECT m."B" FROM "_UserToUserGroup" m WHERE m."A" = u.id)), '{}'),
       u."instanceRole" = 'admin' IS TRUE OR EXISTS (
           SELECT 1 FROM "_UserToUserGroup" m JOIN "UserGroup" g ON g.id = m."B"
            WHERE m."A" = u.id AND g."instanceRole" = 'admin')
FROM "User" u LEFT JOIN "Role" r ON r.id = u."roleId"
ORDER BY u.username`)
	if err != nil {
		return nil, fmt.Errorf("db: list users: %w", err)
	}
	defer rows.Close()
	var out []UserSummary
	for rows.Next() {
		var u UserSummary
		var lastLogin nullPrismaTime
		var createdAt prismaTime
		if err := rows.Scan(&u.ID, &u.Username, &u.Email, &u.FirstName, &u.LastName, &u.IsActive, &u.RoleName, &u.InstanceRole,
			&u.Provider, &lastLogin, &createdAt, pq.Array(&u.Groups), pq.Array(&u.Projects), &u.AllProjects); err != nil {
			return nil, fmt.Errorf("db: scan user: %w", err)
		}
		u.LastLogin = sql.NullTime{Time: lastLogin.Time, Valid: lastLogin.Valid}
		u.CreatedAt = createdAt.Time
		out = append(out, u)
	}
	return out, rows.Err()
}

// CountUsers returns the total user count. Used by the dashboard.
func (d *DB) CountUsers(ctx context.Context) (int, error) {
	var n int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM "User"`).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count users: %w", err)
	}
	return n, nil
}

// Role is the list shape for /api/roles.
type Role struct {
	ID          string
	Name        string
	Description sql.NullString
}

// ListRoles returns all roles ordered by name.
func (d *DB) ListRoles(ctx context.Context) ([]Role, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, name, description FROM "Role" ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("db: list roles: %w", err)
	}
	defer rows.Close()
	var out []Role
	for rows.Next() {
		var r Role
		if err := rows.Scan(&r.ID, &r.Name, &r.Description); err != nil {
			return nil, fmt.Errorf("db: scan role: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Group is the list shape for /api/groups.
type Group struct {
	ID          string
	Name        string
	Description sql.NullString
}

// ListGroups returns all groups ordered by name.
func (d *DB) ListGroups(ctx context.Context) ([]Group, error) {
	rows, err := d.QueryContext(ctx, `SELECT id, name, description FROM "UserGroup" ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("db: list groups: %w", err)
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.Name, &g.Description); err != nil {
			return nil, fmt.Errorf("db: scan group: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// AuditEntry is one row from /api/audit (newest-first list).
type AuditEntry struct {
	ID        int
	Timestamp string // RFC3339 — converted from Prisma int64 millis at scan time
	Severity  string
	Action    string
	Namespace string
	Phase     string
	App       string
	Pipeline  string
	Resource  string
	Message   string
	User      string
}

// ListAudit returns the newest `limit` audit entries.
func (d *DB) ListAudit(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	// `user` is a reserved word in Postgres — unquoted, it resolves
	// to the current_user() function and every audit row's user
	// column comes back as the DB role. The pre-Postgres SQLite
	// path tolerated the bare identifier; lib/pq does not.
	// Quoted ("user") references the column.
	rows, err := d.QueryContext(ctx, `
SELECT id, timestamp, severity, action, namespace, phase, app, pipeline, resource, message, "user"
FROM "Audit" ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("db: list audit: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var a AuditEntry
		var ts prismaTime
		if err := rows.Scan(&a.ID, &ts, &a.Severity, &a.Action, &a.Namespace, &a.Phase, &a.App, &a.Pipeline, &a.Resource, &a.Message, &a.User); err != nil {
			return nil, fmt.Errorf("db: scan audit: %w", err)
		}
		if !ts.Time.IsZero() {
			a.Timestamp = ts.Time.UTC().Format(time.RFC3339)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
