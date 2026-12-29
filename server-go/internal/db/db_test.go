package db

import (
	"context"
	"os"
	"testing"
	"time"
)

// openTestDB opens a connection to a test Postgres database. The DSN
// is taken from KUSO_TEST_PG_DSN; when unset, the test is skipped so
// `go test ./...` keeps working without a running Postgres. CI sets
// the DSN against an ephemeral container.
//
// Each test gets its own schema-namespaced view by truncating every
// table in t.Cleanup. Faster than tearing the DB down and back up.
func openTestDB(t *testing.T) *DB {
	t.Helper()
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set; skipping postgres-backed test")
	}
	d, err := Open(dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Wipe state from any previous test. ORDER matters because of FK
	// constraints; rely on TRUNCATE … CASCADE so we don't have to
	// list dependencies.
	if _, err := d.DB.Exec(`
		TRUNCATE TABLE
			"_PermissionToToken", "_PermissionToRole", "_UserToUserGroup",
			"InviteRedemption", "Invite",
			"NotificationOutbox", "NotificationEvent", "ProjectNotificationMute", "UptimeState", "DeployVerdict",
			"VulnFinding", "VulnScan", "VulnImage", "VulnPolicy", "VulnIgnore", "VulnNotified", "BuildLog", "BuildRecord", "AlertRule", "UserProjectPref", "Incident", "ReleaseRehearsal", "RestoreTest",
			"NodeMetric", "LogLine", "SSHKey",
			"OAuthState", "ErrorEvent", "ErrorScannerState",
			"Audit", "RevokedToken", "UserTokenInvalidation", "Token", "Permission",
			"Notification", "GithubInstallation", "GithubUserLink",
			"User", "UserGroup", "Role"
		RESTART IDENTITY CASCADE
	`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if _, err := d.DB.Exec(`DELETE FROM "Setting" WHERE key = 'auth.oauthBootstrapConsumed'`); err != nil {
		t.Fatalf("reset oauth bootstrap marker: %v", err)
	}
	if err := d.BuildDeferredIndexes(context.Background(), nil); err != nil {
		t.Fatalf("BuildDeferredIndexes: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestOpen_TurnsJITOffUnlessTheRoleSetsIt(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	jit := func(d *DB) (v string) {
		t.Helper()
		if err := d.QueryRowContext(ctx, `SHOW jit`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if got := jit(d); got != "off" {
		t.Errorf("jit = %s, want off", got)
	}
	set := func(v string) {
		t.Helper()
		if _, err := d.ExecContext(ctx, `DO $$ BEGIN EXECUTE format('ALTER ROLE CURRENT_USER IN DATABASE %I SET jit = `+v+`', current_database()); END $$`); err != nil {
			t.Fatal(err)
		}
	}
	set("on")
	t.Cleanup(func() { set("off") })
	d2, err := Open(os.Getenv("KUSO_TEST_PG_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if got := jit(d2); got != "on" {
		t.Errorf("the role's own jit = on became %s", got)
	}
}

func TestOpen_AppliesSchemaIdempotently(t *testing.T) {
	d := openTestDB(t)

	// Re-applying the schema must not error — Open is idempotent.
	if err := d.applySchema(); err != nil {
		t.Errorf("second applySchema: %v", err)
	}

	// Sanity: User table is reachable.
	var count int
	if err := d.QueryRow(`SELECT COUNT(*) FROM "User"`).Scan(&count); err != nil {
		t.Fatalf("count User: %v", err)
	}
	if count != 0 {
		t.Errorf("fresh db should have 0 users, got %d", count)
	}
}

func TestUserLookup_RoundTrip(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	now := time.Now().UTC().Truncate(time.Second)
	if _, err := d.ExecContext(ctx, `
INSERT INTO "Role" (id, name, description, "createdAt", "updatedAt")
VALUES ('r1', 'admin', 'admin role', $1, $2)`, now, now); err != nil {
		t.Fatalf("insert role: %v", err)
	}
	if _, err := d.ExecContext(ctx, `
INSERT INTO "User" (id, username, email, password, "twoFaEnabled", "isActive", "roleId", provider, "createdAt", "updatedAt")
VALUES ('u1', 'admin', 'admin@example.com', 'hash', false, true, 'r1', 'local', $1, $2)`, now, now); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := d.ExecContext(ctx, `
INSERT INTO "Permission" (id, resource, action, namespace, "createdAt", "updatedAt")
VALUES ('p1', 'app', 'read', NULL, $1, $2), ('p2', 'app', 'write', NULL, $3, $4)`, now, now, now, now); err != nil {
		t.Fatalf("insert permission: %v", err)
	}
	if _, err := d.ExecContext(ctx, `
INSERT INTO "_PermissionToRole" ("A", "B") VALUES ('p1', 'r1'), ('p2', 'r1')`); err != nil {
		t.Fatalf("insert pivot: %v", err)
	}

	u, err := d.FindUserByUsername(ctx, "admin")
	if err != nil {
		t.Fatalf("FindUserByUsername: %v", err)
	}
	if u.ID != "u1" || u.Email != "admin@example.com" || !u.IsActive {
		t.Errorf("user: %+v", u)
	}

	role, err := d.UserRoleName(ctx, u.ID)
	if err != nil {
		t.Fatalf("UserRoleName: %v", err)
	}
	if role != "admin" {
		t.Errorf("role: got %q, want admin", role)
	}

	perms, err := d.UserPermissions(ctx, u.ID)
	if err != nil {
		t.Fatalf("UserPermissions: %v", err)
	}
	if len(perms) != 2 {
		t.Fatalf("permissions: %v", perms)
	}
	want := map[string]bool{"app:read": true, "app:write": true}
	for _, p := range perms {
		if !want[p] {
			t.Errorf("unexpected permission %q", p)
		}
	}
}

func TestFindUserByUsername_NotFound(t *testing.T) {
	d := openTestDB(t)
	if _, err := d.FindUserByUsername(context.Background(), "ghost"); err == nil {
		t.Fatal("expected ErrNotFound for missing user")
	}
}

func TestUpdateUserLogin_Persists(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := d.ExecContext(ctx, `
INSERT INTO "User" (id, username, email, password, "twoFaEnabled", "isActive", provider, "createdAt", "updatedAt")
VALUES ('u1', 'admin', 'a@b', 'h', false, true, 'local', $1, $2)`, now, now); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := d.UpdateUserLogin(ctx, "u1", "10.0.0.1", now); err != nil {
		t.Fatalf("UpdateUserLogin: %v", err)
	}
	u, err := d.FindUserByID(ctx, "u1")
	if err != nil {
		t.Fatalf("FindUserByID: %v", err)
	}
	if !u.LastIP.Valid || u.LastIP.String != "10.0.0.1" {
		t.Errorf("LastIP not persisted: %+v", u.LastIP)
	}
	if !u.LastLogin.Valid {
		t.Error("LastLogin not persisted")
	}
}
