package kusoCli

import (
	"strings"
	"testing"
	"time"
)

// An agent that reads production gets a read token on the whole project;
// one that would change production is told the command that reads it.
func TestSetupAgentReadsProduction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	exp := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	p := newParityServer(t, map[string]string{
		"POST /api/tokens/my":                `{"id":"t1","name":"agent:claude-code:shop","token":"jwt.t1","expiresAt":"` + exp + `","access":"read","projects":["shop"],"data":true}`,
		"GET /api/tokens/my":                 `[{"id":"t1","isActive":true}]`,
		"GET /raw/main/skills/kuso/SKILL.md": "# kuso",
		"GET /raw/main/skills/kuso/FILES":    "SKILL.md\n",
	})
	t.Setenv("KUSO_URL", api.BaseURL())
	orig := skillBase
	skillBase = api.BaseURL() + "/raw"
	t.Cleanup(func() { skillBase = orig })

	_, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo, "--env", "production")
	if err == nil || !strings.Contains(err.Error(), "--env production --access read") {
		t.Fatalf("full access to production: %v, want the read command", err)
	}
	out, err := runParity(t, "setup", "agent", "--project", "shop", "--dir", repo, "--env", "production", "--access", "read")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	body := p.find(t, "POST", "/api/tokens/my").Body
	if body["access"] != "read" || body["data"] != true || body["environments"] != nil && len(body["environments"].([]any)) > 0 {
		t.Fatalf("token request: %v", body)
	}
	if !strings.Contains(out, "read-only transaction") || !strings.Contains(out, "change anything, or see secret values") {
		t.Fatalf("output:\n%s", out)
	}
}
