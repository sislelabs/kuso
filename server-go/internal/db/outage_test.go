package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lib/pq"

	"kuso/server/internal/serverstate"
)

func TestIsOutage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{sql.ErrNoRows, false},
		{fmt.Errorf("wrapped: %w", sql.ErrNoRows), false},
		{&pq.Error{Code: "42P01"}, false},
		{&pq.Error{Code: "08006"}, true},
		{&pq.Error{Code: "57P03"}, true},
		{context.DeadlineExceeded, true},
		{fmt.Errorf("x: %w", ErrUnavailable), true},
	}
	for _, c := range cases {
		if got := IsOutage(c.err); got != c.want {
			t.Errorf("IsOutage(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// staleDB is a DB whose cache holds one user's tenancy and perms, read
// age ago. Its pool points at a closed port.
func staleDB(t *testing.T, age time.Duration) *DB {
	t.Helper()
	sqldb, err := sql.Open("postgres", "host=127.0.0.1 port=1 sslmode=disable connect_timeout=2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqldb.Close() })
	d := &DB{DB: sqldb, tenancy: newTenancyCache()}
	d.tenancy.revChecked = time.Now()
	d.tenancy.entries["u1"] = tenancyCacheEntry{tenancy: GroupTenancy{InstanceRole: InstanceRoleAdmin}, storedAt: time.Now().Add(-age)}
	d.tenancy.rolePerms["u1"] = rolePermsEntry{perms: []string{"x:read"}, storedAt: time.Now().Add(-age)}
	return d
}

func TestTenancyCache_OutageServesStaleCopy(t *testing.T) {
	ctx := context.Background()

	t.Run("connection refused", func(t *testing.T) {
		d := staleDB(t, 2*time.Minute)
		ten, err := d.ListUserTenancyCached(ctx, "u1")
		if err != nil || ten.InstanceRole != InstanceRoleAdmin {
			t.Fatalf("tenancy = %+v, %v; want the stale admin copy", ten, err)
		}
		p, err := d.UserPermissionsCached(ctx, "u1")
		if err != nil || len(p) != 1 {
			t.Fatalf("perms = %v, %v; want the stale copy", p, err)
		}
		if _, err := d.ListUserTenancyCached(ctx, "u2"); !IsOutage(err) {
			t.Fatalf("uncached user: err = %v, want an outage error", err)
		}
	})

	t.Run("known down answers at once", func(t *testing.T) {
		serverstate.SetDBUnavailable(true)
		t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
		d := staleDB(t, 2*time.Minute)
		start := time.Now()
		if _, err := d.ListUserTenancyCached(ctx, "u1"); err != nil {
			t.Fatalf("stale copy: %v", err)
		}
		if _, err := d.ListUserTenancyCached(ctx, "u2"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("uncached user: err = %v, want ErrUnavailable", err)
		}
		if el := time.Since(start); el > 500*time.Millisecond {
			t.Fatalf("took %v; a known outage must not dial Postgres", el)
		}
	})

	t.Run("too old", func(t *testing.T) {
		d := staleDB(t, tenancyStaleTTL+time.Minute)
		if _, err := d.ListUserTenancyCached(ctx, "u1"); err == nil {
			t.Fatal("a copy past the stale window was served")
		}
		if _, err := d.UserPermissionsCached(ctx, "u1"); err == nil {
			t.Fatal("perms past the stale window were served")
		}
	})

	t.Run("rev moved", func(t *testing.T) {
		d := staleDB(t, 2*time.Minute)
		d.tenancy.rev = 7
		if _, err := d.ListUserTenancyCached(ctx, "u1"); err == nil {
			t.Fatal("a copy from before an access edit was served")
		}
	})
}
