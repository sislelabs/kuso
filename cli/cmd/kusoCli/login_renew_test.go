package kusoCli

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSavedLoginRenewsPastHalfLife(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".kuso"), 0o700); err != nil {
		t.Fatal(err)
	}
	session := func(iat, exp time.Time, strategy string) string {
		claims, _ := json.Marshal(map[string]any{"iat": iat.Unix(), "exp": exp.Unix(), "strategy": strategy})
		return "h." + base64.RawURLEncoding.EncodeToString(claims) + ".s"
	}
	p := newParityServer(t, map[string]string{
		"POST /api/auth/session/renew": `{"access_token":"jwt.renewed","expiresAt":"2030-01-01T00:00:00Z"}`,
	})
	now := time.Now()
	for _, c := range []struct {
		name  string
		token string
		renew bool
	}{
		{"fresh", session(now.Add(-2*24*time.Hour), now.Add(28*24*time.Hour), "local"), false},
		{"past half", session(now.Add(-16*24*time.Hour), now.Add(14*24*time.Hour), "local"), true},
		{"short session past half", session(now.Add(-6*time.Hour), now.Add(4*time.Hour), "oauth2"), true},
		{"expired", session(now.Add(-31*24*time.Hour), now.Add(-time.Hour), "local"), false},
		{"API token", session(now.Add(-16*24*time.Hour), now.Add(14*24*time.Hour), "token"), false},
	} {
		loadCredentials()
		if err := saveToken("kuso.example.com", c.token); err != nil {
			t.Fatal(err)
		}
		before := p.count("POST", "/api/auth/session/renew")
		got := renewSavedLogin("kuso.example.com", c.token, now)
		renewed := p.count("POST", "/api/auth/session/renew") > before
		loadCredentials()
		stored := credentialsConfig.GetString("kuso.example.com")
		if renewed != c.renew || (got == "jwt.renewed") != c.renew || (stored == "jwt.renewed") != c.renew {
			t.Errorf("%s: called=%v returned=%q stored=%q, want renew=%v", c.name, renewed, got, stored, c.renew)
		}
	}
	matches, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".kuso", "*.tmp"))
	if len(matches) > 0 {
		t.Errorf("temp files left behind: %s", strings.Join(matches, ", "))
	}
}
