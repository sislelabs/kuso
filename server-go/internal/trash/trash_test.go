package trash

import (
	"testing"
	"time"
)

func TestParseRetention(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]time.Duration{"": DefaultRetention, "0": 0, "2d": 48 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := ParseRetention(in); err != nil || got != want {
			t.Errorf("ParseRetention(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"soon", "-1h", "xd"} {
		if _, err := ParseRetention(in); err == nil {
			t.Errorf("ParseRetention(%q) took it", in)
		}
	}
}
