package db

import (
	"errors"

	"github.com/lib/pq"
)

// IsUniqueViolation reports whether err (or anything it wraps) is a
// Postgres unique-constraint violation, SQLSTATE 23505. Handlers use it
// to answer 409 for a duplicate name instead of a bare 500.
func IsUniqueViolation(err error) bool {
	var pqe *pq.Error
	return errors.As(err, &pqe) && pqe.Code == "23505"
}

// IsForeignKeyViolation reports whether err is a write that names a row
// that isn't there (an unknown user or group), SQLSTATE 23503.
func IsForeignKeyViolation(err error) bool {
	var pqe *pq.Error
	return errors.As(err, &pqe) && pqe.Code == "23503"
}
