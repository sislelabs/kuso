package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEntrypointManualApplyList(t *testing.T) {
	fn := entrypointFunc(t, "manual_apply_list")
	bundle := filepath.Join(t.TempDir(), "b.yaml")
	body := "# kuso-manual-apply: ValidatingAdmissionPolicy/a (deploy/x.yaml)\n# kuso-manual-apply: Cluster/b (deploy/y.yaml)\nkind: Role\n# other\n"
	if err := os.WriteFile(bundle, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "ValidatingAdmissionPolicy/a (deploy/x.yaml), Cluster/b (deploy/y.yaml)"
	if got := runBash(t, "set -euo pipefail\n"+fn+"\nmanual_apply_list "+bundle); got != want {
		t.Errorf("list = %q, want %q", got, want)
	}
	if err := os.WriteFile(bundle, []byte("kind: Role\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runBash(t, "set -euo pipefail\n"+fn+"\nmanual_apply_list "+bundle); got != "" {
		t.Errorf("bundle without a header: %q", got)
	}
}

func TestEntrypointManifestsBehind(t *testing.T) {
	fn := entrypointFunc(t, "manifests_behind")
	run := func(report, tail string) string {
		return runBash(t, "set -euo pipefail\nNS=kuso KUSO_TARGET_VERSION=v2.0.0 KUSO_MANIFEST_REPORT_SECONDS=0\nkubectl() { printf '%s' '"+report+"'; }\n"+fn+"\n"+tail)
	}
	if got := run(`{"serverVersion":"v2.0.0","behind":["Deployment/a (deploy/a.yaml)","CronJob/b (deploy/b.yaml)"]}`, "manifests_behind"); got != "Deployment/a (deploy/a.yaml), CronJob/b (deploy/b.yaml)" {
		t.Errorf("behind = %q", got)
	}
	if got := run(`{"serverVersion":"v2.0.0","behind":[]}`, "manifests_behind"); got != "" {
		t.Errorf("nothing behind = %q", got)
	}
	// The previous server's report says nothing about this release.
	for _, r := range []string{`{"serverVersion":"v1.0.0","behind":["x"]}`, "", "garbage"} {
		if got := run(r, "manifests_behind || echo UNKNOWN"); got != "UNKNOWN" {
			t.Errorf("report %q = %q, want UNKNOWN", r, got)
		}
	}
}
