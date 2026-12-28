package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Role system v2 storage: the ProjectGrant table + direct User instance
// role, plus the resolution that flattens them into a GroupTenancy.
//
// A principal's EFFECTIVE access is the union of:
//   - their direct User.instanceRole (new) and every group's instanceRole
//     → highest-wins instance role
//   - every ProjectGrant addressing them directly OR via a group they're
//     in → per-project effective role = override, else inherited instance
//     role, else viewer (an explicit grant always confers ≥ read)
//
// ProjectRoleFor/ProjectsAccessible in the auth package consume the
// flattened GroupTenancy.ProjectMemberships this layer produces.

const roleV2MigrationKey = "migration.roleSystemV2"

// migrateRoleSystemV2 runs the one-shot wipe-and-re-grant migration: on
// first boot after the v2 schema lands, every non-admin group loses its
// instance role + legacy project memberships, and no ProjectGrant rows
// are created. Admins (the bootstrap admin group + its members) keep
// full access. Marker-guarded via the Setting table so it runs once.
//
// Idempotent: a no-op on every boot after the first.
func (d *DB) migrateRoleSystemV2(ctx context.Context) error {
	var done string
	err := d.QueryRowContext(ctx,
		`SELECT value FROM "Setting" WHERE key = $1`, roleV2MigrationKey).Scan(&done)
	if err == nil {
		return nil // already migrated
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("db: role-v2 migration check: %w", err)
	}

	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: role-v2 begin: %w", err)
	}
	rollback := true
	defer func() {
		if rollback {
			_ = tx.Rollback()
		}
	}()

	// Wipe-and-re-grant: every group that is NOT instanceRole='admin'
	// loses its role + legacy memberships. Admins survive untouched.
	// (User.instanceRole starts NULL for everyone; admins get access via
	// their admin group, so no per-user stamping is needed.)
	if _, err := tx.ExecContext(ctx, `
		UPDATE "UserGroup"
		   SET "instanceRole" = '', "projectMemberships" = '[]'
		 WHERE "instanceRole" IS DISTINCT FROM 'admin'`); err != nil {
		return fmt.Errorf("db: role-v2 wipe groups: %w", err)
	}

	// Mark done so this never re-wipes a re-granted instance.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO "Setting" (key, value, "updatedAt", "updatedBy")
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (key) DO NOTHING`,
		roleV2MigrationKey, "true", time.Now().UTC(), "role-system-v2"); err != nil {
		return fmt.Errorf("db: role-v2 mark: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: role-v2 commit: %w", err)
	}
	rollback = false
	d.EvictAllTenancy()
	return nil
}

// --- ProjectGrant CRUD -------------------------------------------------

// GranteeKind distinguishes the two grantee shapes a ProjectGrant holds.
type GranteeKind string

const (
	GranteeUser  GranteeKind = "user"
	GranteeGroup GranteeKind = "group"
)

// ProjectGrant is one access-list entry on a project. Exactly one of
// UserID / GroupID is set. RoleOverride is "" when the grant inherits
// the grantee's instance role.
type ProjectGrant struct {
	ID           string      `json:"id"`
	Project      string      `json:"project"`
	Kind         GranteeKind `json:"kind"`
	UserID       string      `json:"userId,omitempty"`
	GroupID      string      `json:"groupId,omitempty"`
	RoleOverride ProjectRole `json:"roleOverride"`
	// Environments the grant is limited to; empty is every environment.
	Environments []string  `json:"environments"`
	CreatedAt    time.Time `json:"createdAt"`
}

// limitedRolePrefix marks the stored role of an env-limited grant.
const limitedRolePrefix = "limited:"

func encodeGrantLimit(role ProjectRole, envs []string) (stored string, column sql.NullString) {
	if len(envs) == 0 {
		return string(role), sql.NullString{}
	}
	return limitedRolePrefix + string(role), sql.NullString{Valid: true, String: strings.Join(envs, ",")}
}

// decodeGrantLimit reads a grant's stored role and environments column.
// Either marker alone makes it limited: an older replica re-granting a role
// rewrites only the first.
func decodeGrantLimit(stored, column string) (role ProjectRole, envs []string, limited bool) {
	r, limited := strings.CutPrefix(stored, limitedRolePrefix)
	if column != "" {
		envs, limited = strings.Split(column, ","), true
	}
	return ProjectRole(r), envs, limited
}

// AddProjectGrant upserts a grant of every environment for (project,
// grantee). Re-granting the same grantee updates the override. Pass userID
// OR groupID (not both).
func (d *DB) AddProjectGrant(ctx context.Context, project, userID, groupID string, override ProjectRole) (string, error) {
	return d.SetProjectGrant(ctx, project, userID, groupID, override, &[]string{})
}

// SetProjectGrant is AddProjectGrant with an environment limit: nil keeps
// the one a grant already has, empty lifts it.
func (d *DB) SetProjectGrant(ctx context.Context, project, userID, groupID string, override ProjectRole, environments *[]string) (string, error) {
	if project == "" {
		return "", errors.New("db: project required")
	}
	if (userID == "") == (groupID == "") {
		return "", errors.New("db: exactly one of userID / groupID required")
	}
	id := mustRandomID()
	var (
		uid = sqlNullable(userID)
		gid = sqlNullable(groupID)
	)
	set := `"roleOverride" = EXCLUDED."roleOverride", environments = EXCLUDED.environments`
	var envs []string
	if environments != nil {
		envs = *environments
	} else {
		set = `"roleOverride" = CASE
			WHEN "ProjectGrant".environments IS NULL AND COALESCE("ProjectGrant"."roleOverride", '') NOT LIKE '` + limitedRolePrefix + `%' THEN EXCLUDED."roleOverride"
			ELSE '` + limitedRolePrefix + `' || COALESCE(EXCLUDED."roleOverride", '') END`
	}
	stored, column := encodeGrantLimit(override, envs)
	// Upsert keyed on the partial unique indexes (project,userId) /
	// (project,groupId). Two statements because the conflict target
	// differs by grantee kind.
	var conflict string
	if userID != "" {
		conflict = `("project","userId") WHERE "userId" IS NOT NULL`
	} else {
		conflict = `("project","groupId") WHERE "groupId" IS NOT NULL`
	}
	q := fmt.Sprintf(`
		INSERT INTO "ProjectGrant" (id, project, "userId", "groupId", "roleOverride", environments, "createdAt")
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT %s DO UPDATE SET %s
		RETURNING id`, conflict, set)
	row := d.QueryRowContext(ctx, q, id, project, uid, gid, sqlNullable(stored), column, time.Now().UTC())
	var outID string
	if err := row.Scan(&outID); err != nil {
		return "", fmt.Errorf("db: add project grant: %w", err)
	}
	d.evictGranteeTenancy(ctx, userID, groupID)
	return outID, nil
}

// RemoveProjectGrant deletes a grant by id, scoped to project so a grant
// id from another project can't be deleted through this project's URL
// (which would also skip the handler's grantee delegation checks).
func (d *DB) RemoveProjectGrant(ctx context.Context, project, id string) error {
	// Capture grantee for cache eviction before deleting.
	var uid, gid sql.NullString
	_ = d.QueryRowContext(ctx,
		`SELECT "userId", "groupId" FROM "ProjectGrant" WHERE id = $1 AND project = $2`, id, project).Scan(&uid, &gid)
	res, err := d.ExecContext(ctx, `DELETE FROM "ProjectGrant" WHERE id = $1 AND project = $2`, id, project)
	if err != nil {
		return fmt.Errorf("db: remove project grant: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	d.evictGranteeTenancy(ctx, uid.String, gid.String)
	return nil
}

// RemoveProjectGrantsForProject deletes every grant on a project.
// Called when the project itself is deleted so authorization state
// can't outlive the resource: the create-time self-grant means grant
// rows accumulate by default, and a stale row silently hands
// project-admin (secrets, SQL, shell) to its old holder the moment
// anyone recreates a project under the dead name. Idempotent; returns
// the number of rows removed.
func (d *DB) RemoveProjectGrantsForProject(ctx context.Context, project string) (int64, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM "ProjectGrant" WHERE project = $1`, project)
	if err != nil {
		return 0, fmt.Errorf("db: remove grants for project %s: %w", project, err)
	}
	// Same for an outstanding invite link to it.
	if _, err := d.ExecContext(ctx, `DELETE FROM "InviteProject" WHERE project = $1`, project); err != nil {
		return 0, fmt.Errorf("db: remove invites to project %s: %w", project, err)
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		// Grantees are gone with the rows — no per-grantee eviction
		// possible, so drop the whole tenancy cache on this replica.
		d.EvictAllTenancy()
	}
	return n, nil
}

