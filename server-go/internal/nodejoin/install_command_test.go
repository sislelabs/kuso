package nodejoin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	good = strings.Replace(good, systemReservedCmd(kubeletConfDir, "/proc/meminfo"), "true", 1)
	good = strings.Replace(good, agentGoMemoryCmd(agentUnitDropInDir), "true", 1)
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

// The pull-mode bootstrap reads installCommand out of the register
// response with sed. json.Marshal writes & and > as & / >, and
// more fields follow it, so the script must still end up with the exact
// command.
func TestBootstrapScriptExtractsInstallCommand(t *testing.T) {
	want := BuildInstallCommand("https://kp:6443", "K10::server:x", map[string]string{"region": "eu"}, "n1", "v1.36.6+k3s1")
	body, err := json.Marshal(RegisterResponse{
		NodeName: "n1", Labels: map[string]string{"region": "eu"}, InstallCommand: want,
		RegistryHost: "kuso-registry.kuso.svc.cluster.local:5000", RegistryIP: "10.43.0.9",
		RegistryUsername: "kuso", RegistryPassword: "p", RegistryAuthMarker: "m",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(bootstrapScriptTemplate, "\nINSTALL_CMD=")
	lines, _, ok := strings.Cut(rest, "\nif [ -z \"$INSTALL_CMD\" ]")
	if !ok {
		t.Fatal("INSTALL_CMD extraction not found in the bootstrap script")
	}
	cmd := exec.Command("sh", "-c", "INSTALL_CMD="+lines+"\nprintf '%s' \"$INSTALL_CMD\"")
	cmd.Env = []string{"RESPONSE=" + string(body), "PATH=" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != want {
		t.Errorf("extracted (err %v):\n%s\nwant:\n%s", err, out, want)
	}
}

// Joining workers keep memory back for the system like the server does.
func TestSystemReservedCmd(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ memKiB, want string }{
		{"3880200", "512Mi"},  // 4 GB: floor
		{"8025284", "628Mi"},  // 384 + 7837/32
		{"16384000", "768Mi"}, // cap
		{"", "512Mi"},         // unreadable
	} {
		dir := filepath.Join(t.TempDir(), "kubelet.conf.d")
		meminfo := filepath.Join(t.TempDir(), "meminfo")
		if err := os.WriteFile(meminfo, []byte("MemTotal:       "+c.memKiB+" kB\nMemFree: 1 kB\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for range 2 { // a second run keeps the file
			cmd := exec.Command("sh", "-c", systemReservedCmd(dir, meminfo))
			cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH")}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v %s", c.memKiB, err, out)
			}
		}
		got, err := os.ReadFile(filepath.Join(dir, "50-kuso-system-reserved.conf"))
		wantFile := "apiVersion: kubelet.config.k8s.io/v1beta1\nkind: KubeletConfiguration\nsystemReserved:\n  memory: " + c.want + "\n"
		if err != nil || string(got) != wantFile {
			t.Errorf("%s KiB: %q %v, want %q", c.memKiB, got, err, wantFile)
		}
	}
	if !strings.Contains(BuildInstallCommand("https://kp:6443", "t", nil, "", ""), systemReservedCmd(kubeletConfDir, "/proc/meminfo")+" && ") {
		t.Error("the join command does not write the reserve before installing k3s")
	}
}

func TestAgentGoMemoryCmd_WritesDropInOnce(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "k3s-agent.service.d")
	want := "[Service]\nEnvironment=GOGC=50\nEnvironment=GOMEMLIMIT=400MiB\n"
	for range 2 {
		cmd := exec.Command("sh", "-c", agentGoMemoryCmd(dir))
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH")}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, "20-go-memory.conf")); err != nil || string(got) != want {
		t.Fatalf("drop-in = %q %v, want %q", got, err, want)
	}
	if !strings.Contains(BuildInstallCommand("https://kp:6443", "t", nil, "", ""), agentGoMemoryCmd(agentUnitDropInDir)+" && ") {
		t.Error("the join command does not write the GC drop-in before installing k3s")
	}
}
