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

// An endpoint error that merely contains "404" (a port, a key) was read as a
// backup without a manifest, and the restore gave up without a retry.
func TestVolumeRestore_OnlyA404MeansNoManifest(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	raw, err := os.ReadFile(filepath.Join("scripts", "volume-restore.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ awsErr, want string }{
		"404 in the endpoint": {`Could not connect to the endpoint URL: "http://minio:4040/b/k.manifest.json"`, "could not download the manifest"},
		"no such object":      {"fatal error: An error occurred (404) when calling the HeadObject operation: Key \"k.manifest.json\" does not exist", "has no manifest"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for stub, body := range map[string]string{
				"tar":   "echo 'tar (GNU tar) 1.35'",
				"sleep": "exit 0",
				"aws":   "printf '%s\\n' \"$AWS_ERR\" >&2; exit 1",
			} {
				if err := os.WriteFile(filepath.Join(dir, stub), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(bash, "-c", strings.ReplaceAll(string(raw), "/tmp/", dir+"/"))
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "AWS_ERR=" + tc.awsErr, "BACKUP_ENCRYPTION_KEY=k", "BUCKET=b", "KEY=k", "S3_ENDPOINT=e", "VOLUME_DIR=" + t.TempDir()}
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Errorf("err %v, want %q in:\n%s", err, tc.want, out)
			}
		})
	}
}
