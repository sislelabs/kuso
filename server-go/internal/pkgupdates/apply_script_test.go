package pkgupdates

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"kuso/server/internal/testsh"
)

// curlStub plays the apiserver for drain_node: GET pods lists one pod on
// the node until it has been evicted, POST eviction returns 201.
const curlStub = `#!/bin/sh
case "$*" in
  *"-X POST"*) echo "$*" >> "$STATE/posts"; touch "$STATE/evicted"; printf 201 ;;
  *) if [ -f "$STATE/evicted" ]; then printf '{"items":[]}'; else
       printf '{"items":[{"metadata":{"namespace":"shop","name":"web-1","ownerReferences":[{"kind":"ReplicaSet"}]},"spec":{"terminationGracePeriodSeconds":300},"status":{"phase":"Running"}}]}'; fi ;;
esac
`

// runDrain runs the script's helpers plus drain_node with a PATH holding
// only the stubbed curl and the tools the script needs (jq optional).
func runDrain(t *testing.T, withJQ bool) (string, error) {
	t.Helper()
	prefix, _, ok := strings.Cut(applyScript, `echo "pkg-apply: node=$NODE`)
	if !ok {
		t.Fatal("script layout changed: no main section marker")
	}
	return runScript(t, prefix+"\ndrain_node; rc=$?; cat \"$STATE/posts\" 2>/dev/null; exit $rc\n", withJQ, map[string]string{"curl": curlStub}, nil)
}

