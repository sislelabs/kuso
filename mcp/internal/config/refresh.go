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

// agentRecord is the part of ~/.kuso/agents/<agent>.json kuso-mcp reads.
type agentRecord struct {
	URL            string   `json:"url"`
	Token          string   `json:"token"`
	Client         string   `json:"client"`
	Project        string   `json:"project"`
	Access         string   `json:"access"`
	Environments   []string `json:"environments"`
	ReadProduction bool     `json:"readProduction"`
}

// readAgent reads the record 'kuso setup agent' stored for agent; ok is
// false when it is unreadable or is for another instance than url.
func readAgent(agent, url string) (agentRecord, bool) {
	var rec agentRecord
	home, err := os.UserHomeDir()
	if err != nil {
		return rec, false
	}
	raw, err := os.ReadFile(filepath.Join(home, ".kuso", "agents", agent+".json"))
	if err != nil {
		return rec, false
	}
	if json.Unmarshal(raw, &rec) != nil || strings.TrimRight(rec.URL, "/") != strings.TrimRight(url, "/") {
		return rec, false
	}
	return rec, true
}

// AgentToken returns a reader of the token 'kuso setup agent' stored for
// agent in ~/.kuso/agents/<agent>.json, which 'kuso mcp --agent' renews in
// place. It answers "" when the file is unreadable or is for another
// instance than url.
func AgentToken(agent, url string) func() string {
	if !agentNameRE.MatchString(agent) {
		return nil
	}
	return func() string {
		rec, _ := readAgent(agent, url)
		return strings.TrimSpace(rec.Token)
	}
}

// agentReauth says how a person mints agent a new token, mirroring the
// CLI's setupAgentAgain: an agent can't log in.
func agentReauth(agent, url string) string {
	if !agentNameRE.MatchString(agent) {
		return ""
	}
	rec, ok := readAgent(agent, url)
	if !ok || rec.Project == "" || rec.Client == "" {
		return "agent " + agent + "'s token was revoked or has expired; a person mints it a new one with `kuso setup agent` in its repo"
	}
	cmd := "kuso setup agent --project " + rec.Project + " --client " + rec.Client
	switch {
	case len(rec.Environments) == 0 && rec.Access == "read":
		cmd += " --env production"
	case len(rec.Environments) > 0 && !(len(rec.Environments) == 1 && rec.Environments[0] == "non-production" && rec.ReadProduction):
		cmd += " --env " + strings.Join(rec.Environments, ",")
	}
	if rec.Access != "" && rec.Access != "full" {
		cmd += " --access " + rec.Access
	}
	return "agent " + agent + "'s token was revoked or has expired; a person mints it a new one with `" + cmd + "` in its repo"
}

// loginToken re-reads the CLI login saved for url.
func loginToken(url string) func() string {
	return func() string {
		cli := loadCLIConfig()
		name, _, _ := cli.pickInstance(url)
		return cli.tokenFor(name, url)
	}
}
