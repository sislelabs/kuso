package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// inTx runs fn in a transaction, committing when it returns nil.
// ErrNotFound comes back bare; other errors are wrapped with op.
func (d *DB) inTx(ctx context.Context, op string, fn func(*Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: %s: begin: %w", op, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return opError(op, err)
	}
	return opError(op, tx.Commit())
}

// execOne runs a statement that targets one row and returns ErrNotFound
// when it matched none.
func (d *DB) execOne(ctx context.Context, op, query string, args ...any) error {
	return opError(op, oneRow(d.ExecContext(ctx, query, args...)))
}

// oneRow turns "matched no row" into ErrNotFound.
func oneRow(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func opError(op string, err error) error {
	if err == nil || errors.Is(err, ErrNotFound) {
		return err
	}
	return fmt.Errorf("db: %s: %w", op, err)
}

// sqlNullable stores "" as NULL.
func sqlNullable(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}
