package kusoCli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Copies of the kuso skill live in app repos, written by `kuso setup agent`
// or skills/kuso/install.sh, and go stale when the CLI moves on: agents
// then read about flags and commands their CLI no longer has, or miss new
// ones. refreshSkills reinstalls every copy older than this CLI.

const skillDirsFile = "skill-dirs.json"

// skillVersionRE matches the line release.sh keeps current in SKILL.md.
var skillVersionRE = regexp.MustCompile(`current to \*\*(v[0-9]+\.[0-9]+\.[0-9]+)\*\*`)

type skillOutcome struct {
	dir, from, to string
	refreshed     bool
	skipped       string
	err           error
}

func (o skillOutcome) line() string {
	switch {
	case o.err != nil:
		return fmt.Sprintf("kuso skill in %s: %v", o.dir, o.err)
	case o.skipped != "":
		return fmt.Sprintf("kuso skill in %s: %s", o.dir, o.skipped)
	case o.refreshed:
		return fmt.Sprintf("refreshed the kuso skill in %s (%s → %s); commit it if it's tracked", o.dir, o.from, o.to)
	}
	return fmt.Sprintf("the kuso skill in %s is current (%s)", o.dir, o.from)
}

func printSkillRefresh(w io.Writer, outcomes []skillOutcome) error {
	if len(outcomes) == 0 {
		fmt.Fprintln(w, "no kuso skill found: none recorded by 'kuso setup agent', and none in this repo")
		return nil
	}
	failed := 0
	for _, o := range outcomes {
		fmt.Fprintln(w, o.line())
		if o.err != nil {
			failed++
		}
	}
	if failed > 0 {
		return &exitError{msg: fmt.Sprintf("%d kuso skill dir(s) could not be refreshed", failed), code: 1}
	}
	return nil
}

// refreshSkills reinstalls the kuso skill in every known dir whose copy is
// older than this CLI. It reports the dirs it left alone too.
func refreshSkills(manual bool) []skillOutcome {
	cur := cliVersion()
	if !releaseTagRE.MatchString(cur) {
		if manual {
			return []skillOutcome{{dir: "-", err: fmt.Errorf("this CLI (%s) isn't a release, so there is no skill version to match", cur)}}
		}
		return nil
	}
	recorded := recordedSkillDirs()
	var keep []string
	seen := map[string]bool{}
	var out []skillOutcome
	for _, dir := range append(append([]string{}, recorded...), repoSkillDirs()...) {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		if !isKusoSkill(dir) {
			continue
		}
		if contains(recorded, dir) {
			keep = append(keep, dir)
		}
		// A linked skill dir belongs to wherever it points (often another
		// repo's checkout); rewriting it through the link edits that tree.
		if fi, err := os.Lstat(dir); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			if manual {
				target, _ := os.Readlink(dir)
				out = append(out, skillOutcome{dir: dir, skipped: fmt.Sprintf("left alone: it is a link to %s; update the skill there", target)})
			}
			continue
		}
		have := installedSkillVersion(dir)
		if have == "" {
			if manual {
				out = append(out, skillOutcome{dir: dir, err: fmt.Errorf("can't tell which version it is (no .installed ref, no version line); rerun 'kuso setup agent' there")})
			}
			continue
		}
		if !semverNewer(cur, have) {
			if manual {
				out = append(out, skillOutcome{dir: dir, from: have})
			}
			continue
		}
		ref, err := installSkill(dir)
		out = append(out, skillOutcome{dir: dir, from: have, to: ref, refreshed: err == nil, err: err})
	}
	if len(keep) != len(recorded) {
		_ = writeSkillDirs(keep)
	}
	return out
}

// recordSkillDir remembers a dir `kuso setup agent` installed the skill
// into, so later CLI updates refresh it wherever kuso is run from.
func recordSkillDir(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	dirs := recordedSkillDirs()
	if contains(dirs, abs) {
		return nil
	}
	return writeSkillDirs(append(dirs, abs))
}

func recordedSkillDirs() []string {
	d := kusoDir()
	if d == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(d, skillDirsFile))
	if err != nil {
		return nil
	}
	var dirs []string
	if json.Unmarshal(b, &dirs) != nil {
		return nil
	}
	out := dirs[:0]
	for _, p := range dirs {
		if filepath.IsAbs(p) {
			out = append(out, filepath.Clean(p))
		}
	}
	return out
}

func writeSkillDirs(dirs []string) error {
	d := kusoDir()
	if d == "" {
		return fmt.Errorf("no home directory")
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	sort.Strings(dirs)
	b, err := json.MarshalIndent(dirs, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(d, "."+skillDirsFile+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(d, skillDirsFile))
}

// repoSkillDirs are the agent skill dirs at the git root of the working
// directory.
func repoSkillDirs() []string {
	wd, err := os.Getwd()
	if err != nil {
		return nil
	}
	root := gitRoot(wd)
	if root == "" {
		return nil
	}
	var out []string
	for _, c := range agentClients {
		out = append(out, filepath.Join(root, filepath.FromSlash(c.skillDir)))
	}
	sort.Strings(out)
	return out
}

func gitRoot(dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// isKusoSkill reports whether dir holds the kuso skill: a SKILL.md whose
// front matter says name: kuso. Nothing else is ever touched.
func isKusoSkill(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return false
	}
	for sc.Scan() {
		ln := strings.TrimSpace(sc.Text())
		if ln == "---" {
			return false
		}
		if k, v, ok := strings.Cut(ln, ":"); ok && strings.TrimSpace(k) == "name" {
			return strings.Trim(strings.TrimSpace(v), `"'`) == "kuso"
		}
	}
	return false
}

// installedSkillVersion is the release a copy came from: the ref in the
// .installed stamp both installers write, else (a copy from main, or one
// without a stamp) SKILL.md's "current to **vX.Y.Z**" line.
func installedSkillVersion(dir string) string {
	if b, err := os.ReadFile(filepath.Join(dir, ".installed")); err == nil {
		for _, ln := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(ln), "ref:"); ok && releaseTagRE.MatchString(strings.TrimSpace(v)) {
				return strings.TrimSpace(v)
			}
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return ""
	}
	if m := skillVersionRE.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}
