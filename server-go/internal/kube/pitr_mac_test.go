package kube

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"kuso/server/internal/testsh"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The archive's signatures must stay plain HMAC-SHA256 under the backup key,
// and the key must not be an argument of any process.
func TestPITRMac(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	lib, err := filepath.Abs("../../../operator/helm-charts/kusoaddon/files/pitr-lib.sh")
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(lib); strings.Contains(string(body), "-hmac") {
		t.Error("the backup key is passed on a command line")
	}
	for _, key := range []string{pitrKey, "short", strings.Repeat("long-key-", 20), strings.Repeat("k", 64)} {
		f := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(f, []byte(key+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", `. "$LIB"; mac "kuso-pitr-wal:100%x:a\\b"`)
		cmd.Env = append(os.Environ(), "LIB="+lib, "KEY_FILE="+f, "LC_ALL=C")
		out, err := cmd.CombinedOutput()
		h := hmac.New(sha256.New, []byte(key))
		h.Write([]byte(`kuso-pitr-wal:100%x:a\b`))
		if want := hex.EncodeToString(h.Sum(nil)); err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("key of %d bytes: mac = %q (%v), want %s", len(key), out, err, want)
		}
	}
}
