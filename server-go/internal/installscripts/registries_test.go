package installscripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/yaml"
)

const kusoReg = "kuso-registry.kuso.svc.cluster.local:5000"

func shellFunc(t *testing.T, script, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "hack", script))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?ms)^` + name + `\(\) \{.*?^\}`).Find(raw)
	if m == nil {
		t.Fatalf("%s not found in %s", name, script)
	}
	return string(m)
}

func sh(t *testing.T, script string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		script = "sha256sum() { shasum -a 256; }\n" + script
	}
	out, err := exec.Command("bash", "-c", "set -euo pipefail\n"+script).CombinedOutput()
	return string(out), err
}

const foreignRegistries = `# our mirrors
mirrors: # Hetzner first
    docker.io:
        endpoint:
            - "https://mirror.example"
    "kuso-registry.kuso.svc.cluster.local:5000":
        endpoint:
            - "http://old"
configs:
    "private.example:5000":
        auth:
            username: u
            password: p
    "kuso-registry.kuso.svc.cluster.local:5000":
        auth:
            password: stale
    "last.example":
        tls:
            insecure_skip_verify: true
# kuso-registry-auth: 0000000000000000
`

// The installer used to replace registries.yaml wholesale, losing an
// operator's mirrors and private-registry credentials.
func TestMergeRegistriesKeepsOtherEntries(t *testing.T) {
	t.Parallel()
	for _, script := range []string{"uninstall.sh", "registry-auth-node.sh", "../server-go/internal/nodejoin/node_prep.sh"} {
		if shellFunc(t, script, "merge_registries") != shellFunc(t, "install.sh", "merge_registries") {
			t.Fatalf("merge_registries in %s differs from install.sh's", script)
		}
	}
	fn := shellFunc(t, "install.sh", "merge_registries")
	file := filepath.Join(t.TempDir(), "registries.yaml")
	if err := os.WriteFile(file, []byte(foreignRegistries), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := sh(t, fn+"\nmerge_registries "+file+" "+kusoReg+" kuso abc123")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"# our mirrors", "mirrors: # Hetzner first", "docker.io", "https://mirror.example", "private.example:5000", "password: p", "last.example",
		`password: "abc123"`, "http://" + kusoReg, "# kuso-registry-auth: "} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, gone := range []string{"http://old", "stale", "0000000000000000"} {
		if strings.Contains(out, gone) {
			t.Errorf("old kuso entry %q survived:\n%s", gone, out)
		}
	}
	if n := strings.Count(out, `"`+kusoReg+`":`); n != 2 {
		t.Errorf("kuso host appears %d times, want once per section:\n%s", n, out)
	}
	parseRegistries(t, out, 2, 3)

	// A second run is a no-op.
	if err := os.WriteFile(file, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, err := sh(t, fn+"\nmerge_registries "+file+" "+kusoReg+" kuso abc123"); err != nil || again != out {
		t.Errorf("second run changed the file (%v):\n%s", err, again)
	}

	removed, err := sh(t, fn+"\nKUSO_REG_REMOVE=1 merge_registries "+file+" "+kusoReg)
	if err != nil || strings.Contains(removed, "kuso-registry") {
		t.Errorf("remove (%v):\n%s", err, removed)
	}
	parseRegistries(t, removed, 1, 2)
}

func parseRegistries(t *testing.T, raw string, mirrors, configs int) {
	t.Helper()
	var got struct {
		Mirrors map[string]any `json:"mirrors"`
		Configs map[string]any `json:"configs"`
	}
	if err := yaml.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("not YAML: %v\n%s", err, raw)
	}
	if len(got.Mirrors) != mirrors || len(got.Configs) != configs {
		t.Errorf("mirrors=%v configs=%v, want %d and %d", got.Mirrors, got.Configs, mirrors, configs)
	}
}

func TestMergeRegistriesFreshAndUnsupported(t *testing.T) {
	t.Parallel()
	fn := shellFunc(t, "install.sh", "merge_registries")
	dir := t.TempDir()
	out, err := sh(t, fn+"\nmerge_registries "+filepath.Join(dir, "none")+" "+kusoReg)
	if err != nil || strings.Contains(out, "auth") {
		t.Fatalf("fresh without credential (%v):\n%s", err, out)
	}
	parseRegistries(t, out, 1, 1)
	inline := filepath.Join(dir, "inline")
	if err := os.WriteFile(inline, []byte("mirrors: {docker.io: {endpoint: [x]}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := sh(t, fn+"\nmerge_registries "+inline+" "+kusoReg); err == nil {
		t.Errorf("inline mapping was edited:\n%s", out)
	}
}

func TestPGInstancesNeverShrinks(t *testing.T) {
	t.Parallel()
	fn := shellFunc(t, "install.sh", "pg_instances")
	for _, c := range []struct{ live, ha, want string }{
		{"", "0", "1"}, {"", "1", "3"}, {"", "true", "3"},
		{"3", "0", "3"}, {"5", "1", "5"}, {"1", "1", "3"}, {"1", "0", "1"},
	} {
		out, err := sh(t, fn+"\npg_instances '"+c.live+"' "+c.ha)
		if err != nil || strings.TrimSpace(out) != c.want {
			t.Errorf("live=%q ha=%s: %q %v, want %s", c.live, c.ha, out, err, c.want)
		}
	}
}
