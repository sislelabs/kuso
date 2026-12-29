package kube

import "testing"

func TestIsBumpBranch(t *testing.T) {
	t.Parallel()
	for branch, want := range map[string]bool{
		"renovate/next-15.x": true,
		"renovate/":          false,
		"main":               false,
		"feature/renovate/x": false,
		"Renovate/next-15.x": false,
		"":                   false,
	} {
		if got := IsBumpBranch(branch); got != want {
			t.Errorf("IsBumpBranch(%q) = %v, want %v", branch, got, want)
		}
	}
}
