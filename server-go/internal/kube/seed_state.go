package kube

// A database clone seeded from another environment's database (preview
// envs, `environment add --seed-from`) records the seed on its addon CR,
// so status reads can say whether the copy is still running, landed or
// failed without the seed's Job, which is reaped an hour after it ends.
const (
	// AnnSeedPending is the source addon (CR name) of a seed still owed.
	AnnSeedPending = "kuso.sislelabs.com/seed-pending"
	// AnnSeededAt (RFC3339) is when the seed's data landed.
	AnnSeededAt = "kuso.sislelabs.com/seeded-at"
	// AnnSeedFailed is why the last seed failed; cleared by the next one.
	AnnSeedFailed = "kuso.sislelabs.com/seed-failed"
)

// Seed states SeedStateOf reports.
const (
	SeedRunning   = "running"
	SeedSucceeded = "succeeded"
	SeedFailed    = "failed"
)

// SeedStateOf reads a clone's seed from its annotations: "" when it was
// never seeded (an empty database by choice).
func SeedStateOf(ann map[string]string) (state, reason string) {
	switch {
	case ann[AnnSeedFailed] != "":
		return SeedFailed, ann[AnnSeedFailed]
	case ann[AnnSeededAt] != "":
		return SeedSucceeded, ""
	case ann[AnnSeedPending] != "":
		return SeedRunning, ""
	}
	return "", ""
}
