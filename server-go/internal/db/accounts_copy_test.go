package db

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// Each query lists what the old tables say next to what the copies filled by
// migration 0024 say, and returns the rows only one side has.
var accountCopies = map[string][2]string{
	"Account": {
		`SELECT "id", "username", "email", "password", "firstName", "lastName", "image", "instanceRole", "roleId", "isActive", "lastLogin", "lastIp", "createdAt", "updatedAt" FROM "User"`,
		`SELECT "id", "username", "email", "passwordHash", "profile"->>'firstName', "profile"->>'lastName', "profile"->>'avatar', "instanceRole", "customRoleId", "disabledAt" IS NULL, "lastSeenAt", "lastSeenIp", "createdAt", "updatedAt" FROM "Account"`,
	},
	"AccountIdentity": {
		`SELECT "provider", "providerId", "id" FROM "User" WHERE "provider" <> '' AND "providerId" <> ''`,
		`SELECT "provider", "subject", "accountId" FROM "AccountIdentity"`,
	},
	"CustomRole": {
		`SELECT r."id", r."name", COALESCE(r."description", ''), r."createdAt", r."updatedAt",
			ARRAY(SELECT DISTINCT p."resource" || ':' || p."action" FROM "_PermissionToRole" l JOIN "Permission" p ON p."id" = l."A" WHERE l."B" = r."id" ORDER BY 1) FROM "Role" r`,
		`SELECT "id", "name", "description", "createdAt", "updatedAt", "permissions" FROM "CustomRole"`,
	},
	"Team": {
		`SELECT "id", "name", COALESCE("description", ''), "instanceRole", "createdAt", "updatedAt" FROM "UserGroup"`,
		`SELECT "id", "name", "description", "instanceRole", "createdAt", "updatedAt" FROM "Team"`,
	},
	"TeamMember": {
		`SELECT "A", "B" FROM "_UserToUserGroup"`,
		`SELECT "accountId", "teamId" FROM "TeamMember"`,
	},
	"ApiToken": {
		`SELECT "id", "userId", COALESCE("name", ''), "scope", "isActive", "expiresAt", "lastUsed", "lastIp", "createdAt" FROM "Token"`,
		`SELECT "id", "accountId", "label", "scope", "active", "expiresAt", "lastUsedAt", "lastUsedIp", "createdAt" FROM "ApiToken"`,
	},
}

// wantCopied fails unless every copy matches its source and holds the
// number of rows want names.
func wantCopied(t *testing.T, d *DB, step string, want map[string]int) {
	t.Helper()
	for table, q := range accountCopies {
		var diff, rows int
		if err := d.QueryRow(fmt.Sprintf(`SELECT count(*), (SELECT count(*) FROM %q) FROM (
			(%[2]s EXCEPT ALL %[3]s) UNION ALL (%[3]s EXCEPT ALL %[2]s)) d`, table, q[0], q[1])).Scan(&diff, &rows); err != nil {
			t.Fatalf("%s: compare %s: %v", step, table, err)
		}
		if diff != 0 {
			t.Errorf("%s: %s differs from its source in %d rows", step, table, diff)
		}
		if n, ok := want[table]; ok && rows != n {
			t.Errorf("%s: %s has %d rows, want %d", step, table, rows, n)
		}
	}
}

