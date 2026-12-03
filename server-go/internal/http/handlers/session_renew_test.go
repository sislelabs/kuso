package handlers_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/db"
)

func TestRenewSession(t *testing.T) {
	r, d, _ := newAdminServer(t)
	userID := seedAdminUser(t, d)
	ctx := context.Background()
	setTTL := func(secs int) {
		if err := d.SetSessionSettings(ctx, db.SessionSettings{TTLSeconds: secs}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	do := func(tok, method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(""))
		req.Header.Set("Authorization", "Bearer "+tok)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr
	}
	renew := func(tok string) (int, string, time.Time) {
		rr := do(tok, http.MethodPost, "/api/auth/session/renew")
		var out struct {
			AccessToken string `json:"access_token"`
			ExpiresAt   string `json:"expiresAt"`
		}
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		exp, _ := time.Parse(time.RFC3339, out.ExpiresAt)
		return rr.Code, out.AccessToken, exp
	}
	// A two-second session is past half its life after one.
	halfLived := func() string {
		setTTL(2)
		tok := loginAndGetToken(t, r)
		time.Sleep(1100 * time.Millisecond)
		setTTL(3600)
		return tok
	}

	setTTL(3600)
	if code, _, _ := renew(loginAndGetToken(t, r)); code != http.StatusNoContent {
		t.Errorf("fresh session: %d, want 204 (not due)", code)
	}

	old := halfLived()
	// Added to a group after logging in: the renewed session carries it.
	if err := d.CreateGroup(ctx, "g-renew", "renewers", ""); err != nil {
		t.Fatal(err)
	}
	if err := d.AddUserToGroup(ctx, userID, "g-renew"); err != nil {
		t.Fatal(err)
	}
	code, next, exp := renew(old)
	if code != http.StatusOK || next == "" {
		t.Fatalf("half-lived session: %d, want 200 with a token", code)
	}
	if d := time.Until(exp); d < 59*time.Minute || d > 61*time.Minute {
		t.Errorf("renewed session expires in %s, want the configured hour from now", d)
	}
	var who struct{ UserID, Username, Role string }
	_ = json.Unmarshal(do(next, http.MethodGet, "/api/auth/session").Body.Bytes(), &who)
	if who.UserID != userID || who.Username != "admin" || who.Role != "admin" {
		t.Errorf("renewed session is %+v, want user %s / admin / admin", who, userID)
	}
	if g := claimOf(t, next, "userGroups"); !strings.Contains(g, "renewers") {
		t.Errorf("renewed session's groups are %s, want the group added since login", g)
	}
	if code, _, _ := renew(old); code != http.StatusConflict {
		t.Errorf("second renew of the same session: %d, want 409", code)
	}
	if revoked, _ := d.IsTokenRevoked(ctx, jtiOf(t, old)); revoked {
		t.Error("the replaced session must keep working until its own expiry")
	}
	if rr := do(next, http.MethodPost, "/api/auth/logout"); rr.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", rr.Code)
	}
	if revoked, _ := d.IsTokenRevoked(ctx, jtiOf(t, old)); !revoked {
		t.Error("logging out the renewed session must end the one it replaced")
	}

	// Logging out the session that was renewed ends the one it became, and
	// a second renew of the logged-out one is refused, not "already renewed".
	from := halfLived()
	code, into, _ := renew(from)
	if code != http.StatusOK || into == "" {
		t.Fatalf("renew: %d", code)
	}
	if rr := do(from, http.MethodPost, "/api/auth/logout"); rr.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", rr.Code)
	}
	if revoked, _ := d.IsTokenRevoked(ctx, jtiOf(t, into)); !revoked {
		t.Error("logging out a session must end the one it was renewed into")
	}
	if code, _, _ := renew(from); code != http.StatusUnauthorized {
		t.Errorf("renew of a logged-out, renewed session: %d, want 401", code)
	}

	// Logged out: the revocation row is there, refuse.
	revoked := halfLived()
	if rr := do(revoked, http.MethodPost, "/api/auth/logout"); rr.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", rr.Code)
	}
	if code, tok, _ := renew(revoked); code != http.StatusUnauthorized || tok != "" {
		t.Errorf("revoked session: %d, want 401 and no token", code)
	}

	// Two-factor turned on since this session's password-only login.
	noMFA := halfLived()
	if err := d.SetPendingTOTP(ctx, userID, "JBSWY3DPEHPK3PXP"); err != nil {
		t.Fatal(err)
	}
	if err := d.ConfirmTOTP(ctx, userID, "JBSWY3DPEHPK3PXP", 1, nil); err != nil {
		t.Fatal(err)
	}
	if code, tok, _ := renew(noMFA); code != http.StatusForbidden || tok != "" {
		t.Errorf("session without the second factor the account now needs: %d, want 403", code)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM "UserTOTP" WHERE "userId" = $1`, userID); err != nil {
		t.Fatal(err)
	}

	// Deactivated without the watermark bump the users API also does, so
	// the handler's own check is what refuses.
	disabled := halfLived()
	if _, err := d.ExecContext(ctx, `UPDATE "User" SET "isActive" = false WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	if code, tok, _ := renew(disabled); code != http.StatusUnauthorized || tok != "" {
		t.Errorf("disabled user: %d, want 401 and no token", code)
	}
}

func jtiOf(t *testing.T, tok string) string {
	t.Helper()
	parts := strings.Split(tok, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		JTI string `json:"jti"`
	}
	if err != nil || json.Unmarshal(raw, &c) != nil || c.JTI == "" {
		t.Fatalf("no jti in %q", tok)
	}
	return c.JTI
}

func claimOf(t *testing.T, tok, key string) string {
	t.Helper()
	parts := strings.Split(tok, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	var c map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &c) != nil {
		t.Fatalf("unreadable token %q", tok)
	}
	return string(c[key])
}
