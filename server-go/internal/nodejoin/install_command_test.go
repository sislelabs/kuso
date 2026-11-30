package nodejoin

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A join must install the control plane's k3s version, not whatever the
// stable channel is that day: a kubelet newer than the apiserver is
// outside the Kubernetes skew policy.
func TestBuildInstallCommand_PinsK3sVersion(t *testing.T) {
	cmd := BuildInstallCommand("https://kp:6443", "tok", nil, "", "v1.35.4+k3s1")
	if !strings.Contains(cmd, `INSTALL_K3S_VERSION='v1.35.4+k3s1'`) {
		t.Errorf("join not pinned to the server's k3s version: %s", cmd)
	}
	if strings.Contains(BuildInstallCommand("https://kp:6443", "tok", nil, "", ""), "INSTALL_K3S_VERSION") {
		t.Error("unknown server version should leave the install unpinned")
	}
}

func TestPinnableK3sVersion(t *testing.T) {
	for in, want := range map[string]string{
		"v1.35.4+k3s1":     "v1.35.4+k3s1",
		"v1.30.10+k3s2":    "v1.30.10+k3s2",
		"v1.35.4":          "", // not a k3s apiserver: no k3s tag to pin
		"v1.29.0-eks-123":  "",
		"":                 "",
		"v1.35.4+k3s1; rm": "",
	} {
		if got := PinnableK3sVersion(in); got != want {
			t.Errorf("PinnableK3sVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// SEC-R2-9: both installers run the same pinned script, and neither pipes
// a download into a shell.
func TestK3sInstallerPinnedEverywhere(t *testing.T) {
	for _, f := range []string{"../../../hack/install.sh", "../installscripts/scripts/install.sh"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{K3sInstallerURL, K3sInstallerSHA256} {
			if !strings.Contains(string(src), want) {
				t.Errorf("%s doesn't pin %s", f, want)
			}
		}
		for i, line := range strings.Split(string(src), "\n") {
			if l := strings.TrimSpace(line); !strings.HasPrefix(l, "#") && strings.Contains(l, "https://get.k3s.io") {
				t.Errorf("%s:%d downloads an unpinned installer: %s", f, i+1, l)
			}
		}
	}
	if cmd := BuildInstallCommand("https://kp:6443", "tok", nil, "", ""); strings.Contains(cmd, "| sh ") || strings.Contains(cmd, "get.k3s.io") {
		t.Errorf("join pipes a download into a shell: %s", cmd)
	}
}

// The join command runs the downloaded script only when its hash matches.
func TestBuildInstallCommand_ChecksHash(t *testing.T) {
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("no sha256sum")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"ran $K3S_URL $INSTALL_K3S_EXEC\"\n"
	sum := sha256.Sum256([]byte(script))
	// Stands in for the download: writes the script to -o's argument.
	curl := "#!/bin/sh\nwhile [ $# -gt 1 ]; do [ \"$1\" = -o ] && out=$2; shift; done\ncat \"" + dir + "/payload\" > \"$out\"\n"
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	good := strings.Replace(BuildInstallCommand("https://kp:6443", "tok", nil, "n1", ""), K3sInstallerSHA256, hex.EncodeToString(sum[:]), 1)
	for _, c := range []struct {
		payload string
		ok      bool
	}{{script, true}, {script + "evil\n", false}} {
		if err := os.WriteFile(filepath.Join(dir, "payload"), []byte(c.payload), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "-c", good)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.ok || strings.Contains(string(out), "ran https://kp:6443") != c.ok {
			t.Errorf("payload ok=%v: err=%v out=%s", c.ok, err, out)
		}
	}
}
