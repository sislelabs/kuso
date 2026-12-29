package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/config"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
)

type totpFixture struct {
	t *testing.T
	d *db.DB
	r chi.Router
}

func newTOTPFixture(t *testing.T) *totpFixture {
	t.Helper()
	d := dbtest.Open(t)
	if _, err := d.ExecContext(context.Background(), `DELETE FROM "LoginAttempt"`); err != nil {
		t.Fatal(err)
	}
	SetRateLimiterDB(d)
	t.Cleanup(func() { SetRateLimiterDB(nil) })
	iss, err := auth.NewIssuer("test-secret", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	seedUserNoGroup(t, d, "ana")
	hash, err := auth.HashPassword("correct horse", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateUserPassword(context.Background(), "ana", hash); err != nil {
		t.Fatal(err)
	}
	aud := &audit.Service{DB: d, Enabled: true}
	cfg := config.New(nil, "kuso")
	authH := &AuthHandler{DB: d, Issuer: iss, Config: cfg, Audit: aud, Logger: quietLogger()}
	r := chi.NewRouter()
	r.Post("/api/auth/login", RateLimitedLogin(authH.Login))
	r.Get("/api/auth/methods", authH.Methods)
	(&UsersHandler{DB: d, Audit: aud, Logger: quietLogger()}).Mount(r)
	(&SettingsHandler{DB: d, Config: cfg, Audit: aud, Logger: quietLogger()}).Mount(r)
	(&InvitesHandler{DB: d, Issuer: iss, Config: cfg, Logger: quietLogger()}).MountPublic(r)
	return &totpFixture{t: t, d: d, r: r}
}

func (f *totpFixture) do(claims *auth.Claims, method, path, body string) (int, map[string]any) {
	f.t.Helper()
	rr := auditDo(f.t, f.r, claims, method, path, body)
	var out map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, out
}

func (f *totpFixture) login(code string) (int, map[string]any) {
	f.t.Helper()
	return f.do(nil, http.MethodPost, "/api/auth/login", fmt.Sprintf(`{"username":"ana","password":"correct horse","code":%q}`, code))
}

func (f *totpFixture) enroll() (secret string, recovery []string) {
	f.t.Helper()
	ana := &auth.Claims{UserID: "ana", Username: "ana"}
	code, out := f.do(ana, http.MethodPost, "/api/users/profile/totp/enroll", `{"password":"correct horse"}`)
	if code != http.StatusOK {
		f.t.Fatalf("enroll: %d %v", code, out)
	}
	secret = out["secret"].(string)
	if code, out := f.login(""); code != http.StatusOK {
		f.t.Fatalf("an unconfirmed enrolment changed login: %d %v", code, out)
	}
	// The previous step, so the tests below still have fresh codes to use.
	code, out = f.do(ana, http.MethodPost, "/api/users/profile/totp/confirm", fmt.Sprintf(`{"code":%q}`, auth.TOTPCodeForTest(secret, time.Now().Add(-30*time.Second))))
	if code != http.StatusOK {
		f.t.Fatalf("confirm: %d %v", code, out)
	}
	for _, c := range out["recoveryCodes"].([]any) {
		recovery = append(recovery, c.(string))
	}
	return secret, recovery
}

func TestTOTP_LoginFlow(t *testing.T) {
	f := newTOTPFixture(t)
	ana := &auth.Claims{UserID: "ana", Username: "ana"}
	if code, _ := f.do(ana, http.MethodPost, "/api/users/profile/totp/enroll", `{"password":"wrong"}`); code != http.StatusForbidden {
		t.Errorf("enroll with a wrong password: %d", code)
	}
	secret, recovery := f.enroll()
	if len(recovery) != auth.RecoveryCodeCount {
		t.Fatalf("%d recovery codes", len(recovery))
	}

	if code, out := f.login(""); code != http.StatusUnauthorized || out["code"] != "totp_required" || out["access_token"] != nil {
		t.Errorf("no code: %d %v", code, out)
	}
	if code, out := f.login("000000x"); code != http.StatusUnauthorized || out["code"] != "totp_invalid" {
		t.Errorf("bad code: %d %v", code, out)
	}
	// A wrong password must not reveal that the account has a factor.
	if code, out := f.do(nil, http.MethodPost, "/api/auth/login", `{"username":"ana","password":"nope"}`); code != http.StatusUnauthorized || out["code"] == "totp_required" {
		t.Errorf("wrong password: %d %v", code, out)
	}
	cur := auth.TOTPCodeForTest(secret, time.Now())
	if code, out := f.login(cur); code != http.StatusOK || out["access_token"] == nil {
		t.Fatalf("right code: %d %v", code, out)
	}
	if code, _ := f.login(cur); code != http.StatusUnauthorized {
		t.Errorf("replayed code: %d", code)
	}
	if code, _ := f.login(recovery[0]); code != http.StatusOK {
		t.Errorf("recovery code: %d", code)
	}
	if code, _ := f.login(recovery[0]); code != http.StatusUnauthorized {
		t.Errorf("spent recovery code: %d", code)
	}
	var stored string
	if err := f.d.QueryRowContext(context.Background(), `SELECT string_agg("codeHash", ',') FROM "UserRecoveryCode"`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, strings.ReplaceAll(recovery[1], "-", "")) || strings.Contains(stored, recovery[1]) {
		t.Error("recovery codes stored readable")
	}

	if _, out := f.do(ana, http.MethodGet, "/api/users/profile/totp", ""); out["enabled"] != true || out["recoveryCodes"] != float64(auth.RecoveryCodeCount-1) || out["secret"] != nil {
		t.Errorf("status: %v", out)
	}
	if code, _ := f.do(ana, http.MethodPost, "/api/users/profile/totp/enroll", `{"password":"correct horse"}`); code != http.StatusConflict {
		t.Errorf("enroll over an enabled factor: %d", code)
	}
	code, out := f.do(ana, http.MethodPost, "/api/users/profile/totp/recovery-codes", fmt.Sprintf(`{"code":%q}`, recovery[1]))
	if code != http.StatusOK || len(out["recoveryCodes"].([]any)) != auth.RecoveryCodeCount {
		t.Fatalf("new recovery codes: %d %v", code, out)
	}
	fresh := out["recoveryCodes"].([]any)[0].(string)
	if code, _ := f.do(ana, http.MethodPost, "/api/users/profile/totp/disable", fmt.Sprintf(`{"password":"correct horse","code":%q}`, recovery[2])); code != http.StatusForbidden {
		t.Errorf("disable with a replaced recovery code: %d", code)
	}
	if code, _ := f.do(ana, http.MethodPost, "/api/users/profile/totp/disable", fmt.Sprintf(`{"password":"correct horse","code":%q}`, fresh)); code != http.StatusNoContent {
		t.Errorf("disable: %d", code)
	}
	if code, _ := f.login(""); code != http.StatusOK {
		t.Errorf("login after disable: %d", code)
	}
	for _, a := range []string{"user.totp.enable", "login.totp_failed", "login.recovery_code", "user.totp.recovery_codes", "user.totp.disable"} {
		if len(auditRowsFor(t, f.d, a)) == 0 {
			t.Errorf("no %s audit row", a)
		}
	}
}

func TestTOTP_OneCodeOneLogin(t *testing.T) {
	f := newTOTPFixture(t)
	secret, _ := f.enroll()
	code := auth.TOTPCodeForTest(secret, time.Now())
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c, _ := f.login(code); c == http.StatusOK {
				mu.Lock()
				won++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Fatalf("one code signed in %d times", won)
	}
}

func TestTOTP_GuessesAreLimited(t *testing.T) {
	f := newTOTPFixture(t)
	secret, _ := f.enroll()
	for range totpAttempts {
		if _, err := f.d.ExecContext(context.Background(), `DELETE FROM "LoginAttempt" WHERE ip LIKE 'login%'`); err != nil {
			t.Fatal(err)
		}
		if code, _ := f.login("000000x"); code != http.StatusUnauthorized {
			t.Fatalf("guess: %d", code)
		}
	}
	if code, _ := f.login(auth.TOTPCodeForTest(secret, time.Now())); code != http.StatusTooManyRequests {
		t.Errorf("after %d wrong codes the right one got %d, want 429", totpAttempts, code)
	}
}

func TestTOTP_AdminReset(t *testing.T) {
	f := newTOTPFixture(t)
	f.enroll()
	if code, _ := f.do(&auth.Claims{UserID: "ana"}, http.MethodDelete, "/api/users/id/ana/totp", ""); code != http.StatusForbidden {
		t.Errorf("self reset without user:write: %d", code)
	}
	self := *auditAdmin
	self.UserID = "ana"
	if code, _ := f.do(&self, http.MethodDelete, "/api/users/id/ana/totp", ""); code != http.StatusForbidden {
		t.Errorf("admin resetting their own factor: %d", code)
	}
	if code, _ := f.do(auditAdmin, http.MethodDelete, "/api/users/id/ana/totp", ""); code != http.StatusNoContent {
		t.Errorf("reset: %d", code)
	}
	if code, _ := f.do(auditAdmin, http.MethodDelete, "/api/users/id/ana/totp", ""); code != http.StatusNotFound {
		t.Errorf("second reset: %d", code)
	}
	if code, _ := f.login(""); code != http.StatusOK {
		t.Errorf("login after reset: %d", code)
	}
	if _, err := f.d.GetUserTOTP(context.Background(), "ana"); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("row left: %v", err)
	}
	expectOneAuditRow(t, f.d, "user.totp.reset", "ana", "")
}

func TestLocalLoginSwitch(t *testing.T) {
	for k, v := range map[string]string{
		"OAUTH2_CLIENT_AUTH_URL": "https://idp/a", "OAUTH2_CLIENT_TOKEN_URL": "https://idp/t",
		"OAUTH2_CLIENT_ID": "id", "OAUTH2_CLIENT_SECRET": "s", "OAUTH2_CLIENT_CALLBACKURL": "https://k/cb",
	} {
		t.Setenv(k, v)
	}
	f := newTOTPFixture(t)
	const path, off = "/api/admin/settings/auth", `{"localLoginDisabled":true}`
	local, oauth := *auditAdmin, *auditAdmin
	local.Strategy, oauth.Strategy = "local", "oauth2"
	ana := &auth.Claims{UserID: "ana", Strategy: "oauth2"}

	if code, _ := f.do(ana, http.MethodPut, path, off); code != http.StatusForbidden {
		t.Errorf("non-admin: %d", code)
	}
	if code, _ := f.do(&local, http.MethodPut, path, off); code != http.StatusConflict {
		t.Errorf("from a password session: %d", code)
	}
	if code, out := f.do(&oauth, http.MethodPut, path, off); code != http.StatusOK || out["localLoginDisabled"] != true {
		t.Fatalf("from a provider session: %d %v", code, out)
	}
	if code, out := f.login(""); code != http.StatusForbidden || out["code"] != "local_login_disabled" {
		t.Errorf("login: %d %v", code, out)
	}
	if code, _ := f.do(nil, http.MethodPost, "/api/invites/redeem", `{"token":"x","username":"bo","email":"b@x","password":"longenough"}`); code != http.StatusForbidden {
		t.Errorf("password invite redemption: %d", code)
	}
	if _, out := f.do(nil, http.MethodGet, "/api/auth/methods", ""); out["local"] != false || out["oauth2"] != true {
		t.Errorf("methods: %v", out)
	}
	t.Run("break glass", func(t *testing.T) {
		t.Setenv("KUSO_FORCE_LOCAL_LOGIN", "true")
		if code, _ := f.login(""); code != http.StatusOK {
			t.Errorf("login: %d", code)
		}
	})
	if code, _ := f.do(&local, http.MethodPut, path, `{"localLoginDisabled":false}`); code != http.StatusOK {
		t.Errorf("turning it back on: %d", code)
	}
	if code, _ := f.login(""); code != http.StatusOK {
		t.Errorf("login after: %d", code)
	}
}

// Without a provider the setting must not lock anyone out.
func TestLocalLoginSwitch_IgnoredWithoutProvider(t *testing.T) {
	for _, k := range []string{"OAUTH2_CLIENT_ID", "GITHUB_CLIENT_ID", "GITHUB_APP_CLIENT_ID"} {
		t.Setenv(k, "")
	}
	f := newTOTPFixture(t)
	oauth := *auditAdmin
	oauth.Strategy = "oauth2"
	if code, _ := f.do(&oauth, http.MethodPut, "/api/admin/settings/auth", `{"localLoginDisabled":true}`); code != http.StatusConflict {
		t.Errorf("turning it off with no provider: %d", code)
	}
	if err := f.d.SetSetting(context.Background(), localLoginDisabledKey, "true", "x"); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.login(""); code != http.StatusOK {
		t.Errorf("login: %d", code)
	}
}

// S-9: one account is capped across addresses, an IPv6 /64 is one client,
// and a limiter error falls back to counting here.
func TestLoginAccountCap(t *testing.T) {
	f := newTOTPFixture(t)
	try := func(ip, pw string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(fmt.Sprintf(`{"username":"ana","password":%q}`, pw)))
		req.RemoteAddr = "[" + ip + "]:1"
		rr := httptest.NewRecorder()
		f.r.ServeHTTP(rr, req)
		return rr.Code
	}
	if code := try("2001:db8:1::1", "correct horse"); code != http.StatusOK {
		t.Fatalf("owner: %d", code)
	}
	var last int
	for i := range loginPerAccountMax + 1 {
		last = try(fmt.Sprintf("2001:db8:ff:%x::1", i), "guess")
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("guess %d from a fresh address: %d, want 429", loginPerAccountMax+1, last)
	}
	if code := try("2001:db8:1::2", "correct horse"); code != http.StatusOK {
		t.Errorf("the owner's usual network is locked out: %d", code)
	}
}

