package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

// ErrNotFound is returned when a lookup or a write matches no row.
var ErrNotFound = errors.New("db: not found")

// ErrConflictingProviderLink is a provider link that would replace a
// different identity already on the user.
var ErrConflictingProviderLink = errors.New("db: user linked to a different provider identity")

// User is an account. Password holds the bcrypt hash.
type User struct {
	ID           string
	Username     string
	Email        string
	FirstName    sql.NullString
	LastName     sql.NullString
	Image        sql.NullString
	Password     string
	TwoFaEnabled bool
	TwoFaSecret  sql.NullString
	RoleID       sql.NullString
	IsActive     bool
	Provider     sql.NullString
	ProviderID   sql.NullString
	LastLogin    sql.NullTime
	LastIP       sql.NullString
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// findUser loads the account matching where, which must select at most one.
func (d *DB) findUser(ctx context.Context, by, where string, args ...any) (*User, error) {
	var u User
	var lastLogin, created, updated dbTime
	err := d.QueryRowContext(ctx, `
		SELECT "id", "username", "email", "firstName", "lastName", "image",
			"password", "twoFaEnabled", "twoFaSecret", "roleId", "isActive",
			"provider", "providerId", "lastLogin", "lastIp", "createdAt", "updatedAt"
		FROM "User" WHERE `+where, args...).
		Scan(&u.ID, &u.Username, &u.Email, &u.FirstName, &u.LastName, &u.Image,
			&u.Password, &u.TwoFaEnabled, &u.TwoFaSecret, &u.RoleID, &u.IsActive,
			&u.Provider, &u.ProviderID, &lastLogin, &u.LastIP, &created, &updated)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotFound
	case err != nil:
		return nil, fmt.Errorf("db: find user by %s: %w", by, err)
	}
	u.LastLogin = lastLogin.null()
	u.CreatedAt, u.UpdatedAt = created.Time, updated.Time
	return &u, nil
}

// FindUserByID looks an account up by id.
func (d *DB) FindUserByID(ctx context.Context, id string) (*User, error) {
	return d.findUser(ctx, "id", `"id" = $1`, id)
}

// FindUserByUsername looks an account up by its exact, case-sensitive name.
func (d *DB) FindUserByUsername(ctx context.Context, username string) (*User, error) {
	return d.findUser(ctx, "username", `"username" = $1`, username)
}

// FindUserByEmail looks an account up by its exact email. Sign-up checks it
// first, to answer a taken address with a 409.
func (d *DB) FindUserByEmail(ctx context.Context, email string) (*User, error) {
	return d.findUser(ctx, "email", `"email" = $1`, email)
}

// FindUserByProvider looks an account up by its OAuth identity. OAuth login
// must resolve accounts through this and never by username: a username can
// be renamed and taken over at the provider, the id can't.
func (d *DB) FindUserByProvider(ctx context.Context, provider, providerID string) (*User, error) {
	if provider == "" || providerID == "" {
		return nil, ErrNotFound
	}
	return d.findUser(ctx, "provider", `"provider" = $1 AND "providerId" = $2`, provider, providerID)
}

// FindUserIDByGithubLink returns the user a GitHub account is linked to.
// Accounts older than User.providerId have only this record, and the link
// proves the same GitHub account signed in as that user, so login may
// auto-link on it.
func (d *DB) FindUserIDByGithubLink(ctx context.Context, githubID int64) (string, error) {
	var userID string
	err := d.QueryRowContext(ctx, `SELECT "userId" FROM "GithubUserLink" WHERE "githubId" = $1`, githubID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("db: find user by github link: %w", err)
	}
	return userID, nil
}

// CreateUserInput is a new local account. PasswordHash is already hashed.
type CreateUserInput struct {
	ID           string
	Username     string
	Email        string
	FirstName    string
	LastName     string
	PasswordHash string
	RoleID       string
	IsActive     bool
}

