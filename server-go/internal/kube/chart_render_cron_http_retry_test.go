package kube

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	"sigs.k8s.io/yaml"
)

// An http cron's pod is new on every run, and kube-router takes ~1-20 s to
// put a new pod's IP in the project's network policies; until then the call
// to an in-project service is refused. curl ran once and the cron failed on
// every run. The probe now retries while the request has not left the pod
// (no DNS answer, no connection) and never once the server has seen it.
func TestKusoCronChart_HTTPProbeRetriesUntilConnected(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	script := httpProbeScript(t)

	for _, c := range []struct {
		name  string
		codes string // exit codes the stub curl returns, in order
		calls int
		exit  int
		// says must appear in the output, hides must not: a retry that
		// worked printed curl's connect error first and read as a failure.
		says, hides []string
	}{
		{"refused while the policy catches up", "7 7 0", 3, 0, []string{"retrying 1/30", "retrying 2/30", "status=200", "==> ok"}, []string{"curl: (7)"}},
		{"no DNS answer yet", "6 0", 2, 0, []string{"retrying 1/30", "status=200"}, []string{"curl: (6)"}},
		{"server error is not retried", "22", 1, 22, []string{"curl: (22)"}, []string{"retrying"}},
		{"timeout is not retried", "28", 1, 28, []string{"curl: (28)"}, []string{"retrying"}},
		{"never connects", strings.Repeat("7 ", 60), 31, 7, []string{"retrying 30/30", "curl: (7)"}, []string{"retrying 31/30"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			stub := func(name, body string) {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			calls := filepath.Join(dir, "calls")
			stub("curl", `n=$(cat "`+calls+`" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "`+calls+`"
set -- `+c.codes+`
shift $((n-1)); code=${1:-0}
if [ "$code" = 0 ]; then echo "status=200 time=0.01s"; else echo "curl: ($code) failed" >&2; fi
exit "$code"
`)
			stub("sleep", "exit 0\n")
			cmd := exec.Command(bash, "-c", script)
			cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "PROBE_URL=http://alpha-web-production/cron/x"}
			outb, _ := cmd.CombinedOutput()
			got, _ := os.ReadFile(calls)
			if strings.TrimSpace(string(got)) != strconv.Itoa(c.calls) || cmd.ProcessState.ExitCode() != c.exit {
				t.Errorf("curl ran %s times, exit %d; want %d, %d\n%s", got, cmd.ProcessState.ExitCode(), c.calls, c.exit, outb)
			}
			for _, w := range c.says {
				if !strings.Contains(string(outb), w) {
					t.Errorf("output lacks %q:\n%s", w, outb)
				}
			}
			for _, w := range c.hides {
				if strings.Contains(string(outb), w) {
					t.Errorf("output has %q:\n%s", w, outb)
				}
			}
		})
	}
}

func httpProbeScript(t *testing.T) string {
	t.Helper()
	out := helmTemplateCron(t, "kind=http", "url=http://alpha-web-production/cron/x")
	var cj batchv1.CronJob
	for _, doc := range strings.Split(out, "\n---") {
		if strings.Contains(doc, "kind: CronJob") {
			if err := yaml.Unmarshal([]byte(doc), &cj); err != nil {
				t.Fatal(err)
			}
		}
	}
	cs := cj.Spec.JobTemplate.Spec.Template.Spec.Containers
	if len(cs) != 1 || len(cs[0].Args) != 1 {
		t.Fatalf("no probe script rendered:\n%s", out)
	}
	return cs[0].Args[0]
}

// The probe URL may hold a password or a token, and the pod's log is open to
// people who can't read secrets. curl repeats the URL when it can't parse it.
func TestKusoCronChart_HTTPProbeHidesCredentials(t *testing.T) {
	script := httpProbeScript(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte("#!/bin/sh\nfor u; do :; done\necho \"curl: (3) bad range in URL position 9:\" >&2\necho \"$u\" >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, sh := range []string{"sh", "bash", "dash"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		cmd := exec.Command(sh, "-c", script)
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "PROBE_URL=https://bob:CANARY1@x.example/cron/@a?key=CANARY2&CANARY3&n=CANARY4"}
		outb, _ := cmd.CombinedOutput()
		out := string(outb)
		if strings.Contains(out, "CANARY") || strings.Count(out, "https://***@x.example/cron/@a?key=***&***&n=***") != 2 {
			t.Errorf("%s: want the URL twice without its credentials, got:\n%s", sh, out)
		}
		if cmd.ProcessState.ExitCode() != 3 {
			t.Errorf("%s: exit %d, want curl's 3", sh, cmd.ProcessState.ExitCode())
		}
	}
}
