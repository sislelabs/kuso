//go:build !windows

package kusoCli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

var pullVars = []kusoApi.ResolvedEnvVar{
	{Name: "PLAIN", Value: "postgres://u:p@h:5432/d?a=b&c=d"},
	{Name: "HASH", Value: "a #b"},
	{Name: "MULTI", Value: "-----BEGIN-----\nx y\n-----END-----\n"},
	{Name: "QUOTE", Value: "it's"},
	{Name: "MESSY", Value: "it's \"$HOME\" `id` \\n"},
	{Name: "SUBST", Value: "$(touch /tmp/kuso-pwned) `id`"},
	{Name: "EMPTY", Value: ""},
}

// The shell format is meant for eval, so a value must never run.
func TestWriteShellEnv_RoundTripsThroughShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	vars := append([]kusoApi.ResolvedEnvVar{
		{Name: "BAD-NAME; id", Value: "x"}, {Name: "PATH", Value: "/app/bin", Exec: true},
	}, pullVars...)
	var buf bytes.Buffer
	if err := writeShellEnv(&buf, &kusoApi.ResolvedEnv{Vars: vars}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "BAD-NAME") || strings.Contains(buf.String(), "PATH=") {
		t.Errorf("unsafe names written:\n%s", buf.String())
	}
	for _, v := range pullVars {
		out, err := exec.Command(sh, "-c", buf.String()+"printf '%s' \"$"+v.Name+"\"").Output()
		if err != nil || string(out) != v.Value {
			t.Errorf("%s: got %q, want %q (%v)", v.Name, out, v.Value, err)
		}
	}
}

// Reading production values isn't destructive; the refusal says what the
// gate is and how to pass it.
func TestCheckLocalProductionNamesTheGate(t *testing.T) {
	orig := stdinIsTTYFn
	stdinIsTTYFn = func() bool { return false }
	t.Cleanup(func() { stdinIsTTYFn = orig })
	err := checkLocalProduction(&kusoApi.ResolvedEnv{Name: "production", Production: true}, resolveOpts{production: true})
	if err == nil || strings.Contains(err.Error(), "destructive") || !strings.Contains(err.Error(), "production values") || !strings.Contains(err.Error(), "--yes") {
		t.Errorf("err = %v", err)
	}
	if err := checkLocalProduction(&kusoApi.ResolvedEnv{Name: "production", Production: true}, resolveOpts{production: true, yes: true}); err != nil {
		t.Errorf("with --yes: %v", err)
	}
	// Without --production and without a terminal, name both flags: the
	// confirmation --production leads to would refuse next.
	err = checkLocalProduction(&kusoApi.ResolvedEnv{Name: "production", Production: true}, resolveOpts{})
	if err == nil || !strings.Contains(err.Error(), "--production --yes") {
		t.Errorf("no --production, no terminal: %v", err)
	}
}

// The hint after a production pull must be a command kuso dev accepts.
func TestDevCommandAfterPull(t *testing.T) {
	for _, c := range []struct {
		env             kusoApi.ResolvedEnv
		production, yes bool
		want            string
	}{
		{kusoApi.ResolvedEnv{Name: "production", Production: true}, true, true, "kuso dev shop api --production --yes -- <command>"},
		{kusoApi.ResolvedEnv{Name: "production", Production: true}, true, false, "kuso dev shop api --production -- <command>"},
		{kusoApi.ResolvedEnv{Name: "staging"}, false, false, "kuso dev shop api --env staging -- <command>"},
		{kusoApi.ResolvedEnv{Name: "staging"}, true, true, "kuso dev shop api --env staging --production --yes -- <command>"},
	} {
		if got := devCommand("shop", "api", &c.env, c.production, c.yes); got != c.want {
			t.Errorf("devCommand(%s, %t, %t) = %q, want %q", c.env.Name, c.production, c.yes, got, c.want)
		}
	}
}

