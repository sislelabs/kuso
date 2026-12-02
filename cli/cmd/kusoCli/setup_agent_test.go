package kusoCli

import (
	"encoding/json"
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
		return `{"id":"` + id + `","name":"agent:claude-code:shop","token":"jwt.` + id + `","expiresAt":"` + exp + `","access":"full","projects":["shop"],"environments":["` + env + `"]}`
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
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"other":{"command":"x"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo)
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if strings.Contains(out, "jwt.t1") || !strings.Contains(out, "full access to shop in non-production") {
		t.Fatalf("output:\n%s", out)
	}
	body := p.find(t, "POST", "/api/tokens/my").Body
	if body["access"] != "full" || body["name"] != "agent:claude-code:shop" || p.find(t, "POST", "/api/tokens/my").Auth != "Bearer test-token" {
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
		strings.Join(cfg.MCPServers["kuso"].Args, " ") != "mcp --agent claude-code-shop" || strings.Contains(string(raw), "jwt") {
		t.Fatalf(".mcp.json: %v\n%s", err, raw)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, ".claude/skills/kuso/references/a.md")); string(b) != "ref a" {
		t.Fatalf("skill reference = %q", b)
	}
	st, err := os.Stat(agentFile("claude-code-shop"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("agent file: %v %v", err, st)
	}

	// Again: the token still fits, so it is kept.
	if out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo); err != nil || !strings.Contains(out, "(kept)") {
		t.Fatalf("second run: %v\n%s", err, out)
	}
	if n := p.count("POST", "/api/tokens/my"); n != 1 {
		t.Fatalf("minted %d tokens for an unchanged setup", n)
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
	if err := os.WriteFile(p, []byte("[mcp_servers.kuso]\ncommand = \"mine\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeAgentConfig("codex", p, "stdio", "https://k", "codex-shop"); err == nil {
		t.Fatal("a hand-written kuso table was duplicated")
	}
}
