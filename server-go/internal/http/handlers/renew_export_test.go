package handlers

import "time"

// SetTokenRenewTimingForTesting swaps the renew guard and overlap; the
// returned func restores them.
func SetTokenRenewTimingForTesting(minAge, overlap time.Duration) func() {
	oldAge, oldOverlap := renewMinAge, renewOverlap
	renewMinAge, renewOverlap = minAge, overlap
	return func() { renewMinAge, renewOverlap = oldAge, oldOverlap }
}
