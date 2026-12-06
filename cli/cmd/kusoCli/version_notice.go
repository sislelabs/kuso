package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"kuso/cmd/kusoCli/version"
)

// Agents ran a CLI eleven minors behind the server for weeks and never saw
// the new commands. After a command the server answered, say so on stderr,
// at most once a day; KUSO_NO_UPDATE_NOTICE=1 silences it. The version
// comes from the header every answer carries, so it costs no request.

var (
	noticeOut     io.Writer = os.Stderr
	noticeNow               = time.Now
	noticeWorkDir           = os.Getwd
)

var noticeSkip = map[string]bool{"version": true, "mcp": true, "completion": true, "__complete": true, "help": true}

type noticeState struct {
	CLIShown   string `json:"cliShown,omitempty"`
	SkillShown string `json:"skillShown,omitempty"`
}

func noticeStatePath() string { return filepath.Join(homeDir(), ".kuso", "version-notice.json") }

func noticeOutdated(cmd *cobra.Command, args []string) {
	if cmd == nil || noticeSkip[cmd.Name()] || wantsJSON(cmd, args) {
		return
	}
	if v := strings.TrimSpace(os.Getenv("KUSO_NO_UPDATE_NOTICE")); v != "" && v != "0" {
		return
	}
	// Auto-update brings both up to date and reports what it did.
	if autoUpdateOff(args) == "" {
		return
	}
	client := version.GetVersion()
	server := ""
	if api != nil {
		server = api.ServerVersion
	}
	var st noticeState
	if b, err := os.ReadFile(noticeStatePath()); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	today := noticeNow().UTC().Format("2006-01-02")
	changed := false
	if st.CLIShown != today && versionLess(client, server) {
		fmt.Fprintf(noticeOut, "note: kuso CLI %s is older than the server (%s): update with kuso self-update (KUSO_NO_UPDATE_NOTICE=1 hides this)\n",
			client, server)
		st.CLIShown, changed = today, true
	}
	if st.SkillShown != today {
		if dir, skill := projectSkill(); skill != "" && versionLess(skill, client) {
			fmt.Fprintf(noticeOut, "note: the kuso skill in %s is %s, older than this CLI (%s): refresh it with kuso self-update --skills-only\n", dir, skill, client)
			st.SkillShown, changed = today, true
		}
	}
	if changed {
		if b, err := json.Marshal(st); err == nil {
			_ = os.MkdirAll(filepath.Dir(noticeStatePath()), 0o700)
			_ = os.WriteFile(noticeStatePath(), b, 0o600)
		}
	}
}

// projectSkill finds the kuso skill installed in this repo (the dirs
// setup agent and install.sh write), walking up from the working dir, and
// its version line.
func projectSkill() (dir, ver string) {
	wd, err := noticeWorkDir()
	if err != nil {
		return "", ""
	}
	for d := wd; ; d = filepath.Dir(d) {
		for _, c := range agentClients {
			p := filepath.Join(d, c.skillDir)
			b, err := os.ReadFile(filepath.Join(p, "SKILL.md"))
			if err != nil {
				continue
			}
			// A linked skill follows its target, which the refresh leaves alone.
			if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				return "", ""
			}
			if m := skillVersionRE.FindSubmatch(b); m != nil {
				return p, string(m[1])
			}
			return "", ""
		}
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil || filepath.Dir(d) == d {
			return "", ""
		}
	}
}

// versionLess reports a < b for vX.Y.Z versions; anything else (dev
// builds, an empty header) is never less.
func versionLess(a, b string) bool { return semverNewer(b, a) }
