package updater

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

// Runs the whole entrypoint against stub binaries: a crds.yaml that isn't
// the one the signed release.json names, or that the apiserver refuses in the
// dry run, is never applied.
func TestEntrypointRefusesBadCRDs(t *testing.T) {
	t.Parallel()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not on PATH")
		}
	}
	const crds = "kind: CustomResourceDefinition\n"
	good := sha256.Sum256([]byte(crds))
	for _, tc := range []struct {
		name, digest, dryRunExit string
		applied                  bool
		why                      string
	}{
		{"matching digest", hex.EncodeToString(good[:]), "0", true, ""},
		{"wrong digest", strings.Repeat("0", 64), "0", false, "crds.yaml sha256 mismatch"},
		{"refused by the apiserver", hex.EncodeToString(good[:]), "1", false, "dry-run FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			for name, body := range map[string]string{
				"curl": `while [ $# -gt 0 ]; do [ "$1" = -o ] && { cat "$CRDS_FIXTURE" > "$2"; exit 0; }; shift; done`,
				// The real apply fails, so an accepted file ends the run there.
				"kubectl": `echo "$*" >> "$CALLS"
case "$*" in
  "apply -f -") cat >/dev/null ;;
  "apply --dry-run=server "*) exit "$DRY_RUN_EXIT" ;;
  "apply -f "*) exit 1 ;;
esac`,
				"sha256sum": `if [ -x /usr/bin/sha256sum ]; then exec /usr/bin/sha256sum "$@"; fi; exec shasum -a 256 "$@"`,
			} {
				testsh.Stub(t, filepath.Join(dir, name), "#!/usr/bin/env bash\n"+body+"\n")
			}
			fixture := filepath.Join(dir, "crds.yaml")
			if err := os.WriteFile(fixture, []byte(crds), 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", filepath.Join("..", "..", "..", "build", "updater", "entrypoint.sh"))
			cmd.Env = []string{
				"PATH=" + dir + ":" + os.Getenv("PATH"), "TMPDIR=" + dir, "STATUS_RETRY_SLEEP=0",
				"CALLS=" + calls, "CRDS_FIXTURE=" + fixture, "DRY_RUN_EXIT=" + tc.dryRunExit,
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
				if strings.HasPrefix(l, "apply -f ") && strings.TrimSpace(l) != "apply -f -" {
					applied = true
				}
			}
			if applied != tc.applied {
				t.Errorf("CRD file reached kubectl apply = %v, want %v\ncalls:\n%s\noutput:\n%s", applied, tc.applied, raw, out)
			}
			if !strings.Contains(string(out), tc.why) {
				t.Errorf("the run stopped for another reason:\n%s", out)
			}
		})
	}
}
