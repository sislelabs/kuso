package kube

import "strings"

// BumpBranchPrefix is the branch prefix Renovate opens dependency bump
// PRs from.
const BumpBranchPrefix = "renovate/"

// IsBumpBranch reports whether branch is a dependency bump PR's head.
func IsBumpBranch(branch string) bool {
	return len(branch) > len(BumpBranchPrefix) && strings.HasPrefix(branch, BumpBranchPrefix)
}
