package updater

import (
	"kuso/server/internal/testsh"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func entrypointFunc(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "build", "updater", "entrypoint.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?ms)^` + name + `\(\) \{.*?^\}`).Find(raw)
	if m == nil {
		t.Fatalf("%s not found in entrypoint.sh", name)
	}
	return string(m)
}

func runBash(t *testing.T, script string) string {
	t.Helper()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not on PATH")
		}
	}
	out, err := exec.Command("bash", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// RUN-9: the server rollout wait follows the Deployment's startupProbe
// budget (migrations run inside it) instead of a fixed 180s.
func TestEntrypointServerStartupBudget(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	fn := entrypointFunc(t, "server_startup_budget")
	stub := `kubectl() { case "$*" in *periodSeconds*) echo 5;; *failureThreshold*) echo 60;; esac; }` + "\n"
	if got := runBash(t, "set -eu\nNS=kuso\n"+stub+fn+"\nserver_startup_budget\n"); got != "300" {
		t.Errorf("budget = %q, want 300", got)
	}
	if got := runBash(t, "set -eu\nNS=kuso\nkubectl() { return 1; }\n"+fn+"\nserver_startup_budget\n"); got != "300" {
		t.Errorf("unreadable probe: budget = %q, want the 300 default", got)
	}
}

// RUN-10: failing_releases names CRs whose helm release is failing and
// nothing else, so the post-roll check can diff against a baseline.
func TestEntrypointFailingReleases(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	fn := entrypointFunc(t, "failing_releases")
	list := `{"items":[
{"kind":"KusoAddon","metadata":{"namespace":"p","name":"pg"},"status":{"conditions":[{"type":"ReleaseFailed","status":"True"}]}},
{"kind":"KusoEnvironment","metadata":{"namespace":"p","name":"web"},"status":{"conditions":[{"type":"Deployed","status":"True"},{"type":"ReleaseFailed","status":"False"}]}},
{"kind":"KusoEnvironment","metadata":{"namespace":"p","name":"api"},"status":{"conditions":[{"type":"Irreconcilable","status":"True"}]}},
{"kind":"KusoEnvironment","metadata":{"namespace":"p","name":"new"}}]}`
	got := runBash(t, "set -eu\nkubectl() { cat <<'J'\n"+list+"\nJ\n}\n"+fn+"\nfailing_releases\n")
	want := "KusoAddon/p/pg\nKusoEnvironment/p/api"
	if got != want {
		t.Errorf("failing_releases =\n%s\nwant\n%s", got, want)
	}
	out := runBash(t, "set -u\nkubectl() { return 1; }\n"+fn+"\nfailing_releases || echo UNREADABLE\n")
	if out != "UNREADABLE" {
		t.Errorf("a failed read must be distinguishable from none failing, got %q", out)
	}
}

// With many failing releases, `printf | head` died of SIGPIPE under pipefail:
// the ERR trap then reported a finished upgrade as failed.
func TestEntrypointSummariesSurviveLongLists(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "build", "updater", "entrypoint.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"names", "forbidden"} {
		line := regexp.MustCompile(`(?m)^ *` + name + `=\$\(.*$`).FindString(string(raw))
		if line == "" {
			t.Fatalf("%s assignment not found", name)
		}
		got := runBash(t, "set -euo pipefail\nlist=$(for i in $(seq 1 20000); do echo \"error KusoEnvironment/shop/web-$i\"; done)\nnew_failures=$list apply_out=$list\n"+line+"\necho \"$"+name+"\"")
		if !strings.Contains(got, "web-1 ") || strings.Contains(got, "web-6 ") {
			t.Errorf("%s = %.200q", name, got)
		}
	}
}

// The CLI and the notification stop at the first final phase, so there must be
// one, after the revert.
func TestEntrypointReportsAFailedServerOnceTheRevertIsOver(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	for rollout, want := range map[string]string{
		"true":  "failed: server image new did not start; reverted to working old",
		"false": "failed: server image new did not start AND revert to old did not stabilise",
	} {
		got := runBash(t, `NS=kuso PRIOR_SERVER_IMAGE=old KUSO_SERVER_IMAGE=new SERVER_ROLLOUT_TIMEOUT=1s
write_status() { echo "$1: $2"; }
kubectl() { case "$1" in rollout) `+rollout+` ;; set) echo "kubectl $*" >&2 ;; esac; }
curl() { :; }
`+entrypointFunc(t, "revert_server")+`
( revert_server "did not start" ) || true`)
		var final []string
		for _, l := range strings.Split(got, "\n") {
			if phase, _, _ := strings.Cut(l, ": "); terminalPhase(phase) {
				final = append(final, l)
			}
		}
		if len(final) != 1 || !strings.HasPrefix(final[0], want) {
			t.Errorf("rollout %s: final phases %q, want one: %s", rollout, final, want)
		}
		if !strings.Contains(got, "kubectl set image -n kuso deploy/kuso-server server=old") {
			t.Errorf("rollout %s: the old image was not put back:\n%s", rollout, got)
		}
	}
}
