package updater

import (
	"testing"
	"time"
)

func TestUpgradeBlockSaysWhenTheReleaseWaitEnds(t *testing.T) {
	t.Setenv("KUSO_UPDATE_CHANNEL", "")
	t.Setenv("KUSO_UPDATE_MIN_AGE_HOURS", "")
	s := &Service{Current: "v0.63.0"}
	published := time.Now().Add(-time.Hour).UTC()
	fresh := &Manifest{Version: "v0.63.1", PublishedAt: published}

	reason, until := s.upgradeBlock(fresh)
	if reason == "" || !until.Equal(published.Add(24*time.Hour)) {
		t.Fatalf("fresh release: reason %q, wait until %v, want %v", reason, until, published.Add(24*time.Hour))
	}
	// A breaking release needs a person whatever its age: no wait to name.
	breaking := &Manifest{Version: "v0.63.1", PublishedAt: published, Breaking: true}
	if reason, until := s.upgradeBlock(breaking); reason == "" || !until.IsZero() {
		t.Errorf("breaking release: reason %q, wait until %v, want no wait", reason, until)
	}
	old := &Manifest{Version: "v0.63.1", PublishedAt: time.Now().Add(-25 * time.Hour)}
	if reason, until := s.upgradeBlock(old); reason != "" || !until.IsZero() {
		t.Errorf("day-old release: reason %q, wait until %v, want neither", reason, until)
	}
}