func TestAccountCopies_FollowEveryWrite(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	must := func(step string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		wantCopied(t, d, step, nil)
	}
	exec := func(q string, args ...any) error {
		_, err := d.ExecContext(ctx, q, args...)
		return err
	}
	deploy := []PermissionInput{{Resource: "services", Action: "write"}, {Resource: "logs", Action: "ok"}}

	must("bootstrap", d.BootstrapAdmin(ctx, "root", "", "h"))
	must("create role", d.CreateRole(ctx, "r1", "deployer", "", deploy))
	must("create user", d.CreateUser(ctx, CreateUserInput{ID: "u1", Username: "ann", Email: "ann@test", FirstName: "Ann", PasswordHash: "h", RoleID: "r1", IsActive: true}))
	must("create oauth user", d.CreateOAuthUser(ctx, CreateOAuthUserInput{ID: "u2", Username: "bo", Email: "bo@test", PasswordHash: "h", Provider: "github", ProviderID: "7"}))
	must("link provider", d.LinkUserProvider(ctx, "u1", "github", "8"))
	must("password", d.UpdateUserPassword(ctx, "u1", "h2"))
	must("login", d.UpdateUserLogin(ctx, "u1", "10.0.0.1", time.Now()))
	must("seen", d.TouchUserLastSeen(ctx, "u1", time.Now().Add(time.Hour)))
	must("group", exec(`INSERT INTO "UserGroup" ("id", "name") VALUES ('g1', 'ops'), ('g2', 'dev')`))
	must("join", exec(`INSERT INTO "_UserToUserGroup" ("A", "B") VALUES ('u1', 'g1'), ('u2', 'g1'), ('u2', 'g2')`))
	must("move", exec(`UPDATE "_UserToUserGroup" SET "B" = 'g2' WHERE "A" = 'u1'`))
	must("rename group", exec(`UPDATE "UserGroup" SET "name" = 'ops2', "instanceRole" = 'admin' WHERE "id" = 'g1'`))
	for _, id := range []string{"t1", "t2"} {
		must("token", d.CreateToken(ctx, &Token{ID: id, UserID: "u1", Name: sql.NullString{String: id, Valid: true}, IsActive: true, ExpiresAt: time.Now().Add(time.Hour)}))
	}
	must("renew token", d.RenewToken(ctx, "t2", "u1", time.Now().Add(time.Hour), time.Minute, &Token{ID: "t3", ExpiresAt: time.Now().Add(2 * time.Hour)}))
	must("revoke token", d.DeleteToken(ctx, "t1"))
	must("update role", d.UpdateRole(ctx, "r1", "shipper", "ships", deploy[:1]))
	must("clear role", d.UpdateRole(ctx, "r1", "shipper", "ships", nil))
	wantCopied(t, d, "before deletes", map[string]int{"Account": 3, "AccountIdentity": 2, "CustomRole": 2, "Team": 2, "TeamMember": 3, "ApiToken": 1})

	off := false
	must("disable", d.UpdateUser(ctx, "u1", UpdateUserInput{IsActive: &off}))
	var first, second time.Time
	disabledAt := `SELECT "disabledAt" FROM "Account" WHERE "id" = 'u1'`
	if err := d.QueryRowContext(ctx, disabledAt).Scan(&first); err != nil {
		t.Fatal(err)
	}
	must("write while disabled", d.UpdateUserPassword(ctx, "u1", "h3"))
	if err := d.QueryRowContext(ctx, disabledAt).Scan(&second); err != nil || !second.Equal(first) {
		t.Errorf("disabledAt moved from %s to %s (%v)", first, second, err)
	}

	must("delete role", d.DeleteRole(ctx, "r1"))
	must("delete user", d.DeleteUser(ctx, "u1"))
	must("delete group", exec(`DELETE FROM "UserGroup" WHERE "id" = 'g1'`))
	wantCopied(t, d, "after deletes", map[string]int{"Account": 2, "AccountIdentity": 1, "CustomRole": 1, "Team": 1, "TeamMember": 1, "ApiToken": 0})
	must("truncate", exec(`TRUNCATE "User", "UserGroup", "Role", "Token", "_UserToUserGroup", "_PermissionToRole" CASCADE`))
	wantCopied(t, d, "truncated", map[string]int{"Account": 0, "Team": 0, "CustomRole": 0})
}

// A database that already has accounts, and one whose copies are stale
// because an older dump was restored over it, both end up matching.
func TestAccountCopies_Backfill(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if err := d.BootstrapAdmin(ctx, "root", "", "h"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE "User" DISABLE TRIGGER kuso_copy`,
		`ALTER TABLE "UserGroup" DISABLE TRIGGER kuso_copy`,
		`ALTER TABLE "_UserToUserGroup" DISABLE TRIGGER kuso_copy`,
		`ALTER TABLE "Token" DISABLE TRIGGER kuso_copy`,
		`INSERT INTO "User" ("id", "username", "email", "password", "provider", "providerId", "isActive") VALUES
			('u1', 'ann', 'a@test', 'h', 'github', '7', false), ('u2', 'bo', 'b@test', 'h', NULL, '9', true), ('u3', 'cy', 'c@test', 'h', 'local', '', true)`,
		`INSERT INTO "UserGroup" ("id", "name") VALUES ('g1', 'ops')`,
		`INSERT INTO "_UserToUserGroup" ("A", "B") VALUES ('u1', 'g1')`,
		`INSERT INTO "Token" ("id", "userId", "expiresAt", "role", "groups") VALUES ('t1', 'u1', now(), '', '')`,
		// Left over from before the restore: another id under a name in use.
		`INSERT INTO "Account" ("id", "username", "email", "passwordHash") VALUES ('gone', 'ann', 'a@test', 'x')`,
		`DELETE FROM "SchemaMigration" WHERE "version" = 24`,
	} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := d.runMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	wantCopied(t, d, "backfill", map[string]int{"Account": 4, "AccountIdentity": 1, "CustomRole": 1, "Team": 1, "TeamMember": 1, "ApiToken": 1})
	if err := d.UpdateUserPassword(ctx, "u1", "h2"); err != nil {
		t.Fatal(err)
	}
	wantCopied(t, d, "write after backfill", nil)
}

// Two writers granting to one role at once: the copy holds both grants.
func TestAccountCopies_ConcurrentGrants(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if err := d.CreateRole(ctx, "r1", "deployer", "", nil); err != nil {
		t.Fatal(err)
	}
	first, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback() }()
	if err := grantRolePermissions(ctx, first, "r1", []PermissionInput{{Resource: "a", Action: "read"}}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- d.inTx(ctx, "grant", func(tx *Tx) error {
			return grantRolePermissions(ctx, tx, "r1", []PermissionInput{{Resource: "b", Action: "read"}})
		})
	}()
	time.Sleep(200 * time.Millisecond)
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wantCopied(t, d, "concurrent grants", nil)
}