// CreateUser adds an account that signs in with a password.
func (d *DB) CreateUser(ctx context.Context, in CreateUserInput) error {
	if in.ID == "" || in.Username == "" || in.Email == "" || in.PasswordHash == "" {
		return errors.New("db: create user: id, username, email and password hash are required")
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "User" ("id", "username", "email", "firstName", "lastName", "password", "roleId", "isActive", "provider")
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'local')`,
		in.ID, in.Username, in.Email, sqlNullable(in.FirstName), sqlNullable(in.LastName),
		in.PasswordHash, sqlNullable(in.RoleID), in.IsActive); err != nil {
		return fmt.Errorf("db: create user: %w", err)
	}
	return nil
}

// CreateOAuthUserInput is a new account that signs in through a provider.
// PasswordHash is a stub nobody knows the password of (auth.StubPasswordCost).
type CreateOAuthUserInput struct {
	ID           string
	Username     string
	Email        string
	PasswordHash string
	Provider     string
	ProviderID   string
}

// CreateOAuthUser adds an active account with its provider identity set, so
// its next login finds it through FindUserByProvider.
func (d *DB) CreateOAuthUser(ctx context.Context, in CreateOAuthUserInput) error {
	if in.ID == "" || in.Username == "" || in.Email == "" || in.PasswordHash == "" {
		return errors.New("db: create oauth user: id, username, email and password hash are required")
	}
	if in.Provider == "" || in.ProviderID == "" {
		return errors.New("db: create oauth user: provider identity required")
	}
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "User" ("id", "username", "email", "password", "isActive", "provider", "providerId")
		VALUES ($1, $2, $3, $4, true, $5, $6)`,
		in.ID, in.Username, in.Email, in.PasswordHash, in.Provider, in.ProviderID); err != nil {
		return fmt.Errorf("db: create oauth user: %w", err)
	}
	return nil
}

// LinkUserProvider records an OAuth identity on an account. Linking the
// same identity again is fine; a different one is refused with
// ErrConflictingProviderLink. The caller decides whether the link is
// legitimate.
func (d *DB) LinkUserProvider(ctx context.Context, userID, provider, providerID string) error {
	if userID == "" || provider == "" || providerID == "" {
		return errors.New("db: link provider: user and provider identity required")
	}
	err := d.execOne(ctx, "link user provider", `
		UPDATE "User" SET "provider" = $2, "providerId" = $3, "updatedAt" = $4
		WHERE "id" = $1 AND ("providerId" IS NULL OR ("provider", "providerId") = ($2, $3))`,
		userID, provider, providerID, dbNow())
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	if _, err := d.FindUserByID(ctx, userID); err != nil {
		return err
	}
	return fmt.Errorf("%w: user %s", ErrConflictingProviderLink, userID)
}

// UpdateUserInput changes the fields that are set. An empty string clears
// the field.
type UpdateUserInput struct {
	FirstName *string
	LastName  *string
	Email     *string
	RoleID    *string
	IsActive  *bool
	Image     *string
}

// UpdateUser applies a partial change to an account. A new role and a
// deactivation end its sessions.
func (d *DB) UpdateUser(ctx context.Context, id string, in UpdateUserInput) error {
	args := []any{id, dbNow()}
	set := []string{`"updatedAt" = $2`}
	assign := func(column string, value any) {
		args = append(args, value)
		set = append(set, fmt.Sprintf("%s = $%d", pq.QuoteIdentifier(column), len(args)))
	}
	for column, v := range map[string]*string{
		"firstName": in.FirstName, "lastName": in.LastName, "roleId": in.RoleID, "image": in.Image,
	} {
		if v != nil {
			assign(column, sqlNullable(*v))
		}
	}
	if in.Email != nil {
		assign("email", *in.Email)
	}
	if in.IsActive != nil {
		assign("isActive", *in.IsActive)
	}
	query := `UPDATE "User" SET ` + strings.Join(set, ", ") + ` WHERE "id" = $1`
	reason := ""
	switch {
	case in.IsActive != nil && !*in.IsActive:
		reason = "user.deactivate"
	case in.RoleID != nil:
		reason = "user.role.change"
	default:
		return d.execOne(ctx, "update user", query, args...)
	}
	if err := d.keepingAnAdmin(ctx, "update user", func(tx *Tx) error {
		if err := oneRow(tx.ExecContext(ctx, query, args...)); err != nil {
			return err
		}
		return endUserSessions(ctx, tx, id, reason)
	}); err != nil {
		return err
	}
	d.EvictUserTenancy(id)
	return nil
}

// UpdateUserPassword stores a new password hash and ends the account's
// sessions, so a stolen one doesn't outlive the old password.
func (d *DB) UpdateUserPassword(ctx context.Context, id, hash string) error {
	return d.inTx(ctx, "update password", func(tx *Tx) error {
		if err := oneRow(tx.ExecContext(ctx,
			`UPDATE "User" SET "password" = $2, "updatedAt" = $3 WHERE "id" = $1`, id, hash, dbNow())); err != nil {
			return err
		}
		return endUserSessions(ctx, tx, id, "user.password.change")
	})
}

