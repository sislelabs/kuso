package kusoCli

import (
	"strings"
	"testing"
)

// "unknown flag" alone sent agents guessing (--follow on retry-release,
// --wait on service add); the error now names the nearest flag and --help.
func TestUnknownFlagSuggestsTheNearestOne(t *testing.T) {
	_, err := runRoot(t, "build", "retry-release", "p", "s", "b", "--folow")
	if err == nil || !strings.Contains(err.Error(), "did you mean --follow?") || !strings.Contains(err.Error(), "kuso build retry-release --help") {
		t.Fatalf("err = %v", err)
	}
	_, err = runRoot(t, "build", "retry-release", "p", "s", "b", "--zzzzzz")
	if err == nil || strings.Contains(err.Error(), "did you mean") || !strings.Contains(err.Error(), "--help") {
		t.Fatalf("err = %v", err)
	}
}
