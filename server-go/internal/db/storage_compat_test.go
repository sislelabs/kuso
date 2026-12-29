package db

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// Rows written before the "config" column existed hold their settings only
// in the per-type columns.
func TestFindNotification_RowFromBeforeConfigColumn(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "Notification" ("id", "name", "type", "pipelines", "events", "webhookUrl", "webhookSecret", "slackUrl")
		VALUES ('old', 'old', 'webhook', '[]', '["build.failed"]', 'https://hook.test', 's3cret', 'https://stale.test')`); err != nil {
		t.Fatal(err)
	}
	n, err := d.FindNotification(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Config) != 2 || n.Config["url"] != "https://hook.test" || n.Config["secret"] != "s3cret" {
		t.Errorf("config = %v", n.Config)
	}
	if !n.Enabled || !slices.Equal(n.Events, []string{"build.failed"}) {
		t.Errorf("enabled = %v, events = %v", n.Enabled, n.Events)
	}

	n.Type, n.Config = "telegram", map[string]any{"botToken": "b", "chatId": "c"}
	if err := d.UpdateNotification(ctx, n); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := d.QueryRowContext(ctx, `SELECT num_nonnulls("webhookUrl", "webhookSecret", "slackUrl") FROM "Notification" WHERE "id" = 'old'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d settings of the old type were left behind", left)
	}
}

func TestRolePermissions_ReservedNeverReachUsers(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if err := d.CreateRole(ctx, "r1", "deployer", "", []PermissionInput{
		{Resource: "services", Action: "write"}, {Resource: "settings", Action: "admin"}, {Resource: "x"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateRole(ctx, "r2", "empty", "", nil); err != nil {
		t.Fatal(err)
	}
	// A role from before the insert-time filter.
	for _, q := range []string{
		`INSERT INTO "Permission" ("id", "resource", "action") VALUES ('p-old', 'user', 'write')`,
		`INSERT INTO "_PermissionToRole" ("A", "B") VALUES ('p-old', 'r1')`,
	} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.CreateUser(ctx, CreateUserInput{ID: "u1", Username: "ann", Email: "ann@test", PasswordHash: "x", RoleID: "r1", IsActive: true}); err != nil {
		t.Fatal(err)
	}

	got, err := d.UserPermissions(ctx, "u1")
	if err != nil || !slices.Equal(got, []string{"services:write"}) {
		t.Errorf("UserPermissions = %v, %v", got, err)
	}
	roles, err := d.ListRolesWithPermissions(ctx)
	if err != nil || len(roles) != 2 || len(roles[0].Permissions) != 2 || roles[1].Permissions != nil {
		t.Errorf("ListRolesWithPermissions = %+v, %v", roles, err)
	}

	if err := d.DeleteRole(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if name, err := d.UserRoleName(ctx, "u1"); name != "" || err != nil {
		t.Errorf("role after delete = %q, %v", name, err)
	}
	if err := d.DeleteRole(ctx, "r1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete = %v", err)
	}
}

func TestUpdateUser_OnlySetFieldsChange(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if err := d.CreateUser(ctx, CreateUserInput{ID: "u1", Username: "ann", Email: "ann@test", FirstName: "Ann", LastName: "Lee", PasswordHash: "x", IsActive: true}); err != nil {
		t.Fatal(err)
	}
	empty, last, off := "", "Ray", false
	if err := d.UpdateUser(ctx, "u1", UpdateUserInput{FirstName: &empty, LastName: &last, IsActive: &off}); err != nil {
		t.Fatal(err)
	}
	u, err := d.FindUserByID(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if u.FirstName.Valid || u.LastName.String != "Ray" || u.IsActive || u.Email != "ann@test" || u.Password != "x" || u.Provider.String != "local" {
		t.Errorf("user = %+v", u)
	}
	if err := d.UpdateUser(ctx, "nobody", UpdateUserInput{LastName: &last}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown user = %v", err)
	}
}
