package db

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"
)

// dbTime reads and writes a TIMESTAMPTZ column in UTC. SQL NULL and the
// zero time stand for each other.
type dbTime struct{ time.Time }

func dbTimeAt(t time.Time) dbTime { return dbTime{t.UTC()} }

func dbNow() dbTime { return dbTimeAt(time.Now()) }

func (t *dbTime) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		t.Time = time.Time{}
	case time.Time:
		t.Time = v.UTC()
	default:
		return fmt.Errorf("db: cannot read %T as a timestamp", src)
	}
	return nil
}

func (t dbTime) Value() (driver.Value, error) {
	if t.IsZero() {
		return nil, nil
	}
	return t.UTC(), nil
}

// null is t for a nullable field: the zero time is not valid.
func (t dbTime) null() sql.NullTime {
	return sql.NullTime{Time: t.Time, Valid: !t.IsZero()}
}
