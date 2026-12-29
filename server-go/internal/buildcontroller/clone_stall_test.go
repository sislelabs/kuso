package buildcontroller

import (
	"bufio"
	"context"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// A git host that accepts the connection and then sends nothing must fail
// the clone instead of holding the build for the Job's hour (exec-5).
func TestCloneScript_StalledHostFails(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = bufio.NewReader(c).ReadString('\n'); time.Sleep(time.Minute); c.Close() }()
		}
	}()
	b := baseBuild()
	b.Spec.GithubInstallationID = 0
	b.Spec.Repo = &kube.KusoRepoRef{URL: "http://" + l.Addr().String() + "/app.git"}
	c := renderCloneContainer("b1", b)
	script := strings.ReplaceAll(c.Args[0], "/workspace", t.TempDir())
	if !strings.Contains(script, "GIT_HTTP_LOW_SPEED_TIME=180") {
		t.Fatal("clone script sets no git low-speed limit")
	}
	script = strings.ReplaceAll(script, "GIT_HTTP_LOW_SPEED_TIME=180", "GIT_HTTP_LOW_SPEED_TIME=2")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	start := time.Now()
	out, err := cmd.CombinedOutput()
	if err == nil || ctx.Err() != nil {
		t.Fatalf("clone from a stalled host: err %v after %s, want a prompt failure\n%s", err, time.Since(start), out)
	}
	t.Logf("failed after %s:\n%s", time.Since(start).Round(time.Second), out)
}
