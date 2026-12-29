package projects

import (
	"testing"
)

// nil = legacy mount-all; the list must pass through untouched.
func TestFilterEnvFromForSubscription_NilIsUnchanged(t *testing.T) {
	t.Parallel()

	current := []string{"gadgets-cache-conn", "gadgets-api-secrets"}
	got := filterEnvFromForSubscription(current, nil, []string{"gadgets-cache-conn", "gadgets-psdb-conn"}, "gadgets")

	if len(got) != len(current) {
		t.Errorf("nil subscription changed the list: %v", got)
	}
}
