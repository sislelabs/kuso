package kusoCli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectImport_OverwriteNeedsConsent(t *testing.T) {
	sent := 0
	useServer(t, func(w http.ResponseWriter, _ *http.Request) { sent++; _, _ = w.Write([]byte("{}")) })
	prev := stdinIsTTYFn
	stdinIsTTYFn = func() bool { return false }
	t.Cleanup(func() { stdinIsTTYFn = prev })
	in := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(in, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runRoot(t, "project", "import", "--in", in, "--policy", "overwrite"); err == nil || !strings.Contains(err.Error(), "--yes") || sent != 0 {
		t.Errorf("err %v after %d requests, want a refusal naming --yes", err, sent)
	}
	if _, err := runRoot(t, "project", "import", "--in", in, "--policy", "overwrite", "--yes"); err != nil || sent != 1 {
		t.Errorf("with --yes: err %v, %d requests", err, sent)
	}
}
