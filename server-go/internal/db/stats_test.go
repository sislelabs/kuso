package db_test

import (
	"context"
	"testing"

	"kuso/server/internal/db/dbtest"
)

func TestStats_WriteErrors(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()

	t.Run("StaysZeroOnSuccess", func(t *testing.T) {
		if _, err := d.ExecContext(ctx,
			`INSERT INTO "Role" (id, name, "createdAt", "updatedAt") VALUES ('rstats', 'tmp', NOW(), NOW())`); err != nil {
			t.Fatalf("insert: %v", err)
		}
		if got := d.GetStats().WriteErrors; got != 0 {
			t.Errorf("WriteErrors=%d on a successful insert; want 0", got)
		}
	})

	t.Run("IncrementsOnFailure", func(t *testing.T) {
		before := d.GetStats().WriteErrors
		_, _ = d.ExecContext(ctx, `INSERT INTO bogus_table_xyz VALUES (1)`)
		after := d.GetStats().WriteErrors
		if after-before != 1 {
			t.Errorf("WriteErrors delta=%d want 1", after-before)
		}
	})
}