// ListProjectGrants returns every grant on a project (users + groups).
func (d *DB) ListProjectGrants(ctx context.Context, project string) ([]ProjectGrant, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT id, project, "userId", "groupId", "roleOverride", environments, "createdAt"
		  FROM "ProjectGrant" WHERE project = $1 ORDER BY "createdAt"`, project)
	if err != nil {
		return nil, fmt.Errorf("db: list project grants: %w", err)
	}
	defer rows.Close()
	var out []ProjectGrant
	for rows.Next() {
		var (
			g                  ProjectGrant
			uid, gid, ov, envs sql.NullString
		)
		if err := rows.Scan(&g.ID, &g.Project, &uid, &gid, &ov, &envs, &g.CreatedAt); err != nil {
			return nil, err
		}
		if uid.Valid {
			g.Kind, g.UserID = GranteeUser, uid.String
		} else {
			g.Kind, g.GroupID = GranteeGroup, gid.String
		}
		g.RoleOverride, g.Environments, _ = decodeGrantLimit(ov.String, envs.String)
		if g.Environments == nil {
			g.Environments = []string{}
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// SetUserInstanceRole sets (or clears, with "") a user's direct instance
// role and ends their sessions.
func (d *DB) SetUserInstanceRole(ctx context.Context, userID string, role InstanceRole) error {
	if err := d.keepingAnAdmin(ctx, "set user instance role", func(tx *Tx) error {
		if err := oneRow(tx.ExecContext(ctx,
			`UPDATE "User" SET "instanceRole" = $1, "updatedAt" = $2 WHERE id = $3`,
			sqlNullable(string(role)), dbNow(), userID)); err != nil {
			return err
		}
		return endUserSessions(ctx, tx, userID, "user.instance-role.update")
	}); err != nil {
		return err
	}
	d.EvictUserTenancy(userID)
	return nil
}

// evictGranteeTenancy clears the tenancy cache for whichever grantee a
// grant change touched. A group change affects every member, so we evict
// the whole cache for groups (mirrors SetGroupTenancy).
func (d *DB) evictGranteeTenancy(ctx context.Context, userID, groupID string) {
	if userID != "" {
		d.EvictUserTenancy(userID)
		return
	}
	if groupID != "" {
		d.EvictAllTenancy()
	}
}
