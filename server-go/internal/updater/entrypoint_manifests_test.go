package updater

import (
	"os"
	"path/filepath"
	"strings"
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

func TestEntrypointBackupFirst(t *testing.T) {
	fn := entrypointFunc(t, "backup_first")
	run := func(kubectl string) string {
		return runBash(t, "set -euo pipefail\nNS=kuso KUSO_BACKUP_FIRST_SECONDS=0\nkubectl() { "+kubectl+"; }\n"+fn+"\nbackup_first")
	}
	configured := `case "$*" in *"secret kuso-postgres-backup"*) ;; *"cronjob kuso-postgres-backup"*) ;; "create job"*) [ "$STATE" != nostart ];; *"job kuso-postgres-backup-upgrade"*) echo "$STATE";; *) return 1;; esac`
	for state, want := range map[string]string{
		"Complete": "", "SuccessCriteriaMet Complete": "", "Failed": "failed", "": "had not finished", "nostart": "could not be started",
	} {
		got := run("local STATE='" + state + "'; " + configured)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("state %q: %q, want %q", state, got, want)
		}
	}
	if got := run("return 1"); got != "" {
		t.Errorf("backups not configured: %q, want silence", got)
	}
	if got := run(`case "$*" in *"secret "*) ;; *"cronjob "*) echo true;; *) echo "UNEXPECTED $*";; esac`); got != "" {
		t.Errorf("suspended by the operator: %q, want silence", got)
	}
}