// runScript runs script with a PATH of stubs (name → body) plus the real
// tools the script needs that aren't stubbed.
func runScript(t *testing.T, script string, withJQ bool, stubs map[string]string, env []string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	state := filepath.Join(dir, "state")
	for _, d := range []string{bin, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range stubs {
		testsh.Stub(t, filepath.Join(bin, name), body)
	}
	tools := []string{"sh", "sort", "wc", "tr", "grep", "date", "sleep", "cat", "sed", "touch", "expr", "awk"}
	if withJQ {
		tools = append(tools, "jq")
	}
	for _, tool := range tools {
		if _, stubbed := stubs[tool]; stubbed {
			continue
		}
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s not installed", tool)
		}
		if err := os.Symlink(p, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	// In the Job /tmp belongs to one run; here parallel tests would share it.
	cmd := testsh.Command(t, strings.ReplaceAll(script, "/tmp/", state+"/"))
	cmd.Env = append([]string{
		"PATH=" + bin, "STATE=" + state, "NODE_NAME=n1",
		"POD_NAMESPACE=kuso", "POD_NAME=kuso-pkg-apply-n1-x",
		"KUBERNETES_SERVICE_HOST=127.0.0.1", "KUBERNETES_SERVICE_PORT=1",
		"APPLY_ANNOTATION=a", "CORDON_ANNOTATION=c",
	}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// LOOP-10: without jq the drain used to be skipped and the multi-node
// worker rebooted undrained. It must now report failure.
func TestDrainNodeFailsWithoutJQ(t *testing.T) {
	t.Parallel()
	out, err := runDrain(t, false)
	if err == nil {
		t.Fatalf("drain_node succeeded without jq; output:\n%s", out)
	}
}

// LOOP-10: the drain waits until the evicted pod has left the node.
func TestDrainNodeEvictsAndWaitsForPods(t *testing.T) {
	t.Parallel()
	out, err := runDrain(t, true)
	if err != nil {
		t.Fatalf("drain_node: %v\n%s", err, out)
	}
	for _, want := range []string{"evicted shop/web-1", "evicted pods have left n1", `"gracePeriodSeconds":300`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// pdbCurlStub: two Ready nodes, one pod on n1 whose eviction a PDB
// refuses (429) forever.
const pdbCurlStub = `#!/bin/sh
case "$*" in
  *"-X POST"*"/eviction"*) printf 429 ;;
  *"-X PATCH"*) echo "$*" >> "$STATE/patches" ;;
  *"/api/v1/nodes"*) printf '{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}' ;;
  *) printf '{"items":[{"metadata":{"namespace":"kuso","name":"kuso-postgres-0","ownerReferences":[{"kind":"StatefulSet"}]},"status":{"phase":"Running"}}]}' ;;
esac
`

// dateStub jumps 200s per "date +%s" so the 120s eviction deadline
// passes on the second try instead of after two real minutes.
const dateStub = `#!/bin/sh
if [ "$1" = "+%s" ]; then
  n=$(cat "$STATE/clock" 2>/dev/null || echo 1000)
  n=$(expr "$n" + 200)
  echo "$n" > "$STATE/clock"
  echo "$n"
else
  echo 2026-11-14T00:00:00Z
fi
`

// RUN-14: a PDB-blocked eviction (kuso-postgres allows 0 disruptions)
// was logged as "proceeding" and the node rebooted under the pod the PDB
// protects. The apply must fail and leave the node up instead.
func TestApplyDoesNotRebootPastPDBBlockedEviction(t *testing.T) {
	t.Parallel()
	out, err := runScript(t, applyScript, true, map[string]string{
		"curl":    pdbCurlStub,
		"date":    dateStub,
		"sleep":   "#!/bin/sh\nexit 0\n",
		"nsenter": "#!/bin/sh\nexit 0\n",
	}, []string{"ALLOW_REBOOT=true", "PKG_MGR=apt"})
	if err == nil {
		t.Fatalf("apply succeeded although a PDB blocked the drain:\n%s", out)
	}
	if strings.Contains(out, "rebooting n1") {
		t.Fatalf("rebooted past a PDB-blocked eviction:\n%s", out)
	}
	for _, want := range []string{"PodDisruptionBudget", "kuso/kuso-postgres-0", "not rebooting"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// applyAPIStub plays the apiserver for a whole apply: two Ready nodes, one
// pod on n1 that leaves once evicted, and every PATCH recorded.
const applyAPIStub = `#!/bin/sh
case "$*" in
  *"-X POST"*"/eviction"*) touch "$STATE/evicted"; printf 201 ;;
  *"-X PATCH"*) echo "$*" >> "$STATE/patches" ;;
  *"/api/v1/nodes"*) printf '{"items":[{"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}' ;;
  *) if [ -f "$STATE/evicted" ]; then printf '{"items":[]}'; else
       printf '{"items":[{"metadata":{"namespace":"shop","name":"web-1","ownerReferences":[{"kind":"ReplicaSet"}]},"status":{"phase":"Running"}}]}'; fi ;;
esac
`

// applyHostStub is the host behind nsenter: apt upgrades, and a reboot is
// needed when REBOOT_REQUIRED is set.
const applyHostStub = `#!/bin/sh
while [ "$1" != "--" ]; do shift; done; shift
case "$*" in
  *reboot-required*) [ -n "${REBOOT_REQUIRED:-}" ] ;;
  *"systemctl reboot"*) echo "HOST: reboot" ;;
  *apt-get*) echo "HOST: 12 upgraded" ;;
esac
`

// applyImageTools reads the commands applyImage has on its PATH. The list
// is written by hack/image-tools.sh and names the image tag it was read from.
func applyImageTools(t *testing.T) map[string]bool {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "apply-image-tools.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	tag, _, _ := strings.Cut(applyImage, "@")
	if got := strings.TrimPrefix(lines[0], "# "); got != tag {
		t.Fatalf("testdata/apply-image-tools.txt lists the tools of %s, but applyImage is %s: "+
			"run hack/image-tools.sh %s > testdata/apply-image-tools.txt", got, tag, tag)
	}
	tools := map[string]bool{}
	for _, l := range lines[1:] {
		tools[l] = true
	}
	return tools
}

// The apply Job has one container and installs nothing, so the script can
// only call what applyImage ships. v0.62.0 moved the image to busybox (no
// curl, no jq): hosts were patched, but no result was written and no node
// was ever rebooted, while every test here passed with a stub curl on PATH.
func TestApplyScriptRunsOnItsImage(t *testing.T) {
	t.Parallel()
	image := applyImageTools(t)
	stubs := map[string]string{"curl": applyAPIStub, "nsenter": applyHostStub, "sleep": "#!/bin/sh\nexit 0\n"}

	for _, tc := range []struct {
		name, reboot string
		want         []string
	}{
		{"no reboot needed", "", []string{`\"phase\":\"done\"`}},
		{"reboot allowed", "1", []string{`\"phase\":\"draining\"`, `\"phase\":\"rebooting\"`, "evicted shop/web-1", "HOST: reboot"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			bin, state := filepath.Join(dir, "bin"), filepath.Join(dir, "state")
			for _, d := range []string{bin, state} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for tool := range image {
				if body, ok := stubs[tool]; ok {
					testsh.Stub(t, filepath.Join(bin, tool), body)
				} else if p, err := exec.LookPath(tool); err == nil {
					if err := os.Symlink(p, filepath.Join(bin, tool)); err != nil {
						t.Fatal(err)
					}
				}
			}
			cmd := testsh.Command(t, strings.ReplaceAll(applyScript, "/tmp/", state+"/"))
			cmd.Env = []string{
				"PATH=" + bin, "STATE=" + state, "NODE_NAME=n1", "PKG_MGR=apt", "ALLOW_REBOOT=true",
				"REBOOT_REQUIRED=" + tc.reboot, "POD_NAMESPACE=kuso", "POD_NAME=kuso-pkg-apply-n1-x",
				"KUBERNETES_SERVICE_HOST=127.0.0.1", "KUBERNETES_SERVICE_PORT=1",
				"APPLY_ANNOTATION=a", "CORDON_ANNOTATION=c",
			}
			raw, err := cmd.CombinedOutput()
			patches, _ := os.ReadFile(filepath.Join(state, "patches"))
			out := string(raw) + string(patches)

			for _, m := range regexp.MustCompile(`(\S+): (?:command )?not found`).FindAllStringSubmatch(out, -1) {
				if !image[m[1]] {
					t.Errorf("the script calls %s, which %s does not ship", m[1], applyImage)
				} else if _, err := exec.LookPath(m[1]); err != nil {
					t.Skipf("%s is in the image but not on this machine", m[1])
				}
			}
			if err != nil {
				t.Errorf("apply: %v", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %q", want)
				}
			}
			if t.Failed() {
				t.Logf("output and node patches:\n%s", out)
			}
		})
	}
}
