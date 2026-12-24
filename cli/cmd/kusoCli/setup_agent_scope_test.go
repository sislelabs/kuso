package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

// tokenServer mints tokens of exactly the scope asked for and tracks
// which are still live.
type tokenServer struct {
	mu      sync.Mutex
	n       int
	live    map[string]bool
	revoked []string
	base    string
}

func newTokenServer(t *testing.T) *tokenServer {
	t.Helper()
	ts := &tokenServer{live: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.mu.Lock()
		defer ts.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/tokens/my":
			var req kusoApi.CreateTokenRequest
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &req)
			ts.n++
			id := fmt.Sprintf("t%d", ts.n)
			ts.live[id] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "token": "jwt." + id, "expiresAt": time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339),
				"access": req.Access, "projects": req.Projects, "environments": req.Environments, "data": req.Data, "readProduction": req.ReadProduction})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/projects/"):
			_, _ = io.WriteString(w, "{}")
		case r.Method == http.MethodGet && r.URL.Path == "/api/tokens/my":
			out := []map[string]any{}
			for id := range ts.live {
				out = append(out, map[string]any{"id": id, "isActive": true})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/tokens/my/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/tokens/my/")
			delete(ts.live, id)
			ts.revoked = append(ts.revoked, id)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	ts.base = srv.URL
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })
	t.Setenv("KUSO_URL", srv.URL)
	t.Setenv("KUSO_API_URL", srv.URL)
	orig := skillBase
	skillBase = srv.URL + "/raw"
	t.Cleanup(func() { skillBase = orig })
	return ts
}

func (ts *tokenServer) minted() int {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.n
}

func agentIn(t *testing.T, base, dir string) *agentRecord {
	t.Helper()
	orig := workingDir
	workingDir = func() (string, error) { return dir, nil }
	defer func() { workingDir = orig }()
	return agentForDir(base)
}

// Setting a repo up with another scope never changes what the other repos
// on the same agent may do: the new scope gets an agent of its own.
func TestSetupAgentScopeChangeLeavesOtherReposAlone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ts := newTokenServer(t)
	repo1, repo2, worktree := realPath(t.TempDir()), realPath(t.TempDir()), realPath(t.TempDir())

	for _, d := range []string{repo1, repo2} {
		if out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", d); err != nil {
			t.Fatalf("setup %s: %v\n%s", d, err, out)
		}
	}
	if ts.minted() != 1 {
		t.Fatalf("same scope minted %d tokens, want 1 shared", ts.minted())
	}

	out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo2, "--env", "production", "--access", "read")
	if err != nil {
		t.Fatalf("rescope repo2: %v\n%s", err, out)
	}
	if !strings.Contains(out, "this repo now uses agent claude-code-shop-read-prod") || !strings.Contains(out, repo1) {
		t.Fatalf("output must say which agent repo2 uses and that repo1 keeps its own:\n%s", out)
	}
	a1, a2 := agentIn(t, ts.base, repo1), agentIn(t, ts.base, repo2)
	if a1 == nil || a1.Name != "claude-code-shop" || a1.Access != "full" || !slices.Equal(a1.Environments, []string{"non-production"}) || a1.Token != "jwt.t1" {
		t.Fatalf("repo1's agent changed: %+v", a1)
	}
	if !slices.Equal(a1.Dirs, []string{repo1}) {
		t.Fatalf("repo2 still recorded on repo1's agent: %v", a1.Dirs)
	}
	if a2 == nil || a2.Name != "claude-code-shop-read-prod" || a2.Access != "read" || len(a2.Environments) != 0 || a2.TokenName != "agent:claude-code:shop:read-prod" {
		t.Fatalf("repo2's agent = %+v", a2)
	}
	if len(ts.revoked) != 0 {
		t.Fatalf("revoked %v; repo1's token must stay live", ts.revoked)
	}

	// A worktree set up with repo2's scope shares repo2's agent.
	if out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", worktree, "--env", "production", "--access", "read"); err != nil || !strings.Contains(out, "(kept)") {
		t.Fatalf("worktree: %v\n%s", err, out)
	}
	if a := agentIn(t, ts.base, worktree); a == nil || a.Name != "claude-code-shop-read-prod" || ts.minted() != 2 {
		t.Fatalf("worktree agent = %+v, minted %d", a, ts.minted())
	}

	// Back to the default scope: repo2 rejoins repo1's agent, the worktree
	// keeps its read-prod one.
	if out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo2); err != nil {
		t.Fatalf("back: %v\n%s", err, out)
	}
	if a := agentIn(t, ts.base, repo2); a == nil || a.Name != "claude-code-shop" {
		t.Fatalf("repo2 agent = %+v", a)
	}
	if a := agentIn(t, ts.base, worktree); a == nil || a.Name != "claude-code-shop-read-prod" || a.Access != "read" {
		t.Fatalf("worktree agent changed: %+v", a)
	}
	if ts.minted() != 2 || len(ts.revoked) != 0 {
		t.Fatalf("minted %d, revoked %v", ts.minted(), ts.revoked)
	}

	// The last repo off an agent takes its token with it.
	if _, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", worktree); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAgent("claude-code-shop-read-prod"); err == nil || !slices.Equal(ts.revoked, []string{"t2"}) {
		t.Fatalf("unused agent kept (%v), revoked %v", err, ts.revoked)
	}
}

// One repo alone on its agent re-scopes it in place, as before.
func TestSetupAgentScopeChangeSingleRepoInPlace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ts := newTokenServer(t)
	repo := realPath(t.TempDir())
	if _, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo); err != nil {
		t.Fatal(err)
	}
	if _, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo, "--env", "staging", "--access", "deploy"); err != nil {
		t.Fatal(err)
	}
	a := agentIn(t, ts.base, repo)
	if a == nil || a.Name != "claude-code-shop" || a.Access != "deploy" || !slices.Equal(ts.revoked, []string{"t1"}) {
		t.Fatalf("agent = %+v, revoked %v", a, ts.revoked)
	}
	if got := setupAgentAgain(*a); got != "kuso setup agent --project shop --client claude-code --env staging --access deploy" {
		t.Fatalf("setup again = %q", got)
	}
}
