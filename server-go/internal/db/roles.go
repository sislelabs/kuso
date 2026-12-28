package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lib/pq"
)

// Role is a named permission set.
type Role struct {
	ID          string
	Name        string
	Description sql.NullString
}

// PermissionRow is one stored permission of a role.
type PermissionRow struct {
	ID       string
	Resource string
	Action   string
}

// FullRole is a role with its permissions.
type FullRole struct {
	ID          string
	Name        string
	Description string
	Permissions []PermissionRow
}

// PermissionInput is a permission a caller wants on a role.
type PermissionInput struct {
	Resource string `json:"resource"`
	Action   string `json:"action"`
}

// reservedInstancePerms may never come from a custom role. The roles
// handler refuses them (auth.ValidateRolePermissions); this is the backstop
// for any other caller. auth imports db, so its list can't be imported
// here: keep the two in sync.
var reservedInstancePerms = map[string]struct{}{
	"audit:read":     {},
	"billing:read":   {},
	"settings:admin": {},
	"settings:read":  {},
	"system:update":  {},
	"user:write":     {},
}

// ListRoles returns the roles by name, without their permissions.
func (d *DB) ListRoles(ctx context.Context) ([]Role, error) {
	rows, err := d.QueryContext(ctx, `SELECT "id", "name", "description" FROM "Role" ORDER BY "name"`)
	if err != nil {
		return nil, fmt.Errorf("db: list roles: %w", err)
	}
	defer rows.Close()

	var roles []Role
	for rows.Next() {
		var r Role
		if err := rows.Scan(&r.ID, &r.Name, &r.Description); err != nil {
			return nil, fmt.Errorf("db: scan role: %w", err)
		}
		roles = append(roles, r)
	}
	return roles, rows.Err()
}

// ListRolesWithPermissions returns the roles by name, each with its
// permissions sorted by resource, then action.
func (d *DB) ListRolesWithPermissions(ctx context.Context) ([]FullRole, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT r."id", r."name", COALESCE(r."description", ''), p."id", p."resource", p."action"
		FROM "Role" r
		LEFT JOIN ("_PermissionToRole" link JOIN "Permission" p ON p."id" = link."A") ON link."B" = r."id"
		ORDER BY r."name", r."id", p."resource", p."action"`)
	if err != nil {
		return nil, fmt.Errorf("db: list roles with permissions: %w", err)
	}
	defer rows.Close()

	var roles []FullRole
	for rows.Next() {
		var r FullRole
		var id, resource, action sql.NullString
		if err := rows.Scan(&r.ID, &r.Name, &r.Description, &id, &resource, &action); err != nil {
			return nil, fmt.Errorf("db: scan role with permissions: %w", err)
		}
		if n := len(roles); n == 0 || roles[n-1].ID != r.ID {
			roles = append(roles, r)
		}
		if id.Valid {
			last := &roles[len(roles)-1]
			last.Permissions = append(last.Permissions, PermissionRow{ID: id.String, Resource: resource.String, Action: action.String})
		}
	}
	return roles, rows.Err()
}

// RolePermissions returns a role's permissions as "<resource>:<action>".
func (d *DB) RolePermissions(ctx context.Context, roleID string) ([]string, error) {
	perms := []string{}
	if err := d.QueryRowContext(ctx, `
		SELECT COALESCE(array_agg(p."resource" || ':' || p."action" ORDER BY p."resource", p."action"), '{}')
		FROM "Permission" p
		WHERE p."id" IN (SELECT "A" FROM "_PermissionToRole" WHERE "B" = $1)`, roleID).
		Scan(pq.Array(&perms)); err != nil {
		return nil, fmt.Errorf("db: role permissions: %w", err)
	}
	return perms, nil
}

// CreateRole adds a role with its permissions.
func (d *DB) CreateRole(ctx context.Context, id, name, description string, perms []PermissionInput) error {
	if id == "" || name == "" {
		return errors.New("db: role needs an id and a name")
	}
	return d.inTx(ctx, "create role", func(tx *Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO "Role" ("id", "name", "description") VALUES ($1, $2, $3)`,
			id, name, sqlNullable(description)); err != nil {
			return err
		}
		return grantRolePermissions(ctx, tx, id, perms)
	})
}

// UpdateRole overwrites a role's name, description and permissions, and ends
// the sessions of everyone who has it.
func (d *DB) UpdateRole(ctx context.Context, id, name, description string, perms []PermissionInput) error {
	if err := d.inTx(ctx, "update role", func(tx *Tx) error {
		if err := oneRow(tx.ExecContext(ctx,
			`UPDATE "Role" SET "name" = $2, "description" = $3, "updatedAt" = $4 WHERE "id" = $1`,
			id, name, sqlNullable(description), dbNow())); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM "_PermissionToRole" WHERE "B" = $1`, id); err != nil {
			return err
		}
		if err := grantRolePermissions(ctx, tx, id, perms); err != nil {
			return err
		}
		return endRoleSessions(ctx, tx, id, "role.update")
	}); err != nil {
		return err
	}
	d.EvictAllTenancy()
	return nil
}

// DeleteRole removes a role. Its permission links cascade, and users who
// had it are left without a role and with their sessions ended.
func (d *DB) DeleteRole(ctx context.Context, id string) error {
	if err := d.inTx(ctx, "delete role", func(tx *Tx) error {
		if err := endRoleSessions(ctx, tx, id, "role.delete"); err != nil {
			return err
		}
		return oneRow(tx.ExecContext(ctx, `DELETE FROM "Role" WHERE "id" = $1`, id))
	}); err != nil {
		return err
	}
	d.EvictAllTenancy()
	return nil
}

// grantRolePermissions stores perms on the role. Incomplete and reserved
// entries are skipped.
func grantRolePermissions(ctx context.Context, tx *Tx, roleID string, perms []PermissionInput) error {
	var ids, resources, actions []string
	for _, p := range perms {
		_, reserved := reservedInstancePerms[p.Resource+":"+p.Action]
		if p.Resource == "" || p.Action == "" || reserved {
			continue
		}
		ids = append(ids, mustRandomID())
		resources = append(resources, p.Resource)
		actions = append(actions, p.Action)
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO "Permission" ("id", "resource", "action")
		SELECT * FROM unnest($1::text[], $2::text[], $3::text[])`,
		pq.Array(ids), pq.Array(resources), pq.Array(actions)); err != nil {
		return fmt.Errorf("store permissions: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO "_PermissionToRole" ("A", "B") SELECT unnest($1::text[]), $2`,
		pq.Array(ids), roleID); err != nil {
		return fmt.Errorf("link permissions: %w", err)
	}
	return nil
}
