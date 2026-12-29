package podusage

import (
	"testing"
	"time"
)

// The Metrics tab's 7d and 30d ranges drew the same 24h chart: history
// past Retention now comes from the persisted five-minute buckets.
func TestDownsample_PersistedWeekFillsTheRange(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	rng := 7 * 24 * time.Hour
	var raw []Sample
	for ts := now.Add(-rng); ts.Before(now); ts = ts.Add(BucketInterval) {
		raw = append(raw, Sample{T: ts.UnixMilli(), CPUMilli: 10, MemBytes: 100, Pods: 1})
	}
	h := Downsample(raw, BucketInterval, now, rng, 300)
	if n := len(h.Samples); n == 0 || n > 301 {
		t.Fatalf("got %d points, want 1..301", n)
	}
	if h.StepSeconds%int(BucketInterval.Seconds()) != 0 {
		t.Errorf("step %ds isn't a whole number of persisted buckets", h.StepSeconds)
	}
	span := time.Duration(h.Samples[len(h.Samples)-1].T-h.Samples[0].T) * time.Millisecond
	if span < rng-2*time.Duration(h.StepSeconds)*time.Second {
		t.Errorf("points span %v, want about %v", span, rng)
	}
	if h.Since == nil || *h.Since != raw[0].T {
		t.Errorf("since = %v, want the oldest bucket", h.Since)
	}
}
