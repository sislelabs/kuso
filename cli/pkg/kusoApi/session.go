package kusoApi

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// SessionFromEnv is the agent session label the CLI sends: $KUSO_SESSION,
// or one derived when a coding agent runs the CLI, so `kuso session undo`
// works without the agent exporting anything. KUSO_SESSION=none sends none.
//
// The derived label must stay the same across every command of one agent
// conversation, while each command runs in a fresh shell, in whatever
// directory: "<agent>:<conversation>" with the agent's own conversation id
// when it exports one (Claude Code's CLAUDE_CODE_SESSION_ID), else
// "<agent>:<repo>.<id>" with the agent's process id (CLAUDE_PID, or the
// parent of the CLI's shell), else the day and a random part. Labels
// recorded before carry the repo with a conversation id too; they still
// list, show and undo as they were.
func SessionFromEnv(getenv func(string) string, cwd string) string {
	switch s := strings.TrimSpace(getenv("KUSO_SESSION")); s {
	case "none":
		return ""
	case "":
	default:
		return s
	}
	agent := detectAgent(getenv)
	if agent == "" {
		return ""
	}
	conv := getenv("CLAUDE_CODE_SESSION_ID")
	if conv == "" {
		conv = getenv("CODEX_THREAD_ID")
	}
	if len(conv) > 12 {
		conv = conv[:12]
	}
	// A conversation id alone is the session: the agent's commands run in
	// more than one directory, and the repo in the label split it.
	if conv = labelPart(conv); conv != "" {
		return agent + ":" + conv
	}
	conv = getenv("CLAUDE_PID")
	if conv == "" {
		if pp := getppid(); pp > 1 {
			conv = "p" + strconv.Itoa(pp)
		} else {
			// Nothing ties this command to the others of its conversation,
			// and the day alone is the same label for everyone on it.
			b := make([]byte, 3)
			_, _ = rand.Read(b)
			conv = time.Now().UTC().Format("20060102") + "-" + hex.EncodeToString(b)
		}
	}
	id := labelPart(repoName(cwd)) + "." + labelPart(conv)
	if len(id) > 64 {
		id = id[len(id)-64:]
	}
	return agent + ":" + strings.TrimLeft(id, ".")
}

var getppid = os.Getppid

// detectAgent names the coding agent running the CLI, "" for a person.
func detectAgent(getenv func(string) string) string {
	switch {
	case getenv("CLAUDECODE") == "1":
		return "claude-code"
	case getenv("CURSOR_AGENT") != "":
		return "cursor"
	case getenv("CODEX_SANDBOX") != "" || getenv("CODEX_THREAD_ID") != "":
		return "codex"
	}
	// AI_AGENT is "<name>_<version>_<kind>", as Claude Code sets it.
	name, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(getenv("AI_AGENT"))), "_")
	name = agentNameRE.ReplaceAllString(name, "-")
	if len(name) > 40 {
		name = name[:40]
	}
	return strings.Trim(name, "-._")
}

var (
	agentNameRE = regexp.MustCompile(`[^a-z0-9._-]`)
	labelPartRE = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
)

func labelPart(s string) string {
	return strings.Trim(labelPartRE.ReplaceAllString(s, "-"), "-")
}

// repoName is the base name of the git checkout holding dir, else of dir.
func repoName(dir string) string {
	for d := dir; d != ""; {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return filepath.Base(d)
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return filepath.Base(dir)
}
