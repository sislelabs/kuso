package kusoCli

import (
	"strings"
	"testing"
)

func TestRenderCrashWithoutALog(t *testing.T) {
	out := renderCrash(&crashReport{Pod: "p", Container: "app", LogUnavailable: true, TerminationMessage: "no DATABASE_URL\nbye"})
	for _, want := range []string{"log couldn't be read", "  no DATABASE_URL\n  bye"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if out := renderCrash(&crashReport{Pod: "p", Container: "app", Log: []string{"boom"}, TerminationMessage: "x"}); strings.Contains(out, "termination message") {
		t.Errorf("shown next to a log:\n%s", out)
	}
}
