package buildcontroller

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

func buildkitdManifest(t *testing.T) (appsv1.DaemonSet, corev1.ConfigMap) {
	t.Helper()
	raw, err := os.ReadFile("../../../deploy/buildkitd.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var ds appsv1.DaemonSet
	var cm corev1.ConfigMap
	for _, doc := range bytes.Split(raw, []byte("\n---\n")) {
		switch {
		case bytes.Contains(doc, []byte("\nkind: DaemonSet\n")):
			err = yaml.Unmarshal(doc, &ds)
		case bytes.Contains(doc, []byte("\nkind: ConfigMap\n")):
			err = yaml.Unmarshal(doc, &cm)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return ds, cm
}

// The daemon a fresh install runs isolates RUN steps. The env var is in the
// pod spec so that platformdrift sees a daemon from before it.
func TestBuildRunNetworkIsDefaultIsolated(t *testing.T) {
	t.Parallel()
	ds, cm := buildkitdManifest(t)
	c := ds.Spec.Template.Spec.Containers[0]
	if len(c.Env) != 1 || c.Env[0].Name != "KUSO_BUILD_RUN_NETWORK" || c.Env[0].Value != "isolated" {
		t.Errorf("buildkitd env = %+v", c.Env)
	}
	if c.Image != defaultBuildkitImage {
		t.Errorf("buildkitd image %s, tested image %s", c.Image, defaultBuildkitImage)
	}
	if !strings.Contains(cm.Data["start.sh"], `networkMode = "cni"`) {
		t.Error("start.sh doesn't isolate RUN steps")
	}
}

// Under the shipped start.sh a RUN step has its own network namespace with
// the pod's MTU, can't reach what listens on the daemon's loopback or the
// registry port on a private address (M1: an anonymous kuso-registry), and
// still has DNS and internet access. The daemon itself still pushes.
func TestBuildRunNetwork_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	_, cm := buildkitdManifest(t)
	run := func(args ...string) (string, error) {
		out, err := exec.Command("docker", args...).CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) {
		t.Helper()
		if out, err := run(args...); err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
	}
	dir := t.TempDir()
	for name, content := range cm.Data {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dockerfile := `FROM busybox:1.38
ARG REG
RUN echo "MTU=$(cat /sys/class/net/eth*/mtu)"; ip -4 addr| grep inet; nc -z -w2 127.0.0.1 1234 && echo REACHED-DAEMON; wget -q -T 5 -O /dev/null http://$REG:5000/v2/ && echo REACHED-REGISTRY; wget -q -O /dev/null http://example.com && echo INTERNET-OK
`
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("kuso-runnet-%d", rand.Int64())
	must("network", "create", "-o", "com.docker.network.driver.mtu=1430", id)
	t.Cleanup(func() { _, _ = run("network", "rm", id) })
	must("run", "-d", "--rm", "--name", id+"-reg", "--network", id, "--network-alias", "kuso-registry.kuso.svc.cluster.local", "registry:3.1.2")
	t.Cleanup(func() { _, _ = run("rm", "-fv", id+"-reg") })
	regIP, err := run("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", id+"-reg")
	if err != nil {
		t.Fatalf("registry ip: %v\n%s", err, regIP)
	}
	regIP = strings.TrimSpace(regIP)
	for _, tc := range []struct {
		mode          string
		sharesNetwork bool
	}{{"isolated", false}, {"host", true}} {
		t.Run(tc.mode, func(t *testing.T) {
			name := id + "-" + tc.mode
			must("run", "-d", "--rm", "--privileged", "--name", name, "--network", id, "-e", "KUSO_BUILD_RUN_NETWORK="+tc.mode,
				"--tmpfs", "/var/lib/buildkit:exec", "-v", dir+":/etc/buildkit:ro", "--entrypoint", "/bin/sh", defaultBuildkitImage, "/etc/buildkit/start.sh")
			t.Cleanup(func() { _, _ = run("rm", "-fv", name) })
			for i := 0; ; i++ {
				if _, err := run("exec", name, "buildctl", "--addr", "tcp://127.0.0.1:1234", "debug", "workers"); err == nil {
					break
				}
				if i == 30 {
					out, _ := run("logs", name)
					t.Fatalf("buildkitd did not start:\n%s", out)
				}
				time.Sleep(time.Second)
			}
			out, err := run("exec", name, "buildctl", "--addr", "tcp://127.0.0.1:1234", "build", "--no-cache", "--frontend", "dockerfile.v0",
				"--local", "context=/etc/buildkit", "--local", "dockerfile=/etc/buildkit", "--progress", "plain",
				"--opt", "build-arg:REG="+regIP, "--output", "type=image,name=kuso-registry.kuso.svc.cluster.local:5000/t/run:"+tc.mode+",push=true")
			if err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			// Only what the step printed, not the echoed instruction.
			var lines []string
			for _, l := range strings.Split(out, "\n") {
				if !strings.Contains(l, "RUN ") {
					lines = append(lines, l)
				}
			}
			got := strings.Join(lines, "\n")
			if strings.Contains(got, "REACHED-DAEMON") != tc.sharesNetwork || strings.Contains(got, "REACHED-REGISTRY") != tc.sharesNetwork ||
				strings.Contains(got, "198.18.") == tc.sharesNetwork {
				t.Errorf("RUN step network:\n%s", got)
			}
			if !strings.Contains(got, "MTU=1430") || !strings.Contains(got, "INTERNET-OK") {
				t.Errorf("RUN step has no internet or another MTU:\n%s", got)
			}
		})
	}
}
