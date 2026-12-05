package kusoCli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeJWT(iat, exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"HS256"}`)) + "." + enc(fmt.Appendf(nil, `{"iat":%d,"exp":%d}`, iat.Unix(), exp.Unix())) + ".sig"
}

// repoAgentRig: HOME with a saved login "me" and one agent set up for repo,
// and the working directory inside repo.
func repoAgentRig(t *testing.T, url, agentToken string) (repo string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KUSO_API_URL", url)
	for _, k := range []string{"KUSO_TOKEN", asMeEnv, "KUSO_URL", "CLAUDECODE", "CURSOR_AGENT", "CURSOR_TRACE_ID", "CODEX_SANDBOX", "CODEX_THREAD_ID"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	repo = t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".kuso"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".kuso", "kuso.yaml"), []byte("instances:\n  me:\n    apiurl: "+url+"\ncurrentInstance: me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".kuso", "credentials.yaml"), []byte("me: personal-login\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loadInstances()
	loadCredentials()
	if err := saveAgent(agentRecord{Name: "claude-code-shop", Client: "claude-code", URL: url, Project: "shop", Access: "full",
		Environments: []string{"staging"}, ID: "t1", Token: agentToken, Dirs: []string{repo}}); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "web", "src")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	cwd := sub
	orig := workingDir
	workingDir = func() (string, error) { return cwd, nil }
	t.Cleanup(func() { workingDir = orig; repoAgent, shadowedAgent = nil, nil })
	return repo
}

func tokenFor(t *testing.T, args ...string) string {
	t.Helper()
	cmd, _, err := rootCmd.Find(args)
	if err != nil {
		t.Fatal(err)
	}
	pickRepoAgent(cmd, resolveAPIURL())
	tok, _ := resolveSavedToken()
	return tok
}

func TestRepoAgentToken(t *testing.T) {
	agentTok := fakeJWT(time.Now(), time.Now().Add(30*24*time.Hour))
	repo := repoAgentRig(t, "https://kuso.example", agentTok)

	if got := tokenFor(t, "status", "shop"); got != agentTok {
		t.Fatalf("inside the repo: %q", got)
	}
	if id := identityLine(); !strings.Contains(id, "agent claude-code-shop's token") || !strings.Contains(id, "full access to shop in staging") || !strings.Contains(id, "KUSO_AS_ME=1") {
		t.Errorf("identity: %s", id)
	}
	// The fix for an agent's refusal is another agent, not the person's
	// full login.
	if h := agentRefusalHint("HTTP 403"); strings.Contains(h, asMeEnv) || !strings.Contains(h, "also reads production") ||
		!strings.Contains(h, "kuso setup agent --project shop --client claude-code") {
		t.Errorf("hint: %q", h)
	}
	// Refused for the person's own role: a wider agent wouldn't help.
	owner := "forbidden: the SQL browser requires the project admin role; an API token never has more than its owner, and this one's owner isn't a project admin of \"shop\""
	if h := agentRefusalHint(owner); strings.Contains(h, "also reads production") || !strings.Contains(h, "never has more than the person who set it up") {
		t.Errorf("hint for the owner's role: %q", h)
	}
	repoAgent.ReadProduction = true
	if h := agentRefusalHint("HTTP 403"); strings.Contains(h, asMeEnv) || !strings.Contains(h, "stay with a person") {
		t.Errorf("hint for an agent that reads production: %q", h)
	}
	repoAgent.ReadProduction = false
	// A revoked agent token is fixed by setting the agent up again, not by
	// logging in.
	if m := apiErrorMessage(401, `{"error":"unauthorized"}`); strings.Contains(m, "kuso login") ||
		!strings.Contains(m, "kuso setup agent --project shop --client claude-code --env staging") || agentRefusalHint(m) != "" {
		t.Errorf("401 as the agent: %q", m)
	}
	// Commands that mint or replace credentials stay the person's.
	for _, args := range [][]string{{"setup", "agent"}, {"login"}, {"token", "create"}, {"mcp", "token"}} {
		if got := tokenFor(t, args...); got != "personal-login" {
			t.Errorf("%v: %q", args, got)
		}
	}

	t.Setenv(asMeEnv, "1")
	if got := tokenFor(t, "status", "shop"); got != "personal-login" {
		t.Errorf("KUSO_AS_ME=1: %q", got)
	}
	if id := identityLine(); !strings.Contains(id, "your saved login on me") || !strings.Contains(id, "this repo's agent is claude-code-shop") {
		t.Errorf("identity with KUSO_AS_ME: %s", id)
	}
	if h := agentRefusalHint("HTTP 403"); h != "" {
		t.Errorf("hint on the person's login: %q", h)
	}
	t.Setenv(asMeEnv, "0")
	if got := tokenFor(t, "status", "shop"); got != agentTok {
		t.Errorf("KUSO_AS_ME=0: %q", got)
	}

	t.Setenv("KUSO_TOKEN", "from-env")
	if got := tokenFor(t, "status", "shop"); got != "from-env" {
		t.Errorf("KUSO_TOKEN: %q", got)
	}
	_ = os.Unsetenv("KUSO_TOKEN")

	workingDir = func() (string, error) { return filepath.Dir(repo), nil }
	if got := tokenFor(t, "status", "shop"); got != "personal-login" {
		t.Errorf("outside the repo: %q", got)
	}
	sibling := repo + "-other"
	if err := os.MkdirAll(sibling, 0o700); err != nil {
		t.Fatal(err)
	}
	workingDir = func() (string, error) { return sibling, nil }
	if got := tokenFor(t, "status", "shop"); got != "personal-login" {
		t.Errorf("in a sibling with the repo's name as prefix: %q", got)
	}

	workingDir = func() (string, error) { return repo, nil }
	t.Setenv("KUSO_API_URL", "https://other.example")
	if got := tokenFor(t, "status", "shop"); got == agentTok {
		t.Errorf("another instance got the agent's token")
	}
}

// The agent's token renews itself when the CLI uses it, and the renewed
// file still names the repo.
func TestRepoAgentTokenRenews(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/tokens/self/renew" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		auth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"id":"t2","token":"renewed","expiresAt":"2099-01-01T00:00:00Z"}`)
	}))
	t.Cleanup(srv.Close)
	old := fakeJWT(time.Now().Add(-20*24*time.Hour), time.Now().Add(10*24*time.Hour))
	repo := repoAgentRig(t, srv.URL, old)

	if got := tokenFor(t, "status", "shop"); got != "renewed" || auth != "Bearer "+old {
		t.Fatalf("token %q, renewed with %q", got, auth)
	}
	rec, err := loadAgent("claude-code-shop")
	if err != nil || rec.Token != "renewed" || len(rec.Dirs) != 1 || rec.Dirs[0] != repo {
		t.Fatalf("stored record: %+v %v", rec, err)
	}
}

