package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

func noticeOutdated(cmd *cobra.Command, args []string, apiURL string) {
	if cmd == nil || noticeSkip[cmd.Name()] || wantsJSON(cmd, args) {
		return
	}
	if v := strings.TrimSpace(os.Getenv("KUSO_NO_UPDATE_NOTICE")); v != "" && v != "0" {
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
		fmt.Fprintf(noticeOut, "note: kuso CLI %s is older than the server (%s): update with curl -fsSL %s/install-cli.sh | sh (KUSO_NO_UPDATE_NOTICE=1 hides this)\n",
			client, server, strings.TrimRight(apiURL, "/"))
		st.CLIShown, changed = today, true
	}
	if st.SkillShown != today {
		if dir, skill := projectSkill(); skill != "" && versionLess(skill, client) {
			fmt.Fprintf(noticeOut, "note: the kuso skill in %s is %s, older than this CLI (%s): refresh it with %s\n", dir, skill, client, skillRefreshCommand(dir))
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

var skillVersionRE = regexp.MustCompile(`current to \*\*(v[0-9][0-9.]*)\*\*`)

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

// skillRefreshCommand is setup agent when it put the skill there (its
// .installed stamp), else the installer that did.
func skillRefreshCommand(skillDir string) string {
	if _, err := os.Stat(filepath.Join(skillDir, ".installed")); err != nil {
		return "curl -fsSL https://raw.githubusercontent.com/sislelabs/kuso/main/skills/kuso/install.sh | bash"
	}
	repo := filepath.Dir(filepath.Dir(filepath.Dir(skillDir)))
	if manifestProject(repo) == "" {
		return "kuso setup agent --project <project>"
	}
	return "kuso setup agent"
}

// versionLess reports a < b for vX.Y.Z versions; anything else (dev
// builds, an empty header) is never less.
func versionLess(a, b string) bool {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	if !okA || !okB {
		return false
	}
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return false
}

func parseSemver(v string) ([3]int, bool) {
	var out [3]int
	v, _, _ = strings.Cut(strings.TrimPrefix(strings.TrimSpace(v), "v"), "-")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
