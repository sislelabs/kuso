package builds

import (
	"context"
	"testing"
)

// SCL-4: a build node that joins after boot raises the cap once the cap is
// sized again, without a restart.
func TestLoadSettings_RefreshedAdaptiveCap(t *testing.T) {
	t.Parallel()
	s := &Service{
		Settings:            stubSettings{view: BuildSettingsView{MaxConcurrent: 1}},
		MaxConcurrentBuilds: 4,
	}
	if got := s.loadSettings(context.Background()).MaxConcurrent; got != 4 {
		t.Fatalf("boot cap %d, want 4", got)
	}
	s.SetAdaptiveCap(8)
	s.InvalidateSettingsCache()
	if got := s.loadSettings(context.Background()).MaxConcurrent; got != 8 {
		t.Errorf("cap after the refresh %d, want 8", got)
	}
}
