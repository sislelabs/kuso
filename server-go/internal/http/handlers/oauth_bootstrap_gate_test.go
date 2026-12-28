package handlers_test

import (
	"context"
	"net/http"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/http/handlers"
)

// Guards the first-OAuth-user-becomes-admin race: with OAuth configured
// against an open-signup provider, whoever signed in first won instance
// admin even though the operator already held a password-seeded admin
// account. The gate: a real (non-stub-password) local 'admin' user
// blocks auto-promotion unless KUSO_OAUTH_BOOTSTRAP_ADMIN=true; an
// OAuth-only install (no seed admin) still promotes so first login on a
// fresh install keeps working.

// seedLocalAdmin creates the password-seeded local 'admin' account the
// installer provisions (real bcrypt hash, provider=local, active).
func seedLocalAdmin(t *testing.T, d *db.DB) {
	t.Helper()
	hash, err := auth.HashPassword("correct-horse", 0)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if err := d.CreateUser(context.Background(), db.CreateUserInput{
		ID: "seed-admin", Username: "admin", Email: "admin@local",
		PasswordHash: hash, IsActive: true,
	}); err != nil {
		t.Fatalf("seed admin: %v", err)
	}
}

// oauthUserGroups drives the full OAuth round-trip and returns the
// resulting user's group names.
func oauthUserGroups(t *testing.T) []string {
	t.Helper()
	r, h, gm, d := newOAuthHarness(t)
	rr := drive(t, r, gm)
	if rr.Code != 302 {
		t.Fatalf("callback: %d %q", rr.Code, rr.Body.String())
	}
	c := jwtCookie(rr)
	if c == nil {
		t.Fatal("no session cookie")
	}
	claims, err := h.Issuer.Verify(c.Value)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	groups, err := d.UserGroupNames(context.Background(), claims.UserID)
	if err != nil {
		t.Fatalf("groups: %v", err)
	}
	return groups
}

func hasGroup(groups []string, name string) bool {
	for _, g := range groups {
		if g == name {
			return true
		}
	}
	return false
}

func TestOAuth_BootstrapGate_SeedAdminBlocksPromotion(t *testing.T) {
	t.Setenv("KUSO_OAUTH_BOOTSTRAP_ADMIN", "")
	// The seed admin has to exist before the OAuth flow runs, so seed
	// inside a wrapper around the shared harness: openHandlerTestDB
	// truncates, then we insert, then drive.
	r, h, gm, d := newOAuthHarness(t)
	seedLocalAdmin(t, d)

	rr := drive(t, r, gm)
	if rr.Code != 302 {
		t.Fatalf("callback: %d %q", rr.Code, rr.Body.String())
	}
	c := jwtCookie(rr)
	if c == nil {
		t.Fatal("no session cookie")
	}
	claims, err := h.Issuer.Verify(c.Value)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	groups, err := d.UserGroupNames(context.Background(), claims.UserID)
	if err != nil {
		t.Fatalf("groups: %v", err)
	}
	if hasGroup(groups, "kuso-admins") {
		t.Fatalf("first OAuth user was auto-promoted past a password-seeded admin: groups=%v", groups)
	}
	if !hasGroup(groups, "kuso-pending") {
		t.Errorf("gated user should land in pending for admin review: groups=%v", groups)
	}
}

func TestOAuth_BootstrapGate_EnvOptInAllowsPromotion(t *testing.T) {
	t.Setenv("KUSO_OAUTH_BOOTSTRAP_ADMIN", "true")
	r, h, gm, d := newOAuthHarness(t)
	seedLocalAdmin(t, d)

	rr := drive(t, r, gm)
	if rr.Code != 302 {
		t.Fatalf("callback: %d %q", rr.Code, rr.Body.String())
	}
	c := jwtCookie(rr)
	if c == nil {
		t.Fatal("no session cookie")
	}
	claims, err := h.Issuer.Verify(c.Value)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	groups, err := d.UserGroupNames(context.Background(), claims.UserID)
	if err != nil {
		t.Fatalf("groups: %v", err)
	}
	if !hasGroup(groups, "kuso-admins") {
		t.Errorf("explicit KUSO_OAUTH_BOOTSTRAP_ADMIN=true must keep disaster recovery workable: groups=%v", groups)
	}
}

