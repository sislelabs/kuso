package kusoCli

import (
	"bytes"
	"strings"
	"testing"
)

func TestPITRRestoreOutcome(t *testing.T) {
	if _, err := pitrRestoreOutcome("p", "db2", pitrRestoreResult{Phase: "failed", Message: "segment X is missing"}); err == nil || !strings.Contains(err.Error(), "segment X is missing") {
		t.Errorf("a failed restore must fail the command: %v", err)
	}
	msg, err := pitrRestoreOutcome("p", "db2", pitrRestoreResult{Phase: "done", SourceAddon: "p-db", TargetTime: "T", RecoveredTo: "R"})
	if err != nil || !strings.Contains(msg, "last transaction in the copy: R") {
		t.Errorf("%q %v", msg, err)
	}
}

func TestRenderPITRStatus(t *testing.T) {
	var b bytes.Buffer
	renderPITRStatus(&b, pitrStatus{Enabled: true, Supported: true, State: "behind", Detail: "no WAL archived for 20m0s",
		Windows: []pitrWindow{{Start: "A", End: "B"}, {Start: "C", End: "D"}}})
	for _, want := range []string{"behind", "no WAL archived", "A  to  B", "C  to  D"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
	b.Reset()
	renderPITRStatus(&b, pitrStatus{Supported: false, Reason: "HA postgres"})
	if !strings.Contains(b.String(), "HA postgres") || strings.Contains(b.String(), "restorable") {
		t.Errorf("unsupported:\n%s", b.String())
	}
}
