package kusoCli

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"kuso/cmd/kusoCli/version"
)

const skillDir = "../../../skills/kuso"

func skillFiles(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(skillDir, "FILES"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(raw))
}

// install.sh downloads exactly what FILES lists, so a file left out of it
// never reaches a consumer, and the router must mention every reference.
func TestSkillFilesAreComplete(t *testing.T) {
	var onDisk []string
	for _, pat := range []string{"SKILL.md", "references/*.md"} {
		m, _ := filepath.Glob(filepath.Join(skillDir, pat))
		for _, p := range m {
			rel, _ := filepath.Rel(skillDir, p)
			onDisk = append(onDisk, filepath.ToSlash(rel))
		}
	}
	listed := skillFiles(t)
	sort.Strings(onDisk)
	sort.Strings(listed)
	if strings.Join(onDisk, " ") != strings.Join(listed, " ") {
		t.Errorf("skills/kuso/FILES lists %v, on disk %v", listed, onDisk)
	}
	router, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(router) > 20_000 {
		t.Errorf("SKILL.md is %d bytes; it loads on every trigger, keep it under 20000", len(router))
	}
	if !strings.Contains(string(router), "current to **"+version.GetVersion()+"**") {
		t.Errorf("SKILL.md does not say 'current to **%s**', the line release.sh rewrites", version.GetVersion())
	}
	ref := regexp.MustCompile("references/[a-z-]+\\.md")
	for _, f := range listed {
		if f != "SKILL.md" && !strings.Contains(string(router), "`"+f+"`") {
			t.Errorf("SKILL.md never points at %s", f)
		}
		body, err := os.ReadFile(filepath.Join(skillDir, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range ref.FindAllString(string(body), -1) {
			if _, err := os.Stat(filepath.Join(skillDir, r)); err != nil {
				t.Errorf("%s points at %s, which does not exist", f, r)
			}
		}
	}
}

var skillQuotedRe = regexp.MustCompile(`'[^']*'|"[^"]*"`)

var skillFlagRe = regexp.MustCompile(`(^|[\s\[(|])--([a-z][a-z0-9-]*)`)

// Every `kuso …` line in the skill's code blocks must be a real command
// with real flags: agents run these lines as they are.
func TestSkillCommandsExist(t *testing.T) {
	enforceArgContracts(rootCmd)
	checked := 0
	for _, f := range skillFiles(t) {
		body, err := os.ReadFile(filepath.Join(skillDir, f))
		if err != nil {
			t.Fatal(err)
		}
		fenced := false
		lines := strings.Split(string(body), "\n")
		for i := 0; i < len(lines); i++ {
			ln := strings.TrimSpace(lines[i])
			if strings.HasPrefix(ln, "```") {
				fenced = !fenced
				continue
			}
			if !fenced {
				continue
			}
			for strings.HasSuffix(ln, "\\") && i+1 < len(lines) {
				i++
				ln = strings.TrimSuffix(ln, "\\") + " " + strings.TrimSpace(lines[i])
			}
			if at := strings.LastIndex(ln, "| kuso "); at >= 0 {
				ln = ln[at+2:]
			}
			for _, part := range strings.Split(ln, ";  ") {
				if !strings.HasPrefix(part, "kuso ") {
					continue
				}
				checked++
				checkSkillLine(t, f, part)
			}
		}
	}
	if checked < 150 {
		t.Errorf("only %d command lines found; the parser is missing them", checked)
	}
}

func checkSkillLine(t *testing.T, file, line string) {
	t.Helper()
	if at := strings.Index(line, " #"); at >= 0 {
		line = line[:at]
	}
	if at := strings.Index(line, " -- "); at >= 0 {
		line = line[:at]
	}
	line = skillQuotedRe.ReplaceAllString(line, "x")
	words := strings.Fields(line)[1:]
	if words[0] == "version" || words[0] == "completion" {
		return // registered when the CLI starts
	}
	cmds := []*cobra.Command{rootCmd}
	for len(words) > 0 {
		var next []*cobra.Command
		for _, c := range cmds {
			if !c.HasSubCommands() {
				continue
			}
			for _, alt := range strings.Split(words[0], "|") {
				for _, s := range c.Commands() {
					if s.Name() == alt || s.HasAlias(alt) {
						next = append(next, s)
					}
				}
			}
		}
		if len(next) == 0 {
			break
		}
		cmds, words = next, words[1:]
		if len(words) > 0 && words[0] == "/" {
			words = words[1:]
		}
	}
	if cmds[0] == rootCmd {
		if len(words) == 0 || !strings.HasPrefix(words[0], "-") && !strings.HasPrefix(words[0], "<") {
			t.Errorf("%s: no such command: %s", file, line)
		}
		return
	}
	if cmds[0].Annotations[groupOnly] != "" && len(words) > 0 && !strings.HasPrefix(words[0], "-") && !strings.HasPrefix(words[0], "<") {
		t.Errorf("%s: %s has no subcommand %q: %s", file, cmds[0].CommandPath(), words[0], line)
	}
	for _, m := range skillFlagRe.FindAllStringSubmatch(line, -1) {
		ok := m[2] == "help"
		for _, c := range cmds {
			ok = ok || c.Flags().Lookup(m[2]) != nil || c.InheritedFlags().Lookup(m[2]) != nil
		}
		if !ok {
			t.Errorf("%s: %s has no --%s: %s", file, cmds[0].CommandPath(), m[2], line)
		}
	}
}

// linkOutOfSkill makes skill's SKILL.md, .installed and references/a.md lead to a file
// outside it, as a repo's own links could, and returns that file.
func linkOutOfSkill(t *testing.T, skill string) string {
	t.Helper()
	outside := filepath.Join(t.TempDir(), "a.md")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(skill, 0o755); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"SKILL.md": outside, ".installed": outside, "references": filepath.Dir(outside)} {
		if err := os.Symlink(to, filepath.Join(skill, link)); err != nil {
			t.Fatal(err)
		}
	}
	return outside
}

// install.sh against a fake raw.githubusercontent.com: curl is a stub that
// serves files from a directory.
func TestSkillInstall(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	script, err := filepath.Abs(filepath.Join(skillDir, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// One curl for every run: macOS assesses each new executable.
	bin := t.TempDir()
	curl := "#!/bin/sh\nwhile [ $# -gt 0 ]; do case \"$1\" in -o) out=\"$2\"; shift ;; http*) url=\"$1\" ;; esac; shift; done\n" +
		"f=\"$HOME/raw/${url#*/skills/kuso/}\"\n[ -f \"$f\" ] || exit 22\ncp \"$f\" \"$out\"\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	install := func(t *testing.T, project string, files map[string]string, env ...string) (string, error) {
		t.Helper()
		stub := t.TempDir()
		for name, body := range files {
			p := filepath.Join(stub, "raw", name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(bash, script)
		cmd.Dir = project
		cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + stub, "KUSO_SKILL_REF=v9.9.9"}, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	read := func(project, name string) string {
		b, _ := os.ReadFile(filepath.Join(project, ".claude/skills/kuso", name))
		return string(b)
	}
	project := t.TempDir()
	outside := linkOutOfSkill(t, filepath.Join(project, ".claude/skills/kuso"))
	full := map[string]string{"SKILL.md": "see references/a.md", "FILES": "SKILL.md\nreferences/a.md\nreferences/b.md\n", "references/a.md": "A", "references/b.md": "B"}
	if out, err := install(t, project, full); err != nil || read(project, "references/b.md") != "B" {
		t.Fatalf("%v\n%s", err, out)
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Errorf("wrote through a link in the repo: %q", b)
	}
	// A failed download leaves the installed skill alone.
	if out, err := install(t, project, map[string]string{"SKILL.md": "new, see references/a.md", "FILES": full["FILES"], "references/a.md": "A2"}); err == nil || read(project, "SKILL.md") != full["SKILL.md"] || read(project, "references/a.md") != "A" {
		t.Errorf("partial download: err=%v\n%s", err, out)
	}
	if out, err := install(t, project, map[string]string{"SKILL.md": "see references/a.md"}); err == nil {
		t.Errorf("FILES missing from a split skill must fail:\n%s", out)
	}
	if out, err := install(t, project, map[string]string{"SKILL.md": "x", "FILES": "references/../../evil.md\n", "references/../../evil.md": "x"}); err == nil {
		t.Errorf("a path outside references/ must fail:\n%s", out)
	}
	// A renamed reference doesn't linger, the user's own file does, and a
	// release from before the split is one file.
	note := filepath.Join(project, ".claude/skills/kuso/references/my-notes.md")
	if err := os.WriteFile(note, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := install(t, project, map[string]string{"SKILL.md": "old single file"}); err != nil || read(project, "SKILL.md") != "old single file" || read(project, "references/a.md") != "" || read(project, "references/my-notes.md") != "mine" {
		t.Errorf("single-file release: err=%v\n%s", err, out)
	}
}