// OAuth-only fresh install: no seed admin at all — the first login must
// still bootstrap or the instance is bricked.
func TestOAuth_BootstrapGate_OAuthOnlyInstallStillPromotes(t *testing.T) {
	t.Setenv("KUSO_OAUTH_BOOTSTRAP_ADMIN", "")
	groups := oauthUserGroups(t)
	if !hasGroup(groups, "kuso-admins") {
		t.Errorf("OAuth-only fresh install must promote the first user: groups=%v", groups)
	}
}

func TestOAuth_BootstrapGate_EnvFalseAlwaysBlocks(t *testing.T) {
	t.Setenv("KUSO_OAUTH_BOOTSTRAP_ADMIN", "false")
	groups := oauthUserGroups(t)
	if hasGroup(groups, "kuso-admins") {
		t.Errorf("KUSO_OAUTH_BOOTSTRAP_ADMIN=false must block promotion: groups=%v", groups)
	}
	if !hasGroup(groups, "kuso-pending") {
		t.Errorf("blocked user should land in pending: groups=%v", groups)
	}
}

// SEC-2 (2026-10-07 review): deactivating the seed admin (reachable via
// SEC-1) re-opened promotion, and the next OAuth sign-in became admin.
func TestOAuth_BootstrapGate_DeactivatedSeedAdminStillBlocks(t *testing.T) {
	t.Setenv("KUSO_OAUTH_BOOTSTRAP_ADMIN", "")
	r, h, gm, d := newOAuthHarness(t)
	seedLocalAdmin(t, d)
	if _, err := d.ExecContext(context.Background(), `UPDATE "User" SET "isActive" = false WHERE id = 'seed-admin'`); err != nil {
		t.Fatal(err)
	}

	groups := oauthGroupsAfter(t, r, h, gm, d)
	if hasGroup(groups, "kuso-admins") {
		t.Fatalf("deactivating the seed admin re-armed OAuth promotion: groups=%v", groups)
	}
}

// Even with the explicit opt-in, promotion is one-shot: an instance that
// has had a real admin never promotes again, whatever the admin count.
func TestOAuth_BootstrapGate_NotReArmedByAdminRemoval(t *testing.T) {
	t.Setenv("KUSO_OAUTH_BOOTSTRAP_ADMIN", "true")
	r, h, gm, d := newOAuthHarness(t)
	ctx := context.Background()
	seedGrantsUser(t, d, "boss")
	if err := d.SetUserInstanceRole(ctx, "boss", db.InstanceRoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureAdminGroup(ctx, ""); err != nil { // boot
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE "User" SET "instanceRole" = NULL WHERE id = 'boss'`); err != nil {
		t.Fatal(err)
	}

	groups := oauthGroupsAfter(t, r, h, gm, d)
	if hasGroup(groups, "kuso-admins") {
		t.Fatalf("removing every admin re-armed OAuth promotion: groups=%v", groups)
	}
}

func oauthGroupsAfter(t *testing.T, r http.Handler, h *handlers.OAuthHandler, gm *githubMock, d *db.DB) []string {
	t.Helper()
	rr := drive(t, r, gm)
	if rr.Code != http.StatusFound {
		t.Fatalf("callback: %d %q", rr.Code, rr.Body.String())
	}
	c := jwtCookie(rr)
	if c == nil {
		t.Fatal("no session cookie")
	}
	claims, err := h.Issuer.Verify(c.Value)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	groups, err := d.UserGroupNames(context.Background(), claims.UserID)
	if err != nil {
		t.Fatalf("groups: %v", err)
	}
	return groups
}
