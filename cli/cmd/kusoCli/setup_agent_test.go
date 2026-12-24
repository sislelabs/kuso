package kusoCli

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetupAgent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	exp := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	token := func(id, env string) string {
		return `{"id":"` + id + `","name":"agent:claude-code:shop","token":"jwt.` + id + `","expiresAt":"` + exp + `","access":"full","projects":["shop"],"environments":["` + env + `"],"readProduction":` + map[bool]string{true: "true", false: "false"}[env == "non-production"] + `}`
	}
	p := newParityServer(t, map[string]string{
		"POST /api/tokens/my":                       token("t1", "non-production"),
		"GET /api/tokens/my":                        `[{"id":"t1","isActive":true}]`,
		"GET /raw/main/skills/kuso/SKILL.md":        "# kuso skill, see references/a.md",
		"GET /raw/main/skills/kuso/FILES":           "SKILL.md\nreferences/a.md\n",
		"GET /raw/main/skills/kuso/references/a.md": "ref a",
	})
	t.Setenv("KUSO_URL", api.BaseURL())
	orig := skillBase
	skillBase = api.BaseURL() + "/raw"
	t.Cleanup(func() { skillBase = orig })
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"other":{"command":"x","id":12345678901234567890}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	outside := linkOutOfSkill(t, filepath.Join(repo, ".claude/skills/kuso"))
	out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo)
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if strings.Contains(out, "jwt.t1") || !strings.Contains(out, "full access to shop in non-production, reading production") || !strings.Contains(out, "read production too") {
		t.Fatalf("output:\n%s", out)
	}
	body := p.find(t, "POST", "/api/tokens/my").Body
	if body["access"] != "full" || body["readProduction"] != true || body["name"] != "agent:claude-code:shop" || p.find(t, "POST", "/api/tokens/my").Auth != "Bearer test-token" {
		t.Fatalf("token request: %v", body)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type    string   `json:"type"`
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	raw, _ := os.ReadFile(filepath.Join(repo, ".mcp.json"))
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.MCPServers["other"].Command != "x" ||
		strings.Join(cfg.MCPServers["kuso"].Args, " ") != "mcp --agent claude-code-shop" || strings.Contains(string(raw), "jwt") || !strings.Contains(string(raw), "12345678901234567890") {
		t.Fatalf(".mcp.json: %v\n%s", err, raw)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, ".claude/skills/kuso/references/a.md")); string(b) != "ref a" {
		t.Fatalf("skill reference = %q", b)
	}
	st, err := os.Stat(agentFile("claude-code-shop"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("agent file: %v %v", err, st)
	}

	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatalf("wrote through a link in the repo: %q", b)
	}
	note := filepath.Join(repo, ".claude/skills/kuso/references/my-notes.md")
	if err := os.WriteFile(note, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Again: the token still fits, so it is kept.
	if out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo); err != nil || !strings.Contains(out, "(kept)") {
		t.Fatalf("second run: %v\n%s", err, out)
	}
	if n := p.count("POST", "/api/tokens/my"); n != 1 {
		t.Fatalf("minted %d tokens for an unchanged setup", n)
	}

	if _, err := os.Stat(note); err != nil {
		t.Fatalf("setup removed the user's own reference file: %v", err)
	}

	// Another scope: a new token, and the old one revoked.
	newParityServer(t, map[string]string{"POST /api/tokens/my": token("t2", "staging"), "GET /api/tokens/my": `[{"id":"t1"}]`})
	t.Setenv("KUSO_URL", api.BaseURL())
	skillBase = api.BaseURL() + "/raw"
	out, err = runParity(t, "setup", "agent", "--project", "shop", "--env", "staging", "--dir", repo)
	if err != nil || !strings.Contains(out, "skill   not installed") {
		t.Fatalf("rescope: %v\n%s", err, out)
	}
	rec, err := loadAgent("claude-code-shop")
	if err != nil || rec.ID != "t2" || rec.Token != "jwt.t2" {
		t.Fatalf("stored agent = %+v (%v)", rec, err)
	}

	out, err = runParity(t, "mcp", "token", "--agent", "claude-code-shop", "--header")
	if err != nil || !strings.Contains(out, `"Authorization":"Bearer jwt.t2"`) || !strings.Contains(out, `"X-Kuso-Session":"claude-code:`) {
		t.Fatalf("header: %v\n%s", err, out)
	}
}

func TestSetupAgentRefusesAnUnknownProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	calls := scriptedServer(t, []scriptedResp{{404, `{"error":"project shopp not found"}`}})
	t.Setenv("KUSO_URL", api.BaseURL())
	repo := t.TempDir()
	if out, err := runParity(t, "setup", "agent", "--project", "shopp", "--dir", repo); err == nil || !strings.Contains(err.Error(), "kuso get projects") || *calls != 1 {
		t.Fatalf("err = %v after %d calls\n%s", err, *calls, out)
	}
	if left, _ := os.ReadDir(repo); len(left) != 0 {
		t.Fatalf("wrote %v", left)
	}
}

func TestSetupAgentRevokesOnRescope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := saveAgent(agentRecord{Name: "cursor-shop", Client: "cursor", URL: "http://x", Project: "shop", Access: "full", Environments: []string{"non-production"}, ID: "old"}); err != nil {
		t.Fatal(err)
	}
	p := newParityServer(t, map[string]string{
		"POST /api/tokens/my": `{"id":"new","token":"jwt.n","expiresAt":"2030-01-01T00:00:00Z","access":"deploy","projects":["shop"],"environments":["non-production"]}`,
	})
	if _, _, err := ensureAgentToken(agentRecord{Name: "cursor-shop", Client: "cursor", URL: "http://x", Project: "shop", Access: "deploy", Environments: []string{"non-production"}}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p.count("DELETE", "/api/tokens/my/old") != 1 {
		t.Fatalf("old token not revoked: %+v", p.got())
	}
	// A server that hands out a wider token gets it revoked, not stored.
	newParityServer(t, map[string]string{"POST /api/tokens/my": `{"id":"wide","token":"jwt.w","expiresAt":"2030-01-01T00:00:00Z","access":"full","projects":[]}`})
	if _, _, err := ensureAgentToken(agentRecord{Name: "cursor-shop", Client: "cursor", URL: "http://y", Project: "shop", Access: "deploy", Environments: []string{"non-production"}}, time.Now().Add(time.Hour)); err == nil {
		t.Fatal("a wider token was accepted")
	}
	if rec, _ := loadAgent("cursor-shop"); rec.Token != "jwt.n" {
		t.Fatalf("stored = %+v", rec)
	}
}

func TestWriteJSONServerRefusesOtherShapes(t *testing.T) {
	for _, body := range []string{`{"mcpServers":["x"]}`, `[1]`, `{"a":1} trailing`} {
		p := filepath.Join(t.TempDir(), ".mcp.json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeJSONServer(p, map[string]any{"command": "kuso"}); err == nil {
			t.Errorf("%s: no error", body)
		}
		if b, _ := os.ReadFile(p); string(b) != body {
			t.Errorf("%s was changed to %s", body, b)
		}
	}
}

