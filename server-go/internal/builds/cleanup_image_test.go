package builds

import (
	"testing"
	"time"

	"kuso/server/internal/kube"
)

func ts(sec int) time.Time { return time.Unix(int64(sec), 0) }

// Pull request and staging builds must not use up production's rollback
// images, and get a window of their own.
func TestImagesToUntag_ProductionKeepsItsOwnWindow(t *testing.T) {
	rec := func(tag, branch string, sec int, elsewhere bool) imageRetentionRecord {
		return imageRetentionRecord{buildName: tag, imageTag: tag, branch: branch, createdAt: ts(sec), succeeded: true, elsewhere: elsewhere}
	}
	byKey := map[svcKey][]imageRetentionRecord{{"p", "web"}: {
		rec("prod-old", "main", 1, false), rec("prod-prev", "main", 2, false), rec("prod-live", "main", 3, false),
		rec("staging-old", "dev", 4, false), rec("fork-main", "main", 5, true), rec("staging", "dev", 6, false),
	}}
	env := kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "p", Service: "p-web", Kind: "production", Branch: "main"}}
	markNonProduction(byKey, []kube.KusoEnvironment{env})
	got := map[string]bool{}
	for _, g := range imagesToUntag(byKey, 2, nil) {
		got[g.tag] = true
	}
	if len(got) != 2 || !got["prod-old"] || !got["staging-old"] {
		t.Fatalf("untagged %v, want prod-old and staging-old", got)
	}
}
