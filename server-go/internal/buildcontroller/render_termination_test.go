package buildcontroller

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"kuso/server/internal/testsh"
)

// The pushed digest goes to the file the kubelet reads as the termination
// message. The script wrote /dev/termination-message, which no container
// has: every build log ended "can't create /dev/termination-message:
// Permission denied" and the digest never reached kuso-server that way.
func TestBuildkitScript_WritesTheKubeletTerminationLog(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	c := renderBuildkitContainer(baseBuild(), "dockerfile", corev1.ResourceRequirements{}, testBuildkitHost)
	if p := c.TerminationMessagePath; p != "" && p != corev1.TerminationMessagePathDefault {
		t.Fatalf("container sets terminationMessagePath %q", p)
	}
	script := c.Args[0]
	start := strings.Index(script, "record_digest() {")
	end := strings.Index(script[start:], "\n}\n")
	if start < 0 || end < 0 {
		t.Fatal("no record_digest in the build script")
	}
	fn := script[start : start+end+3]
	if !strings.Contains(fn, corev1.TerminationMessagePathDefault) {
		t.Fatalf("record_digest doesn't default to %s:\n%s", corev1.TerminationMessagePathDefault, fn)
	}

	// A path it can't write (no kubelet file) costs the build log nothing.
	requireTools(t, "sh")
	cmd := exec.Command("sh", "-c", fn+"PUSHED=sha256:1; record_digest")
	cmd.Env = []string{"KUSO_TERMINATION_LOG=" + filepath.Join(t.TempDir(), "missing", "term")}
	out, err := cmd.CombinedOutput()
	if err != nil || len(out) != 0 {
		t.Fatalf("unwritable termination log: err=%v output=%q", err, out)
	}
}
