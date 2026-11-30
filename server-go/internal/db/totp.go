package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrTOTPEnabled is returned by SetPendingTOTP for an account that already
// has a confirmed second factor.
var ErrTOTPEnabled = errors.New("db: two-factor is already enabled")

// UserTOTP is an account's second factor.
type UserTOTP struct {
	Secret        string
	Confirmed     bool
	LastStep      int64
	RecoveryCodes int // unused
}

// GetUserTOTP returns the account's second factor, pending or confirmed,
// or ErrNotFound.
func (d *DB) GetUserTOTP(ctx context.Context, userID string) (*UserTOTP, error) {
	var t UserTOTP
	err := d.QueryRowContext(ctx, `
SELECT secret, "confirmedAt" IS NOT NULL, "lastStep",
       (SELECT count(*) FROM "UserRecoveryCode" c WHERE c."userId" = t."userId")
FROM "UserTOTP" t WHERE "userId" = $1`, userID).Scan(&t.Secret, &t.Confirmed, &t.LastStep, &t.RecoveryCodes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("db: get totp: %w", err)
	}
	return &t, nil
}

// SetPendingTOTP starts (or restarts) an enrolment.
func (d *DB) SetPendingTOTP(ctx context.Context, userID, secret string) error {
	res, err := d.ExecContext(ctx, `
INSERT INTO "UserTOTP" ("userId", secret) VALUES ($1, $2)
ON CONFLICT ("userId") DO UPDATE SET secret = EXCLUDED.secret, "createdAt" = now()
WHERE "UserTOTP"."confirmedAt" IS NULL`, userID, secret)
	if err != nil {
		return fmt.Errorf("db: set pending totp: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTOTPEnabled
	}
	return nil
}

// ConfirmTOTP turns the pending enrolment of secret on and stores its
// recovery code hashes. ErrNotFound when that enrolment is gone.
func (d *DB) ConfirmTOTP(ctx context.Context, userID, secret string, step int64, codeHashes []string) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: confirm totp: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
UPDATE "UserTOTP" SET "confirmedAt" = now(), "lastStep" = $3
WHERE "userId" = $1 AND secret = $2 AND "confirmedAt" IS NULL`, userID, secret, step)
	if err != nil {
		return fmt.Errorf("db: confirm totp: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := replaceRecoveryCodes(ctx, tx, userID, codeHashes); err != nil {
		return err
	}
	return tx.Commit()
}

// UseTOTPStep records that a code for step was used. False means another
// request already used it (or a later one).
func (d *DB) UseTOTPStep(ctx context.Context, userID string, step int64) (bool, error) {
	res, err := d.ExecContext(ctx, `
UPDATE "UserTOTP" SET "lastStep" = $2
WHERE "userId" = $1 AND "confirmedAt" IS NOT NULL AND "lastStep" < $2`, userID, step)
	if err != nil {
		return false, fmt.Errorf("db: use totp step: %w", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// UseRecoveryCode spends one recovery code. False means there is no such
// unused code.
func (d *DB) UseRecoveryCode(ctx context.Context, userID, codeHash string) (bool, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM "UserRecoveryCode" WHERE "userId" = $1 AND "codeHash" = $2`, userID, codeHash)
	if err != nil {
		return false, fmt.Errorf("db: use recovery code: %w", err)
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ReplaceRecoveryCodes drops the account's recovery codes for new ones.
func (d *DB) ReplaceRecoveryCodes(ctx context.Context, userID string, codeHashes []string) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: replace recovery codes: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := replaceRecoveryCodes(ctx, tx, userID, codeHashes); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceRecoveryCodes(ctx context.Context, tx *Tx, userID string, codeHashes []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM "UserRecoveryCode" WHERE "userId" = $1`, userID); err != nil {
		return fmt.Errorf("db: replace recovery codes: %w", err)
	}
	for _, h := range codeHashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO "UserRecoveryCode" ("userId", "codeHash") VALUES ($1, $2)`, userID, h); err != nil {
			return fmt.Errorf("db: replace recovery codes: %w", err)
		}
	}
	return nil
}

// DeleteUserTOTP removes the account's second factor and recovery codes.
// ErrNotFound when it had none.
func (d *DB) DeleteUserTOTP(ctx context.Context, userID string) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: delete totp: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM "UserRecoveryCode" WHERE "userId" = $1`, userID); err != nil {
		return fmt.Errorf("db: delete totp: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM "UserTOTP" WHERE "userId" = $1`, userID)
	if err != nil {
		return fmt.Errorf("db: delete totp: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}
