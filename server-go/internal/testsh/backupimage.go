package testsh

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// BackupImageRef is the tag BackupImage builds. It carries a hash of
// build/backup, so every test binary of a run builds the same content under
// it and another checkout with a different Dockerfile can't move it. The id
// `docker build -q` prints is no substitute: it is the config digest, which
// a containerd image store (Docker 29's default) does not resolve. It is
// deliberately not the published ghcr.io/sislelabs/kuso-backup:latest:
// running that tag with --platform pulled the published image over a
// sandbox's local build.
var BackupImageRef = "kuso-backup:localtest-" + dirHash(backupImageDir())

var (
	backupOnce sync.Once
	backupErr  error
	backupOut  []byte
)

func backupImageDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "build", "backup")
}

func dirHash(dir string) string {
	sum := sha256.New()
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		fmt.Fprintf(sum, "%s %d\n%s", d.Name(), len(raw), raw)
		return err
	})
	return fmt.Sprintf("%x", sum.Sum(nil)[:6])
}

// BackupImage builds build/backup from this tree for the host platform,
// once per test binary, so tests exercise the image a release would ship.
func BackupImage(t testing.TB, docker string) string {
	t.Helper()
	backupOnce.Do(func() {
		backupOut, backupErr = exec.Command(docker, "build", "-q", "-t", BackupImageRef, backupImageDir()).CombinedOutput()
	})
	if backupErr != nil {
		t.Fatalf("build backup image: %v\n%s", backupErr, backupOut)
	}
	return BackupImageRef
}
