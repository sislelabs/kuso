package failures

import (
	"strings"
	"testing"
)

func TestClassify_BuildPathMissing(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"sh: cd: line 0: can't cd to /workspace/src/apps/web: No such file or directory",
		"/bin/sh: cd: can't cd to /workspace/src/apps/web: No such file or directory",
		"bash: line 1: cd: /workspace/src/apps/web: No such file or directory",
	} {
		c := Classify([]string{line}, Signal{})
		if c.Kind != KindBuildPathNotFound || !strings.Contains(c.Summary, " apps/web ") {
			t.Errorf("%q classified as %s %q", line, c.Kind, c.Summary)
		}
	}
}

func TestClassify_LostBuilderIsNotTheCode(t *testing.T) {
	t.Parallel()
	log := []string{"npm error code ELIFECYCLE"}
	if c := Classify(log, Signal{Reason: ReasonContainerLost, ExitCode: 255}); c.Kind != KindBuildInterrupted {
		t.Errorf("kind = %s, want %s", c.Kind, KindBuildInterrupted)
	}
	if c := Classify(log, Signal{Reason: "Error", ExitCode: 255}); c.Kind == KindBuildInterrupted {
		t.Error("a build command's own exit 255 was put down to the server")
	}
}
