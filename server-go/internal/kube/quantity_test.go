package kube

import "testing"

func TestQuantities(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int64{
		"1234567n": 1, "999999n": 0, "1500u": 1, "250m": 250, "0.5": 500, "2": 2000, "": 0, "junk": 0,
	} {
		if got := CPUMilli(in); got != want {
			t.Errorf("CPUMilli(%q) = %d, want %d", in, got, want)
		}
	}
	// The three parsers this replaced disagreed on the fractions and on k, Pi
	// and Ei.
	for in, want := range map[string]int64{
		"1.5Gi": 3 << 29, "2k": 2000, "1Pi": 1 << 50, "1Ei": 1 << 60, "512M": 512_000_000, "1024Ki": 1 << 20, "77": 77, "": 0, "junk": 0,
	} {
		if got := QuantityBytes(in); got != want {
			t.Errorf("QuantityBytes(%q) = %d, want %d", in, got, want)
		}
	}
}
