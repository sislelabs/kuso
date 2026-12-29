package buildcontroller

import (
	"kuso/server/internal/testsh"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// .env.example lines written `export KEY=` and a last line with no
// newline are variables too; missing them hides "missing variable"
// hints (exec-4).
func TestEnvDetectScript_ReadsExportAndLastLine(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	requireTools(t, "sh", "rg", "jq")
	ws := t.TempDir()
	src := filepath.Join(ws, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".env.example"), []byte("FOO=1\nexport EXPORTED=2\n  export\tTABBED=3\n# C=1\nLAST_NO_NEWLINE=3"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := renderEnvDetectContainer(baseBuild())
	cmd := exec.Command("/bin/sh", "-c", strings.NewReplacer("/workspace", ws, "/tmp/", ws+"/").Replace(c.Args[0]))
	cmd.Env = append(os.Environ(), "REPO_PATH=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("env-detect: %v\n%s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(ws, ".kuso", "detected-env.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `["EXPORTED","FOO","LAST_NO_NEWLINE","TABBED"]`; strings.TrimSpace(string(got)) != want {
		t.Errorf("detected %s, want %s", got, want)
	}
}
