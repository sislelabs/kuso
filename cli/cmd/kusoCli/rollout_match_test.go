package kusoCli

import "testing"

// A service whose name starts with the project's (project ux6-app, its env
// group copy ux6-app-staging) is still the service named (the agent note in
// the round-6 UX review: build wait said it had no staging environment).
func TestEnvMatchesAServiceNamedLikeItsProject(t *testing.T) {
	for _, tc := range []struct {
		svc, group string
		services   []string
		want       bool
	}{
		{"ux6-app-staging", "staging", []string{"ux6-app-staging"}, true},
		{"ux6-app-staging", "staging", []string{"ux6-app"}, true},
		{"web", "production", []string{"shop-web"}, true},
		{"web", "production", []string{"api"}, false},
	} {
		project := "ux6-app"
		if tc.svc == "web" {
			project = "shop"
		}
		if got := envMatches(tc.svc, tc.group, project, tc.services, []string{tc.group}); got != tc.want {
			t.Errorf("%s (%s) for %v: %v, want %v", tc.svc, tc.group, tc.services, got, tc.want)
		}
	}
}
