// Token revocation has two layers, both queried by the auth
// middleware on every authenticated request:
//
//   RevokedToken           — kill ONE specific jti (explicit logout,
//                            user clicked "revoke" on a personal
//                            access token). PK on jti, exact-match
//                            probe.
//
//   UserTokenInvalidation  — kill EVERY token currently issued to a
//                            user (role demotion, group removal,
//                            deactivation, password reset). One row
//                            per user; we compare iat to the
//                            watermark — any JWT older than the
//                            watermark is treated as revoked.
//
// Both probes are sub-millisecond on a hot pool. Worth it: without
// either one, leaked tokens or stale-claim tokens stay valid for
// the full 10h TTL.
//
// Retention:
//   RevokedToken — pruned once expiresAt has passed; the signature
//                  layer rejects expired tokens on its own.
//   UserTokenInvalidation — never pruned; a tombstone is cheap, and
//                  removing one would re-validate older tokens for
//                  that user.

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// RevokeToken persists a revocation row for a single jti. Idempotent:
// re-revoking updates expiresAt + reason, and ends a renewed token's
// remaining overlap.
func (d *DB) RevokeToken(ctx context.Context, jti, userID, reason string, expiresAt time.Time) error {
	if jti == "" {
		return fmt.Errorf("db: revoke: empty jti")
	}
	if expiresAt.IsZero() {
		// Never-expiring token (kuso PAT "no expiry") — pick a far-
		// future bound so the prune loop doesn't drop the row.
		expiresAt = time.Now().Add(100 * 365 * 24 * time.Hour)
	}
	_, err := d.ExecContext(ctx, `
INSERT INTO "RevokedToken" ("jti", "userId", "reason", "expiresAt")
VALUES ($1, $2, $3, $4)
ON CONFLICT ("jti") DO UPDATE SET
  "reason" = CASE WHEN "RevokedToken"."reason" LIKE 'renewed:%' THEN "RevokedToken"."reason" ELSE excluded."reason" END,
  "expiresAt" = excluded."expiresAt",
  "revokedAt" = LEAST("RevokedToken"."revokedAt", excluded."revokedAt")`,
		jti, userID, reason, expiresAt.UTC(),
	)
	if err != nil {
		return fmt.Errorf("db: revoke token: %w", err)
	}
	// The sessions this one was renewed from, back to the first login, go
	// with it.
	if _, err := d.ExecContext(ctx, `
WITH RECURSIVE chain("jti") AS (
  SELECT "jti" FROM "RevokedToken" WHERE "reason" = $1
  UNION
  SELECT r."jti" FROM "RevokedToken" r JOIN chain c ON r."reason" = 'renewed:' || c."jti"
)
UPDATE "RevokedToken" SET "revokedAt" = now()
WHERE "jti" IN (SELECT "jti" FROM chain) AND "revokedAt" > now()`, renewedReason(jti)); err != nil {
		return fmt.Errorf("db: revoke renewed-from sessions: %w", err)
	}
	// So do the sessions it was renewed into: a logout racing a renew, or
	// a stolen cookie renewed before the owner logs out, must not outlive
	// it. Their expiry isn't known here, so the rows get the far bound.
	if _, err := d.ExecContext(ctx, `
WITH RECURSIVE fwd("jti") AS (
  SELECT substr("reason", 9) FROM "RevokedToken" WHERE "jti" = $1 AND "reason" LIKE 'renewed:%'
  UNION
  SELECT substr(r."reason", 9) FROM "RevokedToken" r JOIN fwd f ON r."jti" = f."jti" WHERE r."reason" LIKE 'renewed:%'
)
INSERT INTO "RevokedToken" ("jti", "userId", "reason", "expiresAt")
SELECT "jti", $2, $3, $4 FROM fwd
ON CONFLICT ("jti") DO UPDATE SET "revokedAt" = LEAST("RevokedToken"."revokedAt", now())`,
		jti, userID, reason, time.Now().Add(100*365*24*time.Hour).UTC()); err != nil {
		return fmt.Errorf("db: revoke renewed-into sessions: %w", err)
	}
	return nil
}

