package projects

import (
	"testing"
)

// TestFilterEnvFromForSubscription_DropsUnsubscribed confirms the filter
// still WORKS: an UNsubscribed addon's conn (base or clone) is removed, and
// a subscribed-prefix lookalike ("database" vs subscribed "db") is not
// wrongly kept.
func TestFilterEnvFromForSubscription_DropsUnsubscribed(t *testing.T) {
	t.Parallel()
	project := "p"
	subscribed := []string{"db"}
	projectAddons := []string{"p-db-conn", "p-cache-conn", "p-database-conn"}
	in := []string{
		"p-db-conn",         // subscribed base → keep
		"p-db-staging-conn", // subscribed clone → keep
		"p-cache-conn",      // NOT subscribed → drop
		"p-database-conn",   // prefix lookalike, NOT "db-<scope>" → drop
		"p-shared",          // not an addon conn → keep
	}
	got := filterEnvFromForSubscription(in, subscribed, projectAddons, project)
	keep := map[string]bool{}
	for _, s := range got {
		keep[s] = true
	}
	if !keep["p-db-conn"] || !keep["p-db-staging-conn"] || !keep["p-shared"] {
		t.Errorf("subscribed base/clone or non-addon secret wrongly dropped: %v", got)
	}
	if keep["p-cache-conn"] {
		t.Errorf("unsubscribed p-cache-conn should be dropped: %v", got)
	}
	if keep["p-database-conn"] {
		t.Errorf("prefix lookalike p-database-conn should NOT match subscribed 'db': %v", got)
	}
}
