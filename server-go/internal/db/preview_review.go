// Per-PR reviewer page state (v0.17.0). See schema.sql for the
// table definition. Rows are created by the dispatcher when a
// PR gets its first preview.
// They're updated when the reviewer clicks Approve / Request Changes /
// Deny on the public reviewer page, which the dispatcher then posts on the
// pull request (github.AnnounceReviewDecision).

package db

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// ErrInvalidDecision is returned by SetPreviewReviewDecision when the
// decision verb isn't one of the three accepted values. Handlers map
// it to 400 so the raw error text never needs to reach the client.
var ErrInvalidDecision = errors.New("invalid decision")

// ErrReviewClosed is returned by SetPreviewReviewDecision when the row
// has already been closed (PR merged/closed). It enforces the one-write
// rule the package documents: once closed, a token holder can't flip
// the recorded decision. Handlers map it to 409.
var ErrReviewClosed = errors.New("review is closed")

type PreviewReview struct {
	ID              string
	Project         string
	Repo            string // kube.RepoIdentity of the PR's repo, "" on old rows
	PRNumber        int
	PRTitle         string
	PRBody          string
	PRAuthor        string
	BaseRef         string
	HeadRef         string
	Token           string // set only by the CreatePreviewReview that made the row; stored hashed
	ReviewerEmail   string
	Decision        string // "" | "approved" | "changes_requested" | "denied"
	DecisionComment string
	DecidedAt       *time.Time
	DecidedBy       string
	CreatedAt       time.Time
	ClosedAt        *time.Time
}

