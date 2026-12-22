package updater

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Runs the whole entrypoint against stub binaries: a crds.yaml that isn't
// the one the signed release.json names never reaches kubectl.
func TestEntrypointRefusesCRDsWithAnotherDigest(t *testing.T) {
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not on PATH")
		}
	}
	const crds = "kind: CustomResourceDefinition\n"
	good := sha256.Sum256([]byte(crds))
	for _, tc := range []struct {
		name, digest string
		applied      bool
	}{
		{"matching digest", hex.EncodeToString(good[:]), true},
		{"wrong digest", strings.Repeat("0", 64), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			for name, body := range map[string]string{
				"curl": `while [ $# -gt 0 ]; do [ "$1" = -o ] && { cat "$CRDS_FIXTURE" > "$2"; exit 0; }; shift; done`,
				// The real apply fails, so an accepted file ends the run there.
				"kubectl": `echo "$*" >> "$CALLS"
case "$*" in
  "apply -f -") cat >/dev/null ;;
  "apply -f "*) exit 1 ;;
esac`,
				"sha256sum": `if [ -x /usr/bin/sha256sum ]; then exec /usr/bin/sha256sum "$@"; fi; exec shasum -a 256 "$@"`,
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			fixture := filepath.Join(dir, "crds.yaml")
			if err := os.WriteFile(fixture, []byte(crds), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", filepath.Join("..", "..", "..", "build", "updater", "entrypoint.sh"))
			cmd.Env = []string{
				"PATH=" + dir + ":" + os.Getenv("PATH"), "TMPDIR=" + dir, "STATUS_RETRY_SLEEP=0",
				"CALLS=" + calls, "CRDS_FIXTURE=" + fixture,
				"KUSO_CRDS_URL=http://release.invalid/crds.yaml", "KUSO_CRDS_SHA256=" + tc.digest,
				"KUSO_TARGET_VERSION=v9.9.9",
			}
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("the run must fail\n%s", out)
			}
			raw, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			applied := false
			for l := range strings.Lines(string(raw)) {
				if strings.HasPrefix(l, "apply ") && strings.TrimSpace(l) != "apply -f -" {
					applied = true
				}
			}
			if applied != tc.applied {
				t.Errorf("CRD file reached kubectl apply = %v, want %v\ncalls:\n%s\noutput:\n%s", applied, tc.applied, raw, out)
			}
			if !tc.applied && !strings.Contains(string(out), "crds.yaml sha256 mismatch") {
				t.Errorf("the run stopped for another reason:\n%s", out)
			}
		})
	}
}
