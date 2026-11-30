package handlers

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"kuso/server/internal/auth"
)

// SEC-R2-7: a console's upstream is an addon image, so none of kuso's own
// cookies may reach it: a replayed invite token or OAuth state is a
// credential too.
func TestConsoleProxyStripsEveryKusoCookie(t *testing.T) {
	t.Parallel()
	// What each http.Cookie{Name: …} expression in the server stands for.
	// A new one fails below until it is listed with its values.
	names := map[string][]string{
		"name":               {auth.SessionCookieName, auth.LegacySessionCookieName},
		"stateCookieName(r)": {stateCookie, "__Host-" + stateCookie},
		"inviteOAuthCookie":  {inviteOAuthCookie},
	}
	cookieName := regexp.MustCompile(`http\.Cookie\{\s*Name:\s*([^,]+),`)
	found := 0
	for _, dir := range []string{".", "../../auth"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range cookieName.FindAllStringSubmatch(string(src), -1) {
				found++
				if _, ok := names[m[1]]; !ok {
					t.Errorf("%s sets cookie %s: list its names here so the console proxy strips it", f, m[1])
				}
			}
		}
	}
	if found < 5 {
		t.Errorf("found %d http.Cookie literals; the scan no longer matches the code", found)
	}

	for _, values := range names {
		for _, n := range values {
			h := http.Header{}
			h.Set("Cookie", "app=1; "+n+"=secret; kusomap=2")
			stripKusoCredentials(h)
			if got := h.Get("Cookie"); strings.Contains(got, "secret") || !strings.Contains(got, "app=1") || !strings.Contains(got, "kusomap=2") {
				t.Errorf("%s: forwarded Cookie = %q", n, got)
			}
		}
	}
}