func TestDotenvValue(t *testing.T) {
	for _, c := range [][2]string{
		{"postgres://u:p@h:5432/d?a=b", "postgres://u:p@h:5432/d?a=b"},
		{"a #b", "'a #b'"},
		{"line1\nline2", "'line1\nline2'"},
		{"a$b", "'a$b'"},
		{"it's", `"it's"`},
		{"it's \"q\"\n", `"it's \"q\"` + "\n" + `"`},
		{"`it's` \"q\"", `"\` + "`it's\\` " + `\"q\""`},
		{"a&b", "'a&b'"},
		{"", ""},
	} {
		if got := dotenvValue(c[0]); got != c[1] {
			t.Errorf("%q: got %s, want %s", c[0], got, c[1])
		}
	}
}

// Sourcing a pulled file sets every value and runs none of them, and Node
// reads back each one the command doesn't warn about.
func TestDotenvIsSafeToSource(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	run := "touch " + marker
	values := []string{
		"it's `" + run + "`", "`" + run + "`", "it's $(" + run + ")", "x&" + run, "x;" + run, "it's \"; " + run + "; \"",
		`it's \`, `it's \"; ` + run + `; \"`, "=ls", "x:=ls", "~root", "~", "a\nb's\n$HOME", "it's !x", `C:\dir\`, `a\\b`, "#x", "a #b", "é'ü", "*", "a=b==",
	}
	env := &kusoApi.ResolvedEnv{Vars: []kusoApi.ResolvedEnvVar{{Name: "X`" + run + "`", Value: "v"}}}
	for i, v := range values {
		env.Vars = append(env.Vars, kusoApi.ResolvedEnvVar{Name: fmt.Sprintf("V%d", i), Value: v})
	}
	file := filepath.Join(t.TempDir(), "env")
	var b strings.Builder
	if err := writeDotenv(&b, env); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, sh := range []string{"sh", "dash", "bash", "zsh"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		var print strings.Builder
		for i := range values {
			fmt.Fprintf(&print, `; printf '%%s\0' "$V%d"`, i)
		}
		out, err := exec.Command(sh, "-c", ". "+file+print.String()).CombinedOutput()
		if got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"); err != nil || !slices.Equal(got, values) {
			t.Errorf("%s: %v\n got %q\nwant %q", sh, err, got, values)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%s ran a value", sh)
		}
	}
	if _, err := exec.LookPath("node"); err != nil {
		return
	}
	for _, v := range values {
		if dotenvMisread(v) {
			continue
		}
		js := `process.stdout.write(require("util").parseEnv(process.argv[1]).V)`
		if out, err := exec.Command("node", "-e", js, "V="+dotenvValue(v)+"\nW='x'\n").Output(); err != nil || string(out) != v {
			t.Errorf("node read %q as %q (%v)", v, out, err)
		}
	}
}

func TestEnvPull_File(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	// A pre-push hook exports GIT_DIR; these commands must see the temp repo.
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	f := newFakeKuso(t)
	f.resolved["staging"] = kusoApi.ResolvedEnv{Name: "staging", Vars: pullVars}
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	path := filepath.Join(dir, ".env.local")
	pull := func(extra ...string) error {
		_, err := runRoot(t, append([]string{"env", "pull", "p", "web", "--env", "staging", "-o", path, "--force=false"}, extra...)...)
		return err
	}

	if err := pull(); err == nil || !strings.Contains(err.Error(), ".gitignore") {
		t.Fatalf("unignored file: %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("file written anyway")
	}
	if f.reads.Load() != 0 {
		t.Error("values were read before the file check")
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".env*\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pull(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", st.Mode(), err)
	}
	b, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(b), envPullHeader) || !strings.Contains(string(b), "\nHASH='a #b'\n") {
		t.Errorf("content:\n%s", b)
	}
	// Its own file may be refreshed, tightening a loosened mode.
	_ = os.Chmod(path, 0o644)
	if err := pull(); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode after refresh: %v", st.Mode())
	}
	// A hand-written file is kept.
	_ = os.WriteFile(path, []byte("MINE=1\n"), 0o600)
	if err := pull(); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("hand-written file: %v", err)
	}
	// A symlink is replaced, not written through.
	target := filepath.Join(t.TempDir(), "target")
	_ = os.WriteFile(target, []byte("keep"), 0o644)
	_ = os.Remove(path)
	_ = os.Symlink(target, path)
	if err := pull("--force"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Errorf("wrote through the symlink: %q", b)
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".env.local.*"))
	if len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
	if err := func() error {
		_, err := runRoot(t, "env", "pull", "p", "web", "--env", "staging", "-o", "yaml")
		return err
	}(); err == nil {
		t.Error("-o yaml should be refused")
	}
}