func TestIPBucket(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"203.0.113.9": "203.0.113.9", "::ffff:203.0.113.9": "203.0.113.9",
		"2001:db8:1:2:3::4": "2001:db8:1:2::/64", "fe80::1%eth0": "fe80::/64", "@": "@",
	} {
		if got := ipBucket(in); got != want {
			t.Errorf("ipBucket(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLimiterFallsBackOnDBError(t *testing.T) {
	d := dbtest.Open(t)
	SetRateLimiterDB(d)
	t.Cleanup(func() { SetRateLimiterDB(nil) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range 4 {
		ok, _ := allowIn(ctx, "fallback-test", 3, time.Minute)
		if want := i < 3; ok != want {
			t.Errorf("attempt %d: allowed=%t, want %t", i+1, ok, want)
		}
	}
}

func TestAuditFailedLogin_OncePerAccount(t *testing.T) {
	f := newTOTPFixture(t)
	h := &AuthHandler{DB: f.d, Audit: &audit.Service{DB: f.d, Enabled: true}, Logger: quietLogger()}
	for _, u := range []string{"ana", "ana", "ana", "ben"} {
		h.auditFailedLogin(t.Context(), u, "wrong password")
	}
	if rows := auditRowsFor(t, f.d, "login.failed"); len(rows) != 2 {
		t.Errorf("%d login.failed rows, want one per account", len(rows))
	}
}
