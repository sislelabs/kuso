package db

import (
	"testing"
	"time"
)

func TestSampleWait(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for age, want := range map[time.Duration]time.Duration{
		time.Minute: 4 * time.Minute, 5 * time.Minute: 0, time.Hour: 0,
		-time.Minute: 0, // a clock that was ahead
	} {
		if got := sampleWait(now.Add(-age), now, 5*time.Minute); got != want {
			t.Errorf("newest sample %s ago: wait %s, want %s", age, got, want)
		}
	}
}
