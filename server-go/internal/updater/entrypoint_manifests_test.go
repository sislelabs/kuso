package updater

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

func TestEntrypointManualApplyList(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	fn := entrypointFunc(t, "newer_than") + "\n" + entrypointFunc(t, "manual_apply_list")
	bundle := filepath.Join(t.TempDir(), "b.yaml")
	body := "# kuso-manual-apply: ValidatingAdmissionPolicy/a (deploy/x.yaml)\n# kuso-manual-apply: Cluster/b (deploy/y.yaml)\nkind: Role\n# other\n"
	if err := os.WriteFile(bundle, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "ValidatingAdmissionPolicy/a (deploy/x.yaml), Cluster/b (deploy/y.yaml)"
	if got := runBash(t, "set -euo pipefail\n"+fn+"\nmanual_apply_list "+bundle); got != want {
		t.Errorf("list = %q, want %q", got, want)
	}
	// An update that skips releases names what any of them left to do; what
	// the running release already named is not repeated.
	body = "# kuso-manual-apply: A/a (deploy/x.yaml) after v0.53.1\n# kuso-manual-apply: B/b (deploy/y.yaml) after v0.54.0\n"
	if err := os.WriteFile(bundle, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for running, want := range map[string]string{
		"v0.9.0":  "A/a (deploy/x.yaml), B/b (deploy/y.yaml)",
		"v0.53.1": "A/a (deploy/x.yaml), B/b (deploy/y.yaml)",
		"v0.54.0": "B/b (deploy/y.yaml)",
		"v0.55.0": "",
		"":        "A/a (deploy/x.yaml), B/b (deploy/y.yaml)",
		"sandbox": "A/a (deploy/x.yaml), B/b (deploy/y.yaml)",
	} {
		if got := runBash(t, "set -euo pipefail\n"+fn+"\nmanual_apply_list "+bundle+" '"+running+"'"); got != want {
			t.Errorf("from %q: %q, want %q", running, got, want)
		}
	}
	rv := entrypointFunc(t, "running_version")
	for img, want := range map[string]string{
		"ghcr.io/sislelabs/kuso-server-go:v0.53.1@sha256:ab": "v0.53.1",
		"localhost:5000/kuso-server-go:v0.1.0":               "v0.1.0", "": "",
	} {
		if got := runBash(t, "set -euo pipefail\nNS=kuso\nkubectl() { printf '%s' '"+img+"'; }\n"+rv+"\nrunning_version"); got != want {
			t.Errorf("image %q: %q, want %q", img, got, want)
		}
	}
	if got := runBash(t, "set -euo pipefail\nNS=kuso\nkubectl() { return 1; }\n"+rv+"\nV=$(running_version); echo \"[$V]\""); got != "[]" {
		t.Errorf("unreadable deployment: %q", got)
	}
	if err := os.WriteFile(bundle, []byte("kind: Role\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runBash(t, "set -euo pipefail\n"+fn+"\nmanual_apply_list "+bundle); got != "" {
		t.Errorf("bundle without a header: %q", got)
	}
}

// An update named a policy to apply by hand; the next one, from the newer
// version, has nothing new but must still name it until the admin deletes
// the ConfigMap that records it.
func TestEntrypointOwedManualApplyOutlivesTheUpdateThatNamedIt(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	fn := entrypointFunc(t, "owed_manual_apply")
	store := filepath.Join(t.TempDir(), "pending")
	kubectl := `kubectl() {
  case "$*" in
    "get configmap"*) [ -f "$STORE" ] && cat "$STORE" || return 1 ;;
    "create configmap"*) for a in "$@"; do case "$a" in --from-literal=pending=*) printf '%s' "${a#--from-literal=pending=}" > "$STORE";; esac; done ;;
    "apply -f -") cat >/dev/null ;;
  esac
}`
	run := func(list string) string {
		return runBash(t, "set -euo pipefail\nNS=kuso STORE="+store+"\n"+kubectl+"\n"+fn+"\nowed_manual_apply '"+list+"'")
	}
	if got := run(""); got != "" {
		t.Errorf("nothing owed: %q", got)
	}
	if got := run("ValidatingAdmissionPolicy/a (deploy/x.yaml)"); got != "ValidatingAdmissionPolicy/a (deploy/x.yaml)" {
		t.Errorf("first update: %q", got)
	}
	if got := run(""); got != "ValidatingAdmissionPolicy/a (deploy/x.yaml)" {
		t.Errorf("next update forgot it: %q", got)
	}
	if got := run("B/b (deploy/y.yaml), ValidatingAdmissionPolicy/a (deploy/x.yaml)"); got != "ValidatingAdmissionPolicy/a (deploy/x.yaml), B/b (deploy/y.yaml)" {
		t.Errorf("merged: %q", got)
	}
	if err := os.Remove(store); err != nil {
		t.Fatal(err)
	}
	if got := run(""); got != "" {
		t.Errorf("after the admin deleted the ConfigMap: %q", got)
	}
}

func TestEntrypointPlatformReport(t *testing.T) {
	t.Parallel()
	fn := entrypointFunc(t, "platform_report")
	run := func(report string) string {
		return runBash(t, "set -euo pipefail\nNS=kuso KUSO_TARGET_VERSION=v2.0.0 KUSO_MANIFEST_REPORT_SECONDS=0 KUSO_DELIVERY_SECONDS=0 KUSO_BUILD_WAIT_SECONDS=0\n"+
			"kubectl() { printf '%s' '"+report+"'; }\n"+fn+"\nrc=0; platform_report || rc=$?; printf ' rc=%s' $rc")
	}
	for report, want := range map[string]string{
		`{"serverVersion":"v2.0.0","delivery":"idle","behind":["a"]}`: `{"serverVersion":"v2.0.0","delivery":"idle","behind":["a"]} rc=0`,
		`{"serverVersion":"v2.0.0","delivery":"running"}`:             `{"serverVersion":"v2.0.0","delivery":"running"} rc=2`,
		// Builds may run for an hour; the update ends and says so.
		`{"serverVersion":"v2.0.0","delivery":"waiting-for-builds"}`: `{"serverVersion":"v2.0.0","delivery":"waiting-for-builds"} rc=0`,
		// The previous server's report says nothing about this release.
		`{"serverVersion":"v1.0.0","delivery":"idle"}`: " rc=1",
		"":        " rc=1",
		"garbage": " rc=1",
	} {
		if got := run(report); strings.TrimSpace(got) != strings.TrimSpace(want) {
			t.Errorf("report %q = %q, want %q", report, got, want)
		}
	}
}

func TestEntrypointBackupFirst(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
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
