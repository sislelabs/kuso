package handlers

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/auth"
)

func manifestIssuer(t *testing.T) *auth.Issuer {
	t.Helper()
	i, err := auth.NewIssuer(strings.Repeat("0123456789abcdef", 4), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

// The redirect from GitHub may land on another replica, or on a server that
// restarted meanwhile: only the signing secret is common to them.
func TestManifestStateIsGoodOnceOnAnyReplica(t *testing.T) {
	state, err := manifestIssuer(t).SignCallbackState(manifestCallbackPath, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	otherPath, _ := manifestIssuer(t).SignCallbackState("/ws/projects/alpha", time.Minute)
	expired, _ := manifestIssuer(t).SignCallbackState(manifestCallbackPath, -time.Minute)
	session, _ := manifestIssuer(t).Sign(auth.Claims{UserID: "u1"})
	other := manifestIssuer(t)
	for _, c := range []struct {
		name, state string
		want        bool
	}{
		{"fresh", state, true}, {"used", state, false}, {"another path", otherPath, false},
		{"expired", expired, false}, {"a session", session, false}, {"made up", "abc", false}, {"none", "", false},
	} {
		if got := other.ConsumeCallbackState(t.Context(), c.state, manifestCallbackPath); got != c.want {
			t.Errorf("%s state accepted = %v", c.name, got)
		}
	}
	w := httptest.NewRecorder()
	(&GithubConfigureHandler{Issuer: other}).ManifestCallback(w,
		httptest.NewRequest("GET", manifestCallbackPath+"?code=c&state="+url.QueryEscape(state), nil))
	if loc := w.Header().Get("Location"); loc != "/settings/github?error=bad_state" {
		t.Errorf("a used state went to %s", loc)
	}
}

func TestManifestAppName(t *testing.T) {
	a, b := manifestAppName("kuso.example.com"), manifestAppName("kuso.example.com")
	if a == b || !strings.HasPrefix(a, "kuso-kuso-") {
		t.Errorf("two attempts ask for %s and %s", a, b)
	}
	if n := manifestAppName("a-very-long-host-name-with-many-words.example.com"); len(n) > 34 {
		t.Errorf("%s is %d characters, GitHub takes 34", n, len(n))
	}
	if n := manifestAppName("localhost:8080"); strings.Contains(n, ":") {
		t.Error(n)
	}
}
