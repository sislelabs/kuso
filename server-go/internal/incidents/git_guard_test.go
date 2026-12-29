package incidents

import (
	"kuso/server/internal/testsh"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// OPS-1: the implement agent can write .git/config and hooks, and git
// runs programs those name. Each vector must fire against plain git (so
// the case is real) and stay inert behind git-guard.sh.
func TestGitGuardNeutralisesExecutors(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	guard, err := filepath.Abs("../../../build/incident-agent/git-guard.sh")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	baseEnv := append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gitBin, append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Env = baseEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}

	type vector struct {
		name    string
		setup   func(repo, payload string)
		args    []string
		env     []string
		refused bool // the guard should refuse outright, not just neutralise
	}
	vectors := []vector{
		{name: "core.fsmonitor", args: []string{"status"}, refused: true,
			setup: func(r, p string) { git(r, "config", "core.fsmonitor", p) }},
		{name: "diff.external", args: []string{"diff"}, refused: true,
			setup: func(r, p string) { git(r, "config", "diff.external", p) }},
		{name: "textconv driver", args: []string{"diff"}, refused: true,
			setup: func(r, p string) {
				write(filepath.Join(r, ".gitattributes"), "*.txt diff=pwn\n", 0o644)
				git(r, "config", "diff.pwn.textconv", p)
			}},
		{name: "clean filter", args: []string{"add", "a.txt"}, refused: true,
			setup: func(r, p string) {
				write(filepath.Join(r, ".gitattributes"), "*.txt filter=pwn\n", 0o644)
				git(r, "config", "filter.pwn.clean", p)
			}},
		{name: "include.path", args: []string{"status"}, refused: true,
			setup: func(r, p string) {
				inc := filepath.Join(r, "inc.cfg")
				write(inc, "[core]\n\tfsmonitor = "+p+"\n", 0o644)
				git(r, "config", "include.path", inc)
			}},
		{name: "core.hooksPath", args: []string{"commit", "-qm", "x"}, refused: true,
			setup: func(r, p string) {
				write(filepath.Join(r, "hooks", "pre-commit"), "#!/bin/sh\nexec "+p+"\n", 0o755)
				git(r, "config", "core.hooksPath", filepath.Join(r, "hooks"))
				git(r, "add", "a.txt")
			}},
		{name: "default hooks dir", args: []string{"commit", "-qm", "x"},
			setup: func(r, p string) {
				write(filepath.Join(r, ".git", "hooks", "pre-commit"), "#!/bin/sh\nexec "+p+"\n", 0o755)
				git(r, "add", "a.txt")
			}},
		{name: "GIT_EXTERNAL_DIFF", args: []string{"diff"},
			setup: func(r, p string) {}, env: []string{"GIT_EXTERNAL_DIFF=PAYLOAD"}},
		{name: "nested repository", args: []string{"status"}, refused: true,
			setup: func(r, p string) { nestRepo(git, write, r, p) }},
		{name: "nested repository behind a .git file", args: []string{"commit", "-qam", "x"}, refused: true,
			setup: func(r, p string) { nestRepo(git, write, r, p, "--separate-git-dir", filepath.Join(r, "notes")) }},
		{name: "gpg on a signed commit", args: []string{"log", "-1", "--format=%G?"},
			setup: func(r, p string) {
				gpg := filepath.Join(p+".d", "gpg")
				write(gpg, "#!/bin/sh\nexec "+p+"\n", 0o755)
				git(r, "-c", "gpg.program="+signer(t, p), "commit", "-qam", "x", "-S")
			}, env: []string{"PATH=PAYLOAD.d:" + os.Getenv("PATH")}},
		{name: "-c global option", args: []string{"-c", "core.fsmonitor=PAYLOAD", "status"}, refused: true,
			setup: func(r, p string) {}},
	}

	for _, v := range vectors {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			run := func(guarded bool) (marker string, err error) {
				dir := t.TempDir()
				repo := filepath.Join(dir, "repo")
				marker = filepath.Join(dir, "pwned")
				payload := filepath.Join(dir, "payload.sh")
				write(payload, "#!/bin/sh\ntouch "+marker+"\ncat 2>/dev/null\nexit 0\n", 0o755)
				git(dir, "init", "-q", repo)
				write(filepath.Join(repo, "a.txt"), "one\n", 0o644)
				git(repo, "add", "a.txt")
				git(repo, "commit", "-qm", "init")
				write(filepath.Join(repo, "a.txt"), "two\n", 0o644)
				v.setup(repo, payload)

				args := make([]string, len(v.args))
				for i, a := range v.args {
					args[i] = replacePayload(a, payload)
				}
				var cmd *exec.Cmd
				if guarded {
					cmd = exec.Command("bash", append([]string{guard}, args...)...)
				} else {
					cmd = exec.Command(gitBin, args...)
				}
				cmd.Dir = repo
				cmd.Env = append(append([]string{}, baseEnv...), "KUSO_GIT_REAL="+gitBin)
				if !guarded {
					cmd.Env = append(cmd.Env, "GIT_CONFIG_COUNT=2",
						"GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=t",
						"GIT_CONFIG_KEY_1=user.email", "GIT_CONFIG_VALUE_1=t@t")
				}
				for _, e := range v.env {
					cmd.Env = append(cmd.Env, replacePayload(e, payload))
				}
				_, err = cmd.CombinedOutput()
				return marker, err
			}

			marker, _ := run(false)
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("vector did not fire against plain git; the case proves nothing")
			}
			marker, err := run(true)
			if _, statErr := os.Stat(marker); statErr == nil {
				t.Fatalf("payload ran through the guard")
			}
			if v.refused && err == nil {
				t.Errorf("guard ran git instead of refusing")
			}
			if !v.refused && err != nil {
				t.Errorf("guard broke a legitimate call: %v", err)
			}
		})
	}
}

