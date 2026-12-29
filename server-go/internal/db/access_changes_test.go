package db

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// The admin role outlives its users, and an insert of it stopped the server
// at every start once the last account was gone.
func TestBootstrapAdmin_AfterEveryUserWasDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTestDB(t)
	if err := d.BootstrapAdmin(ctx, "admin", "", "h"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM "User"`); err != nil {
		t.Fatal(err)
	}
	if err := d.BootstrapAdmin(ctx, "admin", "", "h"); err != nil {
		t.Fatalf("next start: %v", err)
	}
	var perms int
	if err := d.QueryRowContext(ctx, `
SELECT COUNT(*) FROM "User" u JOIN "_PermissionToRole" p ON p."B" = u."roleId" WHERE u.username = 'admin'`).Scan(&perms); err != nil || perms == 0 {
		t.Fatalf("the admin came back with %d role permissions (%v)", perms, err)
	}
}

func TestBootstrapAdmin_TwoReplicasOnAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTestDB(t)
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = d.BootstrapAdmin(ctx, "admin", "", "h") })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

// Two admins demoting each other at the same time must not both succeed.
func TestLastAdmin_ConcurrentDemotions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTestDB(t)
	users := []string{"a1", "a2", "a3", "a4"}
	for _, u := range users {
		seedUser(t, d, u)
		if err := d.SetUserInstanceRole(ctx, u, InstanceRoleAdmin); err != nil {
			t.Fatal(err)
		}
	}
	errs := make([]error, len(users))
	var wg sync.WaitGroup
	for i, u := range users {
		wg.Go(func() { errs[i] = d.SetUserInstanceRole(ctx, u, "") })
	}
	wg.Wait()
	refused := 0
	for _, err := range errs {
		if errors.Is(err, ErrLastAdmin) {
			refused++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if refused != 1 {
		t.Fatalf("%d of 4 demotions refused, want the last one only", refused)
	}
}

// A change that takes access away and the end of the sessions it applies to
// go together: neither lands without the other.
func TestAccessChange_NotSavedWhenSessionsCantBeEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTestDB(t)
	seedUser(t, d, "boss")
	seedUser(t, d, "bob")
	if err := d.SetUserInstanceRole(ctx, "boss", InstanceRoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateRole(ctx, "r1", "deployer", "", nil); err != nil {
		t.Fatal(err)
	}
	role, off := "r1", false
	if err := d.UpdateUser(ctx, "bob", UpdateUserInput{RoleID: &role}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateGroup(ctx, "g1", "devs", ""); err != nil {
		t.Fatal(err)
	}
	if err := d.AddUserToGroup(ctx, "bob", "g1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `ALTER TABLE "UserTokenInvalidation" RENAME TO "UserTokenInvalidation_gone"`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := d.ExecContext(ctx, `ALTER TABLE "UserTokenInvalidation_gone" RENAME TO "UserTokenInvalidation"`); err != nil {
			t.Error(err)
		}
	})
	state := func() (s string) {
		if err := d.QueryRowContext(ctx, `
SELECT concat_ws(' ', u.password, u."isActive", u."instanceRole", u."roleId", r.name, g."instanceRole", m."B")
FROM "User" u LEFT JOIN "Role" r ON r.id = 'r1' LEFT JOIN "UserGroup" g ON g.id = 'g1'
LEFT JOIN "_UserToUserGroup" m ON m."A" = u.id WHERE u.id = 'bob'`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := state()
	for name, change := range map[string]func() error{
		"deactivate":    func() error { return d.UpdateUser(ctx, "bob", UpdateUserInput{IsActive: &off}) },
		"password":      func() error { return d.UpdateUserPassword(ctx, "bob", "h2") },
		"delete user":   func() error { return d.DeleteUser(ctx, "bob") },
		"instance role": func() error { return d.SetUserInstanceRole(ctx, "bob", InstanceRoleViewer) },
		"leave group":   func() error { return d.RemoveUserFromGroup(ctx, "bob", "g1") },
		"group role":    func() error { return d.SetGroupInstanceRole(ctx, "g1", InstanceRoleViewer, "") },
		"delete group":  func() error { return d.DeleteGroup(ctx, "g1", "") },
		"update role":   func() error { return d.UpdateRole(ctx, "r1", "renamed", "", nil) },
		"delete role":   func() error { return d.DeleteRole(ctx, "r1") },
	} {
		if err := change(); err == nil {
			t.Errorf("%s: no error although the sessions stayed valid", name)
		}
		if got := state(); got != want {
			t.Fatalf("%s: saved anyway: %q, was %q", name, got, want)
		}
	}
}

func TestResetAdminPassword_EndsSessions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := openTestDB(t)
	if err := d.BootstrapAdmin(ctx, "admin", "", "h"); err != nil {
		t.Fatal(err)
	}
	if err := d.ResetAdminPassword(ctx, "admin", "h2"); err != nil {
		t.Fatal(err)
	}
	var ended int
	if err := d.QueryRowContext(ctx, `
SELECT COUNT(*) FROM "UserTokenInvalidation" i JOIN "User" u ON u.id = i."userId" WHERE u.username = 'admin' AND u.password = 'h2'`).Scan(&ended); err != nil || ended != 1 {
		t.Errorf("sessions ended: %d, %v", ended, err)
	}
	if err := d.ResetAdminPassword(ctx, "nobody", "h2"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown admin: %v", err)
	}
}