func TestSetupAgentRecordsRepo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "apps", "web")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	p := newParityServer(t, map[string]string{
		"POST /api/tokens/my": `{"id":"t1","token":"jwt.t1","expiresAt":"` + exp + `","access":"full","projects":["shop"],"environments":["non-production"],"readProduction":true}`,
		"GET /api/tokens/my":  `[{"id":"t1","isActive":true}]`,
	})
	t.Setenv("KUSO_URL", api.BaseURL())
	orig := skillBase
	skillBase = api.BaseURL() + "/raw"
	t.Cleanup(func() { skillBase = orig })
	out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", sub, "-o", "json")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	var res setupAgentResult
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.CLIDir != repo {
		t.Fatalf("result: %v %s", err, out)
	}
	rec, err := loadAgent("claude-code-shop")
	if err != nil || len(rec.Dirs) != 1 || rec.Dirs[0] != repo {
		t.Fatalf("record: %+v %v", rec, err)
	}
	// Again from another repo, once the old token is gone so a new one is
	// minted: both repos keep the agent.
	newParityServer(t, map[string]string{
		"POST /api/tokens/my": `{"id":"t2","token":"jwt.t2","expiresAt":"` + exp + `","access":"full","projects":["shop"],"environments":["non-production"],"readProduction":true}`,
		"GET /api/tokens/my":  `[]`,
	})
	t.Setenv("KUSO_URL", api.BaseURL())
	skillBase = api.BaseURL() + "/raw"
	other := t.TempDir()
	if _, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", other); err != nil {
		t.Fatal(err)
	}
	if rec, _ = loadAgent("claude-code-shop"); rec.Token != "jwt.t2" || len(rec.Dirs) != 2 {
		t.Fatalf("after a second repo: %+v", rec)
	}
	_ = p
}
