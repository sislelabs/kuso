package buildcontroller

import (
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/builds"
)

// ISO-01: every buildctl build carries a policy that limits the in-cluster
// registry to the project's own images, preview or not.
func TestBuildkitScript_PassesSourcePolicy(t *testing.T) {
	t.Setenv("KUSO_SHARED_IMAGE_PROJECTS", "base, tools")
	b := baseBuild()
	b.Spec.Project = "alpha"
	for _, strategy := range []string{"dockerfile", "nixpacks", "static"} {
		c := renderBuildkitContainer(b, strategy, corev1.ResourceRequirements{}, "tcp://x:1234")
		env := map[string]string{}
		for _, e := range c.Env {
			env[e.Name] = e.Value
		}
		h := "docker-image*://" + builds.RegistryHost
		want := fmt.Sprintf(`{"rules":[{"action":"DENY","selector":{"identifier":"%s/*"}},`+
			`{"action":"ALLOW","selector":{"identifier":"%s/alpha/*"}},`+
			`{"action":"ALLOW","selector":{"identifier":"%s/base/*"}},`+
			`{"action":"ALLOW","selector":{"identifier":"%s/tools/*"}}]}`, h, h, h, h)
		if env["KUSO_SOURCE_POLICY"] != want {
			t.Errorf("%s: policy = %s\nwant %s", strategy, env["KUSO_SOURCE_POLICY"], want)
		}
		if !strings.Contains(c.Args[0], "--source-policy-file /tmp/kuso-source-policy.json") {
			t.Errorf("%s: buildctl does not get the policy", strategy)
		}
	}
}

// The policy against the buildkitd, registry and buildkitd.toml host kuso
// runs: another project's image is denied however the Dockerfile spells it;
// the project's own images, its cache legs and Docker Hub keep working.
func TestSourcePolicy_Docker(t *testing.T) {
	t.Parallel()
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("KUSO_TEST_DOCKER is set but docker is not on PATH")
	}
	run := func(args ...string) (string, error) {
		out, err := exec.Command(docker, args...).CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) {
		t.Helper()
		if out, err := run(args...); err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
	}
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		f := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	host := strings.TrimSuffix(builds.RegistryHost, ":5000")
	write("buildkitd.toml", "[registry."+`"`+builds.RegistryHost+`"`+"]\n  http = true\n  insecure = true\n")
	write("policy.json", sourcePolicy("alpha"))
	write("f", "x")

	id := fmt.Sprintf("kuso-srcpol-%d", rand.Int64())
	must("network", "create", id)
	t.Cleanup(func() { _, _ = run("network", "rm", id) })
	must("run", "-d", "--rm", "--name", id+"-reg", "--network", id, "--network-alias", host, "registry:3.1.5")
	t.Cleanup(func() { _, _ = run("rm", "-f", id+"-reg") })
	must("run", "-d", "--rm", "--privileged", "--name", id+"-bk", "--network", id, "--tmpfs", "/var/lib/buildkit:exec",
		"-v", dir+":/w:ro", defaultBuildkitImage, "--config", "/w/buildkitd.toml")
	t.Cleanup(func() { _, _ = run("rm", "-f", id+"-bk") })
	for i := 0; ; i++ {
		if _, err := run("exec", id+"-bk", "buildctl", "debug", "workers"); err == nil {
			break
		}
		if i == 30 {
			t.Fatal("buildkitd did not start")
		}
		time.Sleep(time.Second)
	}
	build := func(name, dockerfile string, args ...string) (string, error) {
		write(name+"/Dockerfile", dockerfile)
		write(name+"/f", "x")
		return run(append([]string{"exec", id + "-bk", "buildctl", "build", "--frontend", "dockerfile.v0",
			"--local", "context=/w/" + name, "--local", "dockerfile=/w/" + name, "--progress", "plain"}, args...)...)
	}
	push := func(ref string) string {
		return "type=image,name=" + builds.RegistryHost + "/" + ref + ",push=true,oci-mediatypes=false,registry.insecure=true"
	}
	for _, ref := range []string{"beta/web:1", "alphabet/web:1", "alpha/base:1"} {
		if out, err := build("seed", "FROM scratch\nCOPY f /f\n", "--output", push(ref)); err != nil {
			t.Fatalf("seed %s: %v\n%s", ref, err, out)
		}
	}
	const policy = "--source-policy-file"
	denied := map[string]string{
		"from":     "FROM " + builds.RegistryHost + "/beta/web:1\n",
		"split":    "ARG A=kuso-reg\nARG B=istry.kuso.svc.cluster.local:5000\nFROM ${A}${B}/beta/web:1\n",
		"copyfrom": "FROM scratch\nCOPY --from=" + builds.RegistryHost + "/beta/web:1 /f /g\n",
		"prefix":   "FROM " + builds.RegistryHost + "/alphabet/web:1\n",
		"deep":     "FROM " + builds.RegistryHost + "/beta/web/deep:1\n",
	}
	for name, df := range denied {
		if out, err := build(name, df, policy, "/w/policy.json"); err == nil || !strings.Contains(out, "denied by policy") {
			t.Errorf("%s: want a policy denial, got %v\n%s", name, err, out)
		}
	}
	cache := "type=registry,ref=" + builds.RegistryHost + "/alpha/web:buildcache,registry.insecure=true"
	for i := range 2 {
		if out, err := build("own", "FROM "+builds.RegistryHost+"/alpha/base:1\nCOPY f /g\n", policy, "/w/policy.json",
			"--output", push(fmt.Sprintf("alpha/web:%d", i)), "--export-cache", cache+",mode=min", "--import-cache", cache); err != nil {
			t.Errorf("own project's image: %v\n%s", err, out)
		}
	}
	if out, err := build("hub", "FROM alpine:3.24\nRUN true\n", policy, "/w/policy.json"); err != nil {
		t.Errorf("Docker Hub image: %v\n%s", err, out)
	}
}
