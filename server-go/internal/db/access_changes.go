package db

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrLastAdmin refuses a change after which nobody could administer the
// instance any more.
var ErrLastAdmin = errors.New("db: this would leave the instance without an active admin")

// adminGateLock serialises first-admin creation and the changes that can
// remove an admin, so two of them can't each see the other's admin.
func adminGateLock(ctx context.Context, tx *Tx) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, 0x4B55_5330, 0x41444D31); err != nil {
		return fmt.Errorf("admin lock: %w", err)
	}
	return nil
}

// keepingAnAdmin is inTx for a change that can take instance admin away:
// it rolls back with ErrLastAdmin when the change removes the last active one.
func (d *DB) keepingAnAdmin(ctx context.Context, op string, change func(*Tx) error) error {
	return d.inTx(ctx, op, func(tx *Tx) error {
		if err := adminGateLock(ctx, tx); err != nil {
			return err
		}
		before, err := hasActiveAdmin(ctx, tx)
		if err != nil {
			return err
		}
		if err := change(tx); err != nil {
			return err
		}
		after, err := hasActiveAdmin(ctx, tx)
		if err != nil {
			return err
		}
		if before && !after {
			return ErrLastAdmin
		}
		return nil
	})
}

func hasActiveAdmin(ctx context.Context, tx *Tx) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM "User" u
  WHERE u."isActive" AND (u."instanceRole" = 'admin' OR EXISTS (
    SELECT 1 FROM "_UserToUserGroup" m JOIN "UserGroup" g ON g."id" = m."B"
    WHERE m."A" = u."id" AND g."instanceRole" = 'admin')))`).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("look for an admin: %w", err)
	}
	return ok, nil
}

// endUserSessions moves the user's watermark to now: the auth middleware
// refuses every token issued before it. It runs in the transaction of the
// change it belongs to, so access is never taken away with the old sessions
// left working. The caller evicts the tenancy cache after the commit.
func endUserSessions(ctx context.Context, tx *Tx, userID, reason string) error {
	return endSessions(ctx, tx, reason, `SELECT $3::text`, userID)
}

// endRoleSessions does it for everyone holding a custom role.
func endRoleSessions(ctx context.Context, tx *Tx, roleID, reason string) error {
	return endSessions(ctx, tx, reason, `SELECT u."id" FROM "User" u WHERE u."roleId" = $3`, roleID)
}

// endGroupSessions does it for a group's members but exceptUserID, so that
// an admin changing a group they are in stays logged in.
func endGroupSessions(ctx context.Context, tx *Tx, groupID, reason, exceptUserID string) error {
	return endSessions(ctx, tx, reason, `
SELECT m."A" FROM "_UserToUserGroup" m WHERE m."B" = $3 AND m."A" <> $4`, groupID, exceptUserID)
}

func endSessions(ctx context.Context, tx *Tx, reason, users string, args ...any) error {
	// Rows are locked in one order, so two bulk changes can't deadlock.
	_, err := tx.ExecContext(ctx, `
INSERT INTO "UserTokenInvalidation" ("userId", "invalidatedBefore", "reason", "updatedAt")
SELECT s.id, $1::timestamptz, $2, $1::timestamptz FROM (`+users+`) AS s(id) ORDER BY s.id
ON CONFLICT ("userId") DO UPDATE SET
  "invalidatedBefore" = excluded."invalidatedBefore",
  "reason" = excluded."reason",
  "updatedAt" = excluded."updatedAt"`, append([]any{time.Now().UTC(), reason}, args...)...)
	if err != nil {
		return fmt.Errorf("end sessions: %w", err)
	}
	return nil
}
