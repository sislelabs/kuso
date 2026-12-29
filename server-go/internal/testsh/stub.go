package testsh

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Stub writes an executable shell script. The file is a link to one script
// per interpreter that reads the body from the file beside it, because macOS
// takes about half a second to assess each new executable on its first run.
func Stub(t testing.TB, path, script string) {
	t.Helper()
	SkipUnderRace(t)
	interpreter, body, ok := strings.Cut(strings.TrimPrefix(script, "#!"), "\n")
	if !ok || !strings.HasPrefix(script, "#!/") {
		t.Fatalf("stub %s does not start with an interpreter: %q", path, script)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".body", []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	run := filepath.Join(os.TempDir(), fmt.Sprintf("kuso-teststub-%d-%s", os.Getuid(), filepath.Base(interpreter)))
	if _, err := os.Stat(run); err != nil {
		tmp := filepath.Join(t.TempDir(), "run")
		if err := os.WriteFile(tmp, []byte("#!"+interpreter+"\n. \"$0.body\"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, run); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Remove(path)
	if err := os.Link(run, path); err != nil {
		t.Fatal(err)
	}
}