func TestTOMLHasKusoServer(t *testing.T) {
	for s, want := range map[string]bool{
		"[mcp_servers.kuso]\ncommand = \"x\"\n":                    true,
		"[mcp_servers.\"kuso\"]\n":                                 true,
		"[ 'mcp_servers' . kuso ]\n":                               true,
		"[mcp_servers.kuso.env]\nA = \"b\"\n":                      true,
		"mcp_servers.kuso.command = \"x\"\n":                       true,
		"mcp_servers = { kuso = { command = \"x\" } }\n":           true,
		"[mcp_servers]\nother.command = \"y\"\nkuso = { a = 1 }\n": true,
		"[mcp_servers.kuso-dev]\nkuso = 1\n":                       false,
		"[mcp_servers.other]\ncommand = \"kuso\"\n":                false,
		"# [mcp_servers.kuso]\nmodel = \"o3\"\n":                   false,
		"notes = \"\"\"\n[mcp_servers.kuso]\n\"\"\"\n":             false,
	} {
		if got := tomlHasKusoServer(s); got != want {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
	}
}

func TestWriteCodexConfigIdempotent(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("model = \"o3\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := writeAgentConfig("codex", p, "stdio", "https://k", "codex-shop"); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(p)
	if strings.Count(string(b), "[mcp_servers.kuso]") != 1 || !strings.HasPrefix(string(b), "model = \"o3\"\n") || !strings.Contains(string(b), `"--agent", "codex-shop"`) {
		t.Fatalf("config.toml:\n%s", b)
	}
	if err := writeAgentConfig("codex", p, "http", "https://k", "codex-shop"); err != nil {
		t.Fatal(err)
	}
	if b, _ = os.ReadFile(p); !strings.Contains(string(b), `url = "https://k/mcp"`) || strings.Contains(string(b), "command") {
		t.Fatalf("http config.toml:\n%s", b)
	}
	if !strings.Contains(string(b), "http_headers_helper = ") || !strings.Contains(string(b), "mcp token --agent codex-shop --header") || strings.Contains(string(b), "bearer_token_env_var") {
		t.Fatalf("http config.toml must fetch its headers through kuso, so a renewed token is used:\n%s", b)
	}
	if err := os.WriteFile(p, []byte("[mcp_servers.kuso]\ncommand = \"mine\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeAgentConfig("codex", p, "stdio", "https://k", "codex-shop"); err == nil {
		t.Fatal("a hand-written kuso table was duplicated")
	}
}

func TestAgentTokenRenewsPastHalfLife(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	jwtAt := func(iat, exp time.Time) string {
		claims, _ := json.Marshal(map[string]int64{"iat": iat.Unix(), "exp": exp.Unix()})
		return "h." + base64.RawURLEncoding.EncodeToString(claims) + ".s"
	}
	p := newParityServer(t, map[string]string{
		"POST /api/tokens/self/renew": `{"id":"t2","token":"jwt.t2","expiresAt":"2030-01-01T00:00:00Z"}`,
	})
	now := time.Now()
	for _, c := range []struct {
		name  string
		token string
		renew bool
	}{
		{"fresh", jwtAt(now.Add(-2*24*time.Hour), now.Add(28*24*time.Hour)), false},
		{"past half", jwtAt(now.Add(-16*24*time.Hour), now.Add(14*24*time.Hour)), true},
		{"expired", jwtAt(now.Add(-31*24*time.Hour), now.Add(-time.Hour)), false},
	} {
		if err := saveAgent(agentRecord{Name: "claude-code-shop", Client: "claude-code", URL: api.BaseURL(), Project: "shop", ID: "t1", Token: c.token}); err != nil {
			t.Fatal(err)
		}
		before := p.count("POST", "/api/tokens/self/renew")
		out, err := runParity(t, "mcp", "token", "--agent", "claude-code-shop")
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, out)
		}
		renewed := p.count("POST", "/api/tokens/self/renew") > before
		rec, _ := loadAgent("claude-code-shop")
		if renewed != c.renew || (rec.Token == "jwt.t2") != c.renew || strings.Contains(out, "jwt.t2") != c.renew {
			t.Errorf("%s: renewed=%v stored=%q out=%q, want renew=%v", c.name, renewed, rec.Token, out, c.renew)
		}
		if c.renew && p.find(t, "POST", "/api/tokens/self/renew").Auth != "Bearer "+c.token {
			t.Errorf("%s: renew must authenticate with the agent's own token", c.name)
		}
	}
}

// An expired agent token can't renew; the agent is told the command that
// mints a new one rather than to log in.
func TestRenewAgentExpiredSaysSetupAgain(t *testing.T) {
	now := time.Now()
	payload, _ := json.Marshal(map[string]int64{"iat": now.Add(-48 * time.Hour).Unix(), "exp": now.Add(-time.Hour).Unix()})
	rec := &agentRecord{Name: "claude-code-shop", Client: "claude-code", Project: "shop",
		Token: "x." + base64.RawURLEncoding.EncodeToString(payload) + ".y"}
	orig := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	renewAgent(rec)
	_ = w.Close()
	os.Stderr = orig
	b, _ := io.ReadAll(r)
	if want := "kuso setup agent --project shop --client claude-code"; !strings.Contains(string(b), want) {
		t.Errorf("stderr %q lacks %q", b, want)
	}
}
