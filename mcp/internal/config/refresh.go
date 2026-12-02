package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// agentNameRE matches the CLI's agent names (cli/cmd/kusoCli/setup_agent.go).
var agentNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// AgentToken returns a reader of the token 'kuso setup agent' stored for
// agent in ~/.kuso/agents/<agent>.json, which 'kuso mcp --agent' renews in
// place. It answers "" when the file is unreadable or is for another
// instance than url.
func AgentToken(agent, url string) func() string {
	if !agentNameRE.MatchString(agent) {
		return nil
	}
	return func() string {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		raw, err := os.ReadFile(filepath.Join(home, ".kuso", "agents", agent+".json"))
		if err != nil {
			return ""
		}
		var rec struct {
			URL   string `json:"url"`
			Token string `json:"token"`
		}
		if json.Unmarshal(raw, &rec) != nil || strings.TrimRight(rec.URL, "/") != strings.TrimRight(url, "/") {
			return ""
		}
		return strings.TrimSpace(rec.Token)
	}
}

// loginToken re-reads the CLI login saved for url.
func loginToken(url string) func() string {
	return func() string {
		cli := loadCLIConfig()
		name, _, _ := cli.pickInstance(url)
		return cli.tokenFor(name, url)
	}
}
