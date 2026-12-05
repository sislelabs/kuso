package kusoCli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// A repo `kuso setup agent` ran in gets the agent's token for every kuso
// command run inside it, so a coding agent that drives the CLI is held to
// the same narrow scope as its MCP server. The repo is recorded in the
// agent's file under ~/.kuso/agents; nothing is written into the repo.

// asMeEnv makes one command run on the person's own login inside such a repo.
const asMeEnv = "KUSO_AS_ME"

// repoAgent is the agent whose token this run uses, nil when it uses
// KUSO_TOKEN or the saved login.
var repoAgent *agentRecord

// shadowedAgent is the repo's agent when KUSO_AS_ME set it aside.
var shadowedAgent *agentRecord

// workingDir is os.Getwd, replaced in tests.
var workingDir = os.Getwd

// personalCommands always run on the person's login: they mint, replace or
// drop logins and tokens, which no agent token may do.
var personalCommands = map[string]bool{
	"setup": true, "login": true, "logout": true, "token": true, "mcp": true,
	"completion": true, "help": true, "__complete": true, "__completeNoDesc": true,
}

// pickRepoAgent sets repoAgent for a run of cmd against apiURL.
func pickRepoAgent(cmd *cobra.Command, apiURL string) {
	repoAgent, shadowedAgent = nil, nil
	if _, set := os.LookupEnv("KUSO_TOKEN"); set || cmd == nil || personalCommands[topCommand(cmd).Name()] {
		return
	}
	rec := agentForDir(apiURL)
	if rec == nil {
		return
	}
	if v := strings.TrimSpace(os.Getenv(asMeEnv)); v != "" && v != "0" && !strings.EqualFold(v, "false") {
		shadowedAgent = rec
		return
	}
	renewAgent(rec)
	repoAgent = rec
}

func topCommand(c *cobra.Command) *cobra.Command {
	for c.HasParent() && c.Parent().HasParent() {
		c = c.Parent()
	}
	return c
}

// agentForDir is the agent set up for the repo holding the working
// directory on apiURL's instance. The deepest repo wins; between agents of
// one repo, the one for the client running this command, then by name.
func agentForDir(apiURL string) *agentRecord {
	cwd, err := workingDir()
	if err != nil || apiURL == "" {
		return nil
	}
	cwd = realPath(cwd)
	paths, _ := filepath.Glob(filepath.Join(homeDir(), ".kuso", "agents", "*.json"))
	var best *agentRecord
	bestDepth := -1
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var r agentRecord
		if json.Unmarshal(b, &r) != nil || r.Token == "" || !agentNameRE.MatchString(r.Name) ||
			strings.TrimRight(r.URL, "/") != strings.TrimRight(apiURL, "/") {
			continue
		}
		for _, d := range r.Dirs {
			if !within(cwd, realPath(d)) {
				continue
			}
			depth := len(d)
			if depth > bestDepth || depth == bestDepth && preferAgent(r, *best) {
				best, bestDepth = &r, depth
			}
		}
	}
	return best
}

func preferAgent(a, b agentRecord) bool {
	if c := runningClient(); c != "" && (a.Client == c) != (b.Client == c) {
		return a.Client == c
	}
	return a.Name < b.Name
}

// runningClient is the coding agent this process runs under, from the
// variables each sets for its shell commands.
func runningClient() string {
	switch {
	case os.Getenv("CLAUDECODE") != "":
		return "claude-code"
	case os.Getenv("CURSOR_AGENT") != "" || os.Getenv("CURSOR_TRACE_ID") != "":
		return "cursor"
	case os.Getenv("CODEX_SANDBOX") != "" || os.Getenv("CODEX_THREAD_ID") != "":
		return "codex"
	}
	return ""
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// repoRoot is the git work tree holding dir, or dir outside one.
func repoRoot(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// addAgentDir records that the agent is the CLI's identity in dir.
func addAgentDir(rec *agentRecord, dir string) bool {
	if slices.Contains(rec.Dirs, dir) {
		return false
	}
	rec.Dirs = append(rec.Dirs, dir)
	return true
}

// identityLine says which identity this run uses and why.
func identityLine() string {
	switch {
	case repoAgent != nil:
		return "agent " + repoAgent.Name + "'s token, because this repo was set up with 'kuso setup agent' (" +
			repoAgent.scope() + "); " + asMeEnv + "=1 runs a command as you"
	case os.Getenv("KUSO_TOKEN") != "":
		return "the token in KUSO_TOKEN"
	}
	who := "your saved login"
	if _, inst := resolveSavedToken(); inst != "" {
		who += " on " + inst
	}
	if shadowedAgent != nil {
		who += " (" + asMeEnv + " is set; this repo's agent is " + shadowedAgent.Name + ")"
	}
	return who
}

// agentRefusalHint follows an error the agent's scope caused.
func agentRefusalHint(msg string) string {
	if repoAgent == nil || strings.Contains(msg, "kuso setup agent") || !regexp.MustCompile(`(?i)scope|unauthorized|forbidden|production|\b40[13]\b`).MatchString(msg) {
		return ""
	}
	hint := "this repo runs kuso as agent " + repoAgent.Name + " (" + repoAgent.scope() + ")"
	again := "kuso setup agent --project " + repoAgent.Project + " --client " + repoAgent.Client
	switch {
	case strings.Contains(msg, "owner"):
		// The person behind the token lacks the role; another agent of
		// theirs wouldn't have it either.
		return hint + "; an agent never has more than the person who set it up, so someone with that role on " + repoAgent.Project + " runs 'kuso setup agent' here instead"
	case repoAgent.Access == "read":
		return hint + "; for an agent that also changes non-production environments and still reads production, a person runs: " + again
	case len(repoAgent.Environments) > 0 && !repoAgent.ReadProduction:
		return hint + "; for one that also reads production (status, logs, errors, crash reports), a person runs: " + again
	}
	return hint + "; changing production, its variable values and its data stay with a person"
}