// CreatePreviewReview returns the PR's reviewer row, inserting one with a
// fresh 32-byte hex token when it has none; created says which. A PR that
// was closed and reopened keeps its row, open again, so the link already in
// its conversation works.
func (d *DB) CreatePreviewReview(ctx context.Context, in PreviewReview) (rev *PreviewReview, created bool, err error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("begin review: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Two replicas may handle two events of one PR at once.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('previewreview:' || $1 || ':' || $2::text))`, in.Project, in.PRNumber); err != nil {
		return nil, false, fmt.Errorf("lock review: %w", err)
	}
	// A row without a repo is from before the column. The number alone
	// doesn't make it this PR's: its link would then decide on another
	// repo's PR.
	existing, err := scanPreviewReview(tx.QueryRowContext(ctx, `
		UPDATE "PreviewReview" SET "closedAt" = NULL, "repo" = $3
		 WHERE id = (SELECT id FROM "PreviewReview"
		              WHERE project = $1 AND "prNumber" = $2
		                AND ("repo" = $3 OR "repo" = '' AND "headRef" = $4 AND "prAuthor" = $5)
		              ORDER BY "repo" DESC, "createdAt" LIMIT 1)
		RETURNING `+previewReviewCols, in.Project, in.PRNumber, in.Repo, in.HeadRef, in.PRAuthor))
	if err == nil {
		return existing, false, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, fmt.Errorf("check existing review: %w", err)
	}
	if in.ID == "" {
		in.ID = randomHexID(16)
	}
	if in.Token == "" {
		in.Token = randomHexID(32)
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Now().UTC()
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO "PreviewReview"
		    (id, project, "repo", "prNumber", "prTitle", "prBody", "prAuthor",
		     "baseRef", "headRef", token, "reviewerEmail", "createdAt")
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
	`, in.ID, in.Project, in.Repo, in.PRNumber, in.PRTitle, in.PRBody, in.PRAuthor,
		in.BaseRef, in.HeadRef, linkTokenHash(in.Token), in.ReviewerEmail, in.CreatedAt); err != nil {
		return nil, false, fmt.Errorf("insert review: %w", err)
	}
	return &in, true, tx.Commit()
}

// DropUnpostedReview forgets a row whose link reached nobody, so that the
// PR's next event makes a new one: the token can't be read back. A decided
// row stays, because somebody did have the link.
func (d *DB) DropUnpostedReview(ctx context.Context, id string) error {
	if _, err := d.ExecContext(ctx, `DELETE FROM "PreviewReview" WHERE id = $1 AND decision = ''`, id); err != nil {
		return fmt.Errorf("drop unposted review: %w", err)
	}
	return nil
}

// GetPreviewReviewByToken is the path the public reviewer page uses.
// Token is the only credential the reviewer carries.
func (d *DB) GetPreviewReviewByToken(ctx context.Context, token string) (*PreviewReview, error) {
	hash, plain := linkTokenKeys(token)
	return scanPreviewReview(d.QueryRowContext(ctx, `SELECT `+previewReviewCols+` FROM "PreviewReview" WHERE token IN ($1, $2)`, hash, plain))
}

func (d *DB) GetPreviewReview(ctx context.Context, id string) (*PreviewReview, error) {
	return scanPreviewReview(d.QueryRowContext(ctx, `SELECT `+previewReviewCols+` FROM "PreviewReview" WHERE id = $1`, id))
}

const previewReviewCols = `id, project, "repo", "prNumber", "prTitle", "prBody", "prAuthor",
		       "baseRef", "headRef", "reviewerEmail",
		       decision, "decisionComment", "decidedAt", "decidedBy",
		       "createdAt", "closedAt"`

func scanPreviewReview(row *sql.Row) (*PreviewReview, error) {
	var r PreviewReview
	if err := row.Scan(
		&r.ID, &r.Project, &r.Repo, &r.PRNumber, &r.PRTitle, &r.PRBody, &r.PRAuthor,
		&r.BaseRef, &r.HeadRef, &r.ReviewerEmail,
		&r.Decision, &r.DecisionComment, &r.DecidedAt, &r.DecidedBy,
		&r.CreatedAt, &r.ClosedAt,
	); err != nil {
		return nil, err
	}
	return &r, nil
}

// SetPreviewReviewDecision records the reviewer's choice. decision
// must be one of "approved" / "changes_requested" / "denied"; any
// other value is rejected so a typo in the public API can't poison
// the audit log. decidedBy is the reviewer's email (or "anonymous"
// when no email was provided — the URL is the only credential).
func (d *DB) SetPreviewReviewDecision(ctx context.Context, token, decision, comment, decidedBy string) error {
	switch decision {
	case "approved", "changes_requested", "denied":
	default:
		return fmt.Errorf("%w %q", ErrInvalidDecision, decision)
	}
	now := time.Now().UTC()
	hash, plain := linkTokenKeys(token)
	// Guard on closedAt IS NULL so a closed review can't have its
	// decision flipped — the one-write rule the package doc promises.
	res, err := d.ExecContext(ctx, `
		UPDATE "PreviewReview"
		   SET decision = $2,
		       "decisionComment" = $3,
		       "decidedAt" = $4,
		       "decidedBy" = $5
		 WHERE token IN ($1, $6) AND "closedAt" IS NULL
	`, hash, decision, comment, now, decidedBy, plain)
	if err != nil {
		return fmt.Errorf("update review: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// Zero rows means either the token doesn't exist (→ 404) or the
		// review is closed (→ 409). Disambiguate so the caller reports
		// the right status; a bare ErrNoRows would mislabel a closed
		// review as missing.
		if _, gerr := d.GetPreviewReviewByToken(ctx, token); gerr != nil {
			if errors.Is(gerr, sql.ErrNoRows) {
				return sql.ErrNoRows
			}
			return fmt.Errorf("resolve review after no-op update: %w", gerr)
		}
		return ErrReviewClosed
	}
	return nil
}

// ClosePreviewReview stamps closedAt so the row sits in the audit
// log instead of the live-previews list. Called on PR merge/close.
// Doesn't delete the row — review history survives env-CR cleanup.
func (d *DB) ClosePreviewReview(ctx context.Context, project, repo string, prNumber int) error {
	_, err := d.ExecContext(ctx, `
		UPDATE "PreviewReview"
		   SET "closedAt" = $4
		 WHERE project = $1 AND "repo" = $2 AND "prNumber" = $3 AND "closedAt" IS NULL
	`, project, repo, prNumber, time.Now().UTC())
	return err
}

// randomHexID returns a hex-encoded random ID of the given byte
// length (so the string is 2x that long). Used for both row IDs and
// the reviewer-URL token.
func randomHexID(nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
