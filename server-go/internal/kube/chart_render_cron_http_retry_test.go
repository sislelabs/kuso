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
	script := cs[0].Args[0]

	for _, c := range []struct {
		name  string
		codes string // exit codes the stub curl returns, in order
		calls int
		exit  int
	}{
		{"refused while the policy catches up", "7 7 0", 3, 0},
		{"no DNS answer yet", "6 0", 2, 0},
		{"server error is not retried", "22", 1, 22},
		{"timeout is not retried", "28", 1, 28},
		{"never connects", strings.Repeat("7 ", 60), 31, 7},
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
shift $((n-1)); exit ${1:-0}
`)
			stub("sleep", "exit 0\n")
			cmd := exec.Command(bash, "-c", script)
			cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "PROBE_URL=http://alpha-web-production/cron/x"}
			outb, _ := cmd.CombinedOutput()
			got, _ := os.ReadFile(calls)
			if strings.TrimSpace(string(got)) != strconv.Itoa(c.calls) || cmd.ProcessState.ExitCode() != c.exit {
				t.Errorf("curl ran %s times, exit %d; want %d, %d\n%s", got, cmd.ProcessState.ExitCode(), c.calls, c.exit, outb)
			}
		})
	}
}

