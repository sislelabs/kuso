package handlers

import (
	"regexp"
	"strings"
	"testing"
)

// The pr-1 matcher used to be "<ns>-<env>.*" with no separator, so it
// also counted pr-10..pr-19 traffic.
func TestEnvTraefikMatcher_AnchorsEnvName(t *testing.T) {
	t.Parallel()
	m := envTraefikMatcher("kuso-orchid", "orchid-api-pr-1")
	// The matcher is embedded in a PromQL string; undo that escaping.
	re := regexp.MustCompile("^" + strings.ReplaceAll(m, `\\`, `\`) + "$")
	if !re.MatchString("kuso-orchid-orchid-api-pr-1-http@kubernetes") {
		t.Errorf("own env not matched by %q", m)
	}
	for _, sibling := range []string{"kuso-orchid-orchid-api-pr-10-http@kubernetes", "kuso-orchid-orchid-api-pr-1-eu-http@kubernetes"} {
		if re.MatchString(sibling) {
			t.Errorf("%s matched by pr-1 matcher %q", sibling, m)
		}
	}
}
