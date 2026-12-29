package kube

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A replica has to fail the proxy's check at once. Waiting out the check
// timeout left it in rotation for seconds after its address appeared, and
// writes sent to it were refused with READONLY.
func TestRedisHAProxyRulesOutReplicasAtOnce_Docker(t *testing.T) {
	docker := requireDocker(t)
	ensureImage(t, docker, "redis:7-alpine")
	ensureImage(t, docker, "haproxy:3.0-alpine")
	cfg := renderRedisHA(t)["ConfigMap/test-addon-conf"].Data["haproxy.cfg"]
	id := fmt.Sprintf("kuso-redisha-%d", time.Now().UnixNano())
	run := func(args ...string) string {
		out, _ := exec.Command(docker, args...).CombinedOutput()
		return string(out)
	}
	t.Cleanup(func() {
		run("rm", "-fv", id+"-0", id+"-1", id+"-proxy")
		run("network", "rm", id)
	})
	run("network", "create", id)
	pod := func(n string, extra ...string) {
		host := "test-addon-" + n + ".test-addon.k8s"
		out, err := exec.Command(docker, append([]string{"run", "-d", "--name", id + "-" + n, "--network", id, "--network-alias", host,
			"redis:7-alpine", "redis-server", "--requirepass", "pw", "--masterauth", "pw"}, extra...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	pod("1")
	pod("0", "--replicaof", "test-addon-1.test-addon.k8s 6379")
	cli := func(n string, args ...string) string {
		return run(append([]string{"exec", id + "-" + n, "redis-cli", "-a", "pw", "--no-auth-warning"}, args...)...)
	}
	waitFor(t, "the replica syncs", func() bool { return strings.Contains(cli("0", "INFO", "replication"), "master_link_status:up") })

	out, err := exec.Command(docker, "run", "-d", "--name", id+"-proxy", "--network", id, "-e", "REDIS_PASSWORD=pw", "-e", "DNS_SUFFIX=k8s", "-e", "CFG="+cfg,
		"haproxy:3.0-alpine", "sh", "-c", `printf '%s\n' "$CFG" > /tmp/h.cfg && exec haproxy -db -f /tmp/h.cfg`).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	logs := func() string { return run("logs", id+"-proxy") }
	waitFor(t, "the proxy rules the replica out", func() bool { return strings.Contains(logs(), "Server master/redis-0 is DOWN") })
	if l := logs(); strings.Contains(l, "timeout") {
		t.Errorf("a check waited for its timeout:\n%s", l)
	}
	if got := cli("1", "-h", id+"-proxy", "SET", "k", "v"); !strings.Contains(got, "OK") {
		t.Errorf("a write through the proxy: %s\n%s", got, logs())
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; !ok(); i++ {
		if i > 100 {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
