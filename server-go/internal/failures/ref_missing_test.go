package failures

import (
	"strings"
	"testing"
)

// AG-L10: a branch that was never pushed isn't called deleted.
func TestRefDeletedWhileQueuedNamesTheBranch(t *testing.T) {
	t.Parallel()
	c := Classify([]string{"fatal: couldn't find remote ref refs/heads/typo"}, Signal{})
	RefDeletedWhileQueued(&c, "typo")
	if !strings.Contains(c.Summary, `Branch "typo" isn't in the repository`) || !strings.Contains(c.Summary, "never pushed") {
		t.Errorf("summary = %q", c.Summary)
	}
	if c.Remediation == nil || strings.Contains(c.Remediation.Title, "Nothing to fix") {
		t.Errorf("remediation = %+v", c.Remediation)
	}
}
