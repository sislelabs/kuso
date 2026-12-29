package builds

import (
	"testing"
)

// TestPromotionBranchMatches_CronGuard pins the semantics promoteToCrons
// relies on: passing an empty envBranch means "production only", so a
// staging build must not repoint production crons.
func TestPromotionBranchMatches_CronGuard(t *testing.T) {
	t.Parallel()
	if promotionBranchMatches("staging", "", "main") {
		t.Error("a staging build was allowed to repoint production crons")
	}
	if promotionBranchMatches("feature/x", "", "main") {
		t.Error("a feature-branch build was allowed to repoint production crons")
	}
	if !promotionBranchMatches("main", "", "main") {
		t.Error("a production-branch build was blocked from repointing crons")
	}
	// An unset build branch keeps its historical pass-through behaviour.
	if !promotionBranchMatches("", "", "main") {
		t.Error("an unset build branch should not be blocked")
	}
}