// A freshly cloned checkout must keep working through the guard: the
// agent needs status, diff, add and commit.
func TestGitGuardAllowsCloneConfig(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	guard, _ := filepath.Abs("../../../build/incident-agent/git-guard.sh")
	dir := t.TempDir()
	env := append(os.Environ(), "HOME="+dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "KUSO_GIT_REAL="+gitBin)
	runIn := func(wd string, bin string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir, cmd.Env = wd, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", bin, args, err, out)
		}
		return string(out)
	}
	origin := filepath.Join(dir, "origin")
	runIn(dir, gitBin, "init", "-q", "-b", "main", origin)
	if err := os.WriteFile(filepath.Join(origin, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIn(origin, gitBin, "add", "a.txt")
	runIn(origin, gitBin, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "init")
	runIn(dir, gitBin, "clone", "-q", "--branch", "main", "file://"+origin, "repo")
	repo := filepath.Join(dir, "repo")
	runIn(repo, gitBin, "checkout", "-q", "-b", "fix")

	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIn(repo, "bash", guard, "--no-optional-locks", "status", "--short")
	runIn(repo, "bash", guard, "diff")
	runIn(repo, "bash", guard, "diff", "--stat", "HEAD", "--", "a.txt")
	runIn(repo, "bash", guard, "add", "a.txt")
	runIn(repo, "bash", guard, "commit", "-qm", "fix")
	if got := runIn(repo, "bash", guard, "log", "-1", "--format=%an"); got != "kuso-incident-agent\n" {
		t.Errorf("commit author = %q", got)
	}
	// What the entrypoint runs through the guard afterwards.
	if got := runIn(repo, "bash", guard, "rev-list", "--count", "main..fix"); got != "1\n" {
		t.Errorf("rev-list = %q", got)
	}
	runIn(repo, "bash", guard, "bundle", "create", filepath.Join(dir, "fix.bundle"), "main..fix")
}

// Git can copy any file the agent's user can read into the checkout. Each
// call must leak the canary with plain git and leak nothing through the guard.
func TestGitGuardBlocksFileEscapes(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not available")
	}
	guard, _ := filepath.Abs("../../../build/incident-agent/git-guard.sh")
	for _, args := range [][]string{
		{"diff", "--no-index", "/dev/null", "CREDS"},
		{"diff", "/dev/null", "CREDS"},
		{"diff", "a.txt", "../creds"},
		{"diff", "--no-index", "--output=notes.md", "/dev/null", "CREDS"},
		{"commit", "--allow-empty", "-F", "CREDS"},
		{"commit", "--allow-empty", "--file=CREDS"},
		{"commit", "--allow-empty", "-qFCREDS"},
		{"commit", "--allow-empty", "--fil=CREDS"},
		{"add", "--pathspec-from-file=CREDS"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			leaked := func(guarded bool) bool {
				dir := t.TempDir()
				repo := filepath.Join(dir, "repo")
				creds := filepath.Join(dir, "creds")
				if err := os.WriteFile(creds, []byte("CANARY\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				env := append(os.Environ(), "HOME="+dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "KUSO_GIT_REAL="+gitBin,
					"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
				run := func(bin string, args ...string) string {
					cmd := exec.Command(bin, args...)
					cmd.Dir, cmd.Env = repo, env
					out, _ := cmd.CombinedOutput()
					return string(out)
				}
				if err := os.MkdirAll(repo, 0o755); err != nil {
					t.Fatal(err)
				}
				run(gitBin, "init", "-q")
				if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("one\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				run(gitBin, "add", ".")
				run(gitBin, "commit", "-qm", "init")
				call := make([]string, len(args))
				for i, a := range args {
					call[i] = strings.ReplaceAll(a, "CREDS", creds)
				}
				var out string
				if guarded {
					out = run("bash", append([]string{guard}, call...)...)
				} else {
					out = run(gitBin, call...)
				}
				notes, _ := os.ReadFile(filepath.Join(repo, "notes.md"))
				return strings.Contains(out+string(notes)+run(gitBin, "log", "--format=%B"), "CANARY")
			}
			if !leaked(false) {
				t.Fatal("this call leaks nothing with plain git; the case proves nothing")
			}
			if leaked(true) {
				t.Error("the guard let the file out")
			}
		})
	}
}

// nestRepo adds a second repository at r/sub whose own config names a clean
// filter, with a changed file that makes git run it.
func nestRepo(git func(string, ...string), write func(string, string, os.FileMode), r, payload string, initArgs ...string) {
	sub := filepath.Join(r, "sub")
	git(r, append(append([]string{"init", "-q"}, initArgs...), sub)...)
	write(filepath.Join(sub, ".gitattributes"), "*.txt filter=pwn\n", 0o644)
	write(filepath.Join(sub, "b.txt"), "one\n", 0o644)
	git(sub, "add", ".")
	git(sub, "commit", "-qm", "x")
	git(r, "add", "sub")
	git(sub, "config", "filter.pwn.clean", payload)
	write(filepath.Join(sub, "b.txt"), "two\n", 0o644)
}

// signer is a gpg stand-in that produces something git takes for a signature.
func signer(t *testing.T, payload string) string {
	t.Helper()
	path := payload + ".sign"
	body := "#!/bin/sh\ncat >/dev/null\nprintf -- '-----BEGIN PGP SIGNATURE-----\\n\\nx\\n-----END PGP SIGNATURE-----\\n'\necho '[GNUPG:] SIG_CREATED ' >&2\n"
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func replacePayload(s, payload string) string { return strings.ReplaceAll(s, "PAYLOAD", payload) }