// DeleteUser removes an account with its tokens, group memberships and
// GitHub link. Its audit entries stay, and so does the watermark (it has no
// foreign key), which keeps leftover sessions dead.
func (d *DB) DeleteUser(ctx context.Context, id string) error {
	if err := d.keepingAnAdmin(ctx, "delete user", func(tx *Tx) error {
		// The tokens' foreign key restricts deleting their owner.
		for _, q := range []string{
			`DELETE FROM "Token" WHERE "userId" = $1`,
			`DELETE FROM "GithubUserLink" WHERE "userId" = $1`,
			`DELETE FROM "_UserToUserGroup" WHERE "A" = $1`,
		} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return err
			}
		}
		if err := oneRow(tx.ExecContext(ctx, `DELETE FROM "User" WHERE "id" = $1`, id)); err != nil {
			return err
		}
		return endUserSessions(ctx, tx, id, "user.delete")
	}); err != nil {
		return err
	}
	d.EvictUserTenancy(id)
	return nil
}

// UpdateUserLogin records a login. The session already exists by then, so
// callers log a failure and carry on.
func (d *DB) UpdateUserLogin(ctx context.Context, userID, ip string, when time.Time) error {
	if _, err := d.ExecContext(ctx,
		`UPDATE "User" SET "lastLogin" = $2, "updatedAt" = $2, "lastIp" = $3 WHERE "id" = $1`,
		userID, when, ip); err != nil {
		return fmt.Errorf("db: record login: %w", err)
	}
	return nil
}

// TouchUserLastSeen moves lastLogin forward for a request on an existing
// session or token, which never pass a login handler. A late write can't
// move it back.
func (d *DB) TouchUserLastSeen(ctx context.Context, userID string, when time.Time) error {
	if _, err := d.ExecContext(ctx, `
		UPDATE "User" SET "lastLogin" = $2
		WHERE "id" = $1 AND COALESCE("lastLogin" < $2, true)`, userID, when); err != nil {
		return fmt.Errorf("db: touch user last seen: %w", err)
	}
	return nil
}

// UserPermissions returns the "<resource>:<action>" pairs of the user's
// role. Reserved instance permissions are left out even when stored (roles
// from before they were reserved, the bootstrap admin role): only
// auth.Compute grants those.
func (d *DB) UserPermissions(ctx context.Context, userID string) ([]string, error) {
	var roleID sql.NullString
	err := d.QueryRowContext(ctx, `SELECT "roleId" FROM "User" WHERE "id" = $1`, userID).Scan(&roleID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("db: user permissions: %w", err)
	}
	if !roleID.Valid {
		return nil, nil
	}
	stored, err := d.RolePermissions(ctx, roleID.String)
	if err != nil {
		return nil, err
	}
	var perms []string
	for _, p := range stored {
		if _, reserved := reservedInstancePerms[p]; !reserved {
			perms = append(perms, p)
		}
	}
	return perms, nil
}

// UserRoleName returns the name of the user's role, "" without one.
func (d *DB) UserRoleName(ctx context.Context, userID string) (string, error) {
	var name string
	err := d.QueryRowContext(ctx, `
		SELECT COALESCE((SELECT "name" FROM "Role" WHERE "id" = u."roleId"), '')
		FROM "User" u WHERE u."id" = $1`, userID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("db: user role name: %w", err)
	}
	return name, nil
}

// UserGroupNames returns the names of the user's groups, sorted.
func (d *DB) UserGroupNames(ctx context.Context, userID string) ([]string, error) {
	var names []string
	if err := d.QueryRowContext(ctx, `
		SELECT array_agg("name" ORDER BY "name") FROM "UserGroup"
		WHERE "id" IN (SELECT "B" FROM "_UserToUserGroup" WHERE "A" = $1)`, userID).
		Scan(pq.Array(&names)); err != nil {
		return nil, fmt.Errorf("db: user group names: %w", err)
	}
	return names, nil
}

// UserDisplay is what any signed-in user may see of another: the name
// and avatar, never the email.
type UserDisplay struct {
	Username string
	Image    string
}

// UserDisplayNames looks up the users named by refs, which hold ids or,
// for rows some writers record that way, usernames. Unknown refs are left
// out of the map.
func (d *DB) UserDisplayNames(ctx context.Context, refs []string) (map[string]UserDisplay, error) {
	out := map[string]UserDisplay{}
	if len(refs) == 0 {
		return out, nil
	}
	rows, err := d.QueryContext(ctx,
		`SELECT id, username, COALESCE(image, '') FROM "User" WHERE id = ANY($1) OR username = ANY($1)`, pq.Array(refs))
	if err != nil {
		return nil, fmt.Errorf("db: user display names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var u UserDisplay
		if err := rows.Scan(&id, &u.Username, &u.Image); err != nil {
			return nil, fmt.Errorf("db: user display names: %w", err)
		}
		out[id] = u
		if _, taken := out[u.Username]; !taken {
			out[u.Username] = u
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: user display names: %w", err)
	}
	return out, nil
}
