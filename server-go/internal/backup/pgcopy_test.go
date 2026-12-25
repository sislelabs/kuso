package backup

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// An upgrade must count the postgres database as data exactly when a backup
// does, or it leaves behind what the backup would have kept.
func TestUpgradeScript_MaintenanceDatabaseLikeBackup(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "operator", "helm-charts", "kusoaddon", "templates", "backup-cronjob.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), hasUserRelationsSQL) {
		t.Error("backup-cronjob.yaml tests the postgres database another way")
	}
	if !strings.Contains(UpgradeScript(), shellQuote(hasUserRelationsSQL)) {
		t.Error("the upgrade does not look at the postgres database")
	}
}

// A table's name reaches the row count as text, and bash runs a command it
// finds in a[$(...)] there.
func TestUpgradeScript_RowCountIgnoresNames(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	_, line, ok := strings.Cut(UpgradeScript(), "\nfor n in $(awk")
	if !ok {
		t.Fatal("row count not found in the upgrade script")
	}
	line, _, _ = strings.Cut(line, "\n")
	dst := filepath.Join(t.TempDir(), "dst.txt")
	if err := os.WriteFile(dst, []byte("table public.a 40\ntable public.x\ntable a[$(echo${IFS}ran>&2)]\ny 3\ntable public.b 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bash, "-c", "ROWS=0\nfor n in $(awk"+strings.ReplaceAll(line, "/tmp/dst.txt", dst)+"\necho $ROWS").CombinedOutput()
	if got := strings.TrimSpace(string(out)); err != nil || got != "42" {
		t.Errorf("rows %q (%v), want 42", got, err)
	}
}

// The comparison runs as the admin, so ANALYZE lifting the search_path pin
// must not lift it for what follows, in any shell sh may be.
func TestUpgradeScript_AnalyzeKeepsTheSearchPathPin(t *testing.T) {
	script := UpgradeScript()
	i, j := strings.Index(script, "\ndst() {"), strings.Index(script, "# An index expression")
	if i < 0 || j < 0 {
		t.Fatal("dst or ANALYZE not found in the upgrade script")
	}
	dst, _, _ := strings.Cut(script[i+1:], "\n")
	analyze, _, _ := strings.Cut(script[j:], "echo \"==> comparing\"")
	psql := filepath.Join(t.TempDir(), "psql")
	if err := os.WriteFile(psql, []byte("#!/bin/sh\nfor a; do :; done\necho \"$a:$PGOPTIONS\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, sh := range [][]string{{"sh"}, {"bash", "--posix"}, {"dash"}, {"busybox", "ash"}, {"ksh"}} {
		if _, err := exec.LookPath(sh[0]); err != nil {
			continue
		}
		ran++
		cmd := exec.Command(sh[0], append(sh[1:], "-c", "set -e\nPSQL="+psql+"\nexport PGOPTIONS=pin\n"+dst+"\n"+analyze+"\ndst compare")...)
		out, err := cmd.CombinedOutput()
		if want := "ANALYZE:\ncompare:pin\n"; err != nil || string(out) != want {
			t.Errorf("%v: %q (%v), want %q", sh, out, err, want)
		}
	}
	if ran == 0 {
		t.Skip("no shell")
	}
}

// code-1: the backup image's busybox awk casts %d to a 32-bit C int, so a
// byte or row count past 2 GiB printed as -2147483648 on amd64. The host's
// awk doesn't, so look for the pattern itself.
func TestScripts_NoAwkInt32(t *testing.T) {
	re := regexp.MustCompile(`printf "[^"]*%[di]`)
	for _, dir := range []string{"../../../operator/helm-charts", "../../../build", "."} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, l := range strings.Split(string(raw), "\n") {
				// "{{ printf": the template's own.
				if re.MatchString(l) && !strings.Contains(l, "{{") {
					t.Errorf("%s: %s: print the operands and add them in the shell", path, l)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Preview seeds and addon upgrades must dump with the client whose major is
// the newer of the two servers: an older one refuses the source, a newer
// one writes SET options the destination rejects (an 18 dump into PG16).
func TestPGCopyShell_PicksTheServersPgDumpMajor(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	cases := []struct{ src, dst, want string }{
		{"160004", "160004", "16"},
		{"160004", "170002", "17"},
		{"170002", "160004", "17"},
		{"180001", "", "18"},
		{"190000", "160004", "18"},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		bin, root := filepath.Join(dir, "bin"), filepath.Join(dir, "libexec")
		stubs := map[string]string{
			filepath.Join(bin, "pg_isready"): "exit 0",
			filepath.Join(bin, "psql"):       `case "$*" in *"-h src"*) echo ` + tc.src + `;; *"-h dst"*) echo ` + tc.dst + `;; esac`,
		}
		for _, v := range []string{"16", "17", "18"} {
			for _, tool := range []string{"pg_dump", "psql"} {
				stubs[filepath.Join(root, "postgresql"+v, tool)] = "exec " + tool + ` "$@"`
			}
		}
		for path, body := range stubs {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		script := strings.ReplaceAll(PGCopyShell, "/usr/libexec/", root+"/") + `echo "PG_DUMP=${PG_DUMP}"`
		cmd := exec.Command(bash, "-c", script)
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"),
			"SRC_HOST=src", "SRC_USER=u", "SRC_PASSWORD=p", "SRC_DB=d",
			"DST_HOST=dst", "DST_USER=u", "DST_PASSWORD=p", "DST_DB=d"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("src %s dst %s: %v\n%s", tc.src, tc.dst, err, out)
		}
		if want := "PG_DUMP=" + root + "/postgresql" + tc.want + "/pg_dump\n"; !strings.Contains(string(out), want) {
			t.Errorf("src %s dst %s: want %q:\n%s", tc.src, tc.dst, want, out)
		}
	}
}
