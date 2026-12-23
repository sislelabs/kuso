package backup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The scripts run under pipefail: with `tar --version | grep -q`, a tar that
// writes its banner in pieces died of SIGPIPE when grep had left, and a good
// image was refused about once in 80 runs.
func TestVolumeScripts_TarBannerInPieces(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	bin := t.TempDir()
	tar := "#!/bin/sh\necho 'tar (GNU tar) 1.35'\nsleep 0.3\necho 'License GPLv3+' || exit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "tar"), []byte(tar), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"volume-backup.sh", "volume-restore.sh"} {
		raw, err := os.ReadFile(filepath.Join("scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		head, _, ok := strings.Cut(string(raw), `|| die "this kuso-backup image has no GNU tar`)
		if !ok {
			t.Fatalf("%s: no GNU tar check", name)
		}
		cmd := exec.Command(bash, "-c", head+"|| die refused\n")
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "BACKUP_ENCRYPTION_KEY=k", "BUCKET=b", "KEY=k", "S3_ENDPOINT=e", "PROJECT=p", "TMPDIR=" + t.TempDir()}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}