// RenewSession records that the login session oldJTI was renewed as
// newJTI. The old session keeps working until its own expiry (a process
// that read it earlier carries on), renewing it again is refused, and
// revoking newJTI ends it too (RevokeToken). ErrTokenRenewed when it was
// already renewed, ErrNotFound when it is revoked.
func (d *DB) RenewSession(ctx context.Context, oldJTI, newJTI, userID string, oldExp time.Time) error {
	res, err := d.ExecContext(ctx, `
INSERT INTO "RevokedToken" ("jti", "userId", "reason", "expiresAt", "revokedAt")
VALUES ($1, $2, $3, $4, $4)
ON CONFLICT ("jti") DO NOTHING`,
		oldJTI, userID, renewedReason(newJTI), oldExp.UTC(),
	)
	if err != nil {
		return fmt.Errorf("db: renew session: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	var reason string
	var live bool
	if err := d.QueryRowContext(ctx, `SELECT "reason", "revokedAt" > now() FROM "RevokedToken" WHERE "jti" = $1`, oldJTI).Scan(&reason, &live); err == nil &&
		live && strings.HasPrefix(reason, renewedReason("")) {
		return ErrTokenRenewed
	}
	return ErrNotFound
}

// IsTokenRevoked is the per-jti probe. Hot path on every
// authenticated request. A row whose revokedAt is still ahead is a
// renewed token's overlap (see RenewToken): not revoked yet.
//
// Returns (revoked, err). err is nil when the row genuinely doesn't
// exist (ErrNoRows is squashed). The caller decides fail-open vs
// fail-closed on err != nil — most callers should fail closed but
// can layer a short cache of last-known-good answers in front to ride
// out brief DB blips without 401-ing every user.
func (d *DB) IsTokenRevoked(ctx context.Context, jti string) (bool, error) {
	if jti == "" {
		return false, nil
	}
	var present int
	err := d.QueryRowContext(ctx,
		`SELECT 1 FROM "RevokedToken" WHERE "jti" = $1 AND "revokedAt" <= now() LIMIT 1`, jti,
	).Scan(&present)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return present == 1, nil
}

var deactivatedWatermark = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// UserTokenWatermark returns the time before which all tokens for
// `userID` are considered revoked. Zero time means no watermark set
// (i.e. all tokens valid as far as this layer is concerned). Hot
// path on every authenticated request — the auth middleware compares
// the JWT's iat to this value.
//
// Returns (watermark, err). err is nil when the user simply has no
// watermark row. The caller chooses fail-open vs fail-closed; the
// middleware layers a per-user TTL cache in front so transient DB
// blips don't 401 every active session.
func (d *DB) UserTokenWatermark(ctx context.Context, userID string) (time.Time, error) {
	if userID == "" {
		return time.Time{}, nil
	}
	var t sql.NullTime
	// A deactivated account's watermark is the end of time: no token of it
	// is accepted, whenever it was issued. Read here because every request
	// already asks for the watermark, through the checker's cache.
	err := d.QueryRowContext(ctx, `
SELECT CASE WHEN u."isActive" = false THEN $2::timestamptz ELSE i."invalidatedBefore" END
FROM (SELECT $1::text AS id) x
LEFT JOIN "User" u ON u.id = x.id
LEFT JOIN "UserTokenInvalidation" i ON i."userId" = x.id`,
		userID, deactivatedWatermark,
	).Scan(&t)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, nil
		}
		return time.Time{}, err
	}
	if !t.Valid {
		return time.Time{}, nil
	}
	return t.Time, nil
}

// PruneRevokedTokens removes per-jti rows whose tokens have expired.
// Called from the daily cleanup goroutine.
func (d *DB) PruneRevokedTokens(ctx context.Context) (int64, error) {
	res, err := d.ExecContext(ctx,
		`DELETE FROM "RevokedToken" WHERE "expiresAt" < $1`, time.Now().UTC(),
	)
	if err != nil {
		return 0, fmt.Errorf("db: prune revoked tokens: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
