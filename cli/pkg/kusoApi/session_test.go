package kusoApi

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The server's pattern (server-go/internal/actor): a label that doesn't
// fit is dropped there without a word.
var serverSessionRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}(:[A-Za-z0-9._-]{1,64})?$`)

func TestSessionFromEnv(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "shop.web")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "apps", "api")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	env := func(kv ...string) func(string) string {
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return func(k string) string { return m[k] }
	}
	for name, c := range map[string]struct {
		getenv func(string) string
		want   string
	}{
		"person":                {env(), ""},
		"explicit":              {env("KUSO_SESSION", "claude-code:fix-login", "CLAUDECODE", "1"), "claude-code:fix-login"},
		"opted out":             {env("KUSO_SESSION", "none", "CLAUDECODE", "1"), ""},
		"claude code":           {env("CLAUDECODE", "1", "CLAUDE_CODE_SESSION_ID", "2b3ddc9a-f812-4644-9a7b-69142f77c064"), "claude-code:2b3ddc9a-f81"},
		"codex":                 {env("CODEX_THREAD_ID", "0198c0de-aaaa-bbbb"), "codex:0198c0de-aaa"},
		"claude code, pid only": {env("CLAUDECODE", "1", "CLAUDE_PID", "95347"), "claude-code:shop-web.95347"},
		"cursor":                {env("CURSOR_AGENT", "1", "CLAUDE_PID", "7"), "cursor:shop-web.7"},
		"ai agent":              {env("AI_AGENT", "Gemini-CLI_1.2_agent", "CLAUDE_PID", "7"), "gemini-cli:shop-web.7"},
	} {
		got := SessionFromEnv(c.getenv, sub)
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		if got != "" && !serverSessionRE.MatchString(got) {
			t.Errorf("%s: %q doesn't fit the server's pattern", name, got)
		}
	}
	// Same conversation, another command: the same label.
	a := SessionFromEnv(env("CLAUDECODE", "1"), sub)
	if b := SessionFromEnv(env("CLAUDECODE", "1"), repo); a != b || !serverSessionRE.MatchString(a) {
		t.Errorf("labels of one conversation: %q and %q", a, b)
	}
	// r9e T13: one conversation whose commands run in two checkouts is one
	// session.
	conv := env("CLAUDECODE", "1", "CLAUDE_CODE_SESSION_ID", "2b3ddc9a-f812")
	if a, b := SessionFromEnv(conv, sub), SessionFromEnv(conv, t.TempDir()); a != b {
		t.Errorf("one conversation in two directories: %q and %q", a, b)
	}
}

// Without a conversation id or a parent process the label is the day; two
// agents that day must not share it.
func TestSessionFromEnvDayFallbackIsUnique(t *testing.T) {
	orig := getppid
	getppid = func() int { return 1 }
	t.Cleanup(func() { getppid = orig })
	getenv := func(k string) string {
		if k == "CLAUDECODE" {
			return "1"
		}
		return ""
	}
	dir := t.TempDir()
	a, b := SessionFromEnv(getenv, dir), SessionFromEnv(getenv, dir)
	if a == b || !serverSessionRE.MatchString(a) || !serverSessionRE.MatchString(b) {
		t.Errorf("labels %q and %q", a, b)
	}
}
