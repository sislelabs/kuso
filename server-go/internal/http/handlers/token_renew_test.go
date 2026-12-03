package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	httphandlers "kuso/server/internal/http/handlers"
)

type renewedToken struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Token     string `json:"token"`
	ExpiresAt string `json:"expiresAt"`
	Access    string `json:"access"`
}

func TestRenewSelfToken(t *testing.T) {
	r, d, iss := newAdminServer(t)
	seedAdminUser(t, d)
	iss.SetRevocationChecker(func(ctx context.Context, jti, _ string, _ time.Time) bool {
		revoked, err := d.IsTokenRevoked(ctx, jti)
		return err != nil || revoked
	})
	session := loginAndGetToken(t, r)
	defer httphandlers.SetTokenRenewTimingForTesting(0, 2*time.Second)()

	do := func(tok, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		return rr
	}
	mint := func(body string) renewedToken {
		rr := do(session, http.MethodPost, "/api/tokens/my", body)
		if rr.Code != http.StatusOK {
			t.Fatalf("mint %s: %d %s", body, rr.Code, rr.Body)
		}
		var out renewedToken
		_ = json.NewDecoder(rr.Body).Decode(&out)
		return out
	}
	renew := func(tok string) (*httptest.ResponseRecorder, renewedToken) {
		rr := do(tok, http.MethodPost, "/api/tokens/self/renew", "")
		var out renewedToken
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		return rr, out
	}
	works := func(tok string) bool {
		return do(tok, http.MethodGet, "/api/auth/session", "").Code == http.StatusOK
	}

	exp := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	old := mint(`{"name":"agent:claude-code:shop","access":"read","expiresAt":"` + exp + `"}`)
	full := mint(`{"name":"ci"}`)

	if rr, _ := renew(session); rr.Code != http.StatusForbidden {
		t.Errorf("session renew: %d %s, want 403", rr.Code, rr.Body)
	}
	if rr, _ := renew(full.Token); rr.Code != http.StatusForbidden {
		t.Errorf("full-access token renew: %d %s, want 403", rr.Code, rr.Body)
	}

	rr, next := renew(old.Token)
	if rr.Code != http.StatusOK {
		t.Fatalf("scoped renew: %d %s", rr.Code, rr.Body)
	}
	if next.ID == old.ID || next.Name != old.Name || next.Access != "read" {
		t.Errorf("renewed token = %+v, want a new id with name %q and read access", next, old.Name)
	}
	if got, _ := time.Parse(time.RFC3339, next.ExpiresAt); got.Sub(time.Now().Add(30*24*time.Hour)).Abs() > time.Minute {
		t.Errorf("renewed expiresAt %s, want 30 days from now", next.ExpiresAt)
	}
	if !works(next.Token) || !works(old.Token) {
		t.Fatal("both tokens must work during the overlap")
	}
	// C9-3: a client that lost the answer asks again with the old token
	// and gets the same new one, not a 409 that strands it after the
	// overlap.
	if rr, again := renew(old.Token); rr.Code != http.StatusOK || again != next {
		t.Errorf("second renew of the old token: %d %s, want the same token %+v", rr.Code, rr.Body, next)
	}

	revoked := mint(`{"name":"gone","access":"read"}`)
	if rr := do(session, http.MethodDelete, "/api/tokens/my/"+revoked.ID, ""); rr.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d", rr.Code)
	}
	if rr, _ := renew(revoked.Token); rr.Code != http.StatusUnauthorized {
		t.Errorf("revoked token renew: %d %s, want 401", rr.Code, rr.Body)
	}

	restore := httphandlers.SetTokenRenewTimingForTesting(time.Hour, time.Hour)
	if rr, _ := renew(next.Token); rr.Code != http.StatusTooManyRequests {
		t.Errorf("renew of a token under a day old: %d %s, want 429", rr.Code, rr.Body)
	}
	restore()

	time.Sleep(2100 * time.Millisecond)
	if works(old.Token) {
		t.Error("the old token still works after the overlap")
	}
	if !works(next.Token) {
		t.Fatal("the renewed token stopped working")
	}

	// Revoking a renewed token takes the one it replaced, still in its
	// overlap, with it.
	defer httphandlers.SetTokenRenewTimingForTesting(0, time.Hour)()
	rr, third := renew(next.Token)
	if rr.Code != http.StatusOK || !works(next.Token) {
		t.Fatalf("renew again: %d %s", rr.Code, rr.Body)
	}
	if rr := do(session, http.MethodDelete, "/api/tokens/my/"+third.ID, ""); rr.Code != http.StatusNoContent {
		t.Fatalf("revoke renewed: %d", rr.Code)
	}
	if works(third.Token) || works(next.Token) {
		t.Error("revoking the renewed token must also stop the one it replaced")
	}
	if rr, _ := renew(next.Token); rr.Code != http.StatusUnauthorized {
		t.Errorf("renew of a token whose successor was revoked: %d %s, want 401", rr.Code, rr.Body)
	}
}
