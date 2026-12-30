package forecast

import (
	"math"
	"testing"
	"time"
)

func series(now time.Time, n int, step time.Duration, start, perStep float64) []Sample {
	out := make([]Sample, n)
	for i := range n {
		out[i] = Sample{At: now.Add(-time.Duration(n-1-i) * step), Used: start + float64(i)*perStep}
	}
	return out
}

func TestFit_GrowingDiskFullDate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	// 1 GiB per day for 7 days, ending at 80 of 100.
	s := series(now, 8, 24*time.Hour, 73, 1)
	r := Fit(s, 100, now)
	if !r.Enough || r.FullAt == nil || r.Days != 20 {
		t.Fatalf("fit = %+v", r)
	}
	if r.PerDay < 0.99 || r.PerDay > 1.01 {
		t.Fatalf("perDay = %v", r.PerDay)
	}
}

func TestFit_FlatOrShrinkingNeverFills(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, per := range []float64{0, -1} {
		r := Fit(series(now, 10, 2*time.Hour, 50, per), 100, now)
		if r.FullAt != nil || r.Days != -1 || !r.Enough {
			t.Fatalf("per=%v fit = %+v", per, r)
		}
	}
}

func TestFit_TooLittleData(t *testing.T) {
	t.Parallel()
	now := time.Now()
	if r := Fit(series(now, 5, 6*time.Hour, 50, 5), 100, now); r.Enough || r.FullAt != nil {
		t.Fatalf("5 samples fit = %+v", r)
	}
	if r := Fit(series(now, 20, 10*time.Minute, 50, 5), 100, now); r.Enough {
		t.Fatalf("3h span fit = %+v", r)
	}
}

func TestFit_BeyondHorizonIsQuiet(t *testing.T) {
	t.Parallel()
	now := time.Now()
	r := Fit(series(now, 8, 24*time.Hour, 10, 0.1), 100, now)
	if r.FullAt != nil {
		t.Fatalf("~900 days out should not forecast: %+v", r)
	}
}

func TestFit_AlreadyFullIsZeroDays(t *testing.T) {
	t.Parallel()
	now := time.Now()
	r := Fit(series(now, 8, 24*time.Hour, 95, 1), 100, now)
	if r.FullAt == nil || r.Days != 0 {
		t.Fatalf("fit = %+v", r)
	}
}

// Only amd64 turns the overflow into a past date; arm64 saturates.
func TestFit_NearlyFlatLineIsQuiet(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, perStep := range []float64{1, 1e-6} {
		r := Fit(series(now, 8, 24*time.Hour, 24<<20, perStep), 5<<30, now)
		if r.FullAt != nil || r.Days != -1 {
			t.Fatalf("perStep=%v fit = %+v", perStep, r)
		}
	}
}

// The kubelet's image GC keeps a node's disk between 80% and 85%: it climbs
// to the high mark and drops back. Whatever the cycle length and wherever
// the window starts in it, that must not read as "full within a week".
func TestFit_ImageGCSawtoothIsNotSoon(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	const capacity, step = 100.0, 5 * time.Minute
	for period := 12 * time.Hour; period <= 30*24*time.Hour; period += 12 * time.Hour {
		for phase := 0.0; phase < 1; phase += 0.05 {
			var samples []Sample
			for at := now.Add(-Window); !at.After(now); at = at.Add(step) {
				_, frac := math.Modf(float64(at.Sub(now.Add(-Window)))/float64(period) + phase)
				samples = append(samples, Sample{At: at, Used: 80 + 5*frac})
			}
			if r := Fit(samples, capacity, now); r.Soon() {
				t.Fatalf("period %s phase %.2f: %s", period, phase, r.Text())
			}
		}
	}
}
