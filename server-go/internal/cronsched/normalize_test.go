package cronsched

import (
	"errors"
	"testing"
	"time"
)

func TestNormalize(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"0 3 * * 7":          "0 3 * * 0",
		"0 3 * * 5-7":        "0 3 * * 5,6,0",
		"0 3 * * SAT-7":      "0 3 * * 6,0",
		"0 3 * * 1,7":        "0 3 * * 1,0",
		"0 3 * * 1-7/2":      "0 3 * * 1,3,5,0",
		"0 3 * * 7/2":        "0 3 * * 0",
		"0 3 * * 0-7":        "0 3 * * 0,1,2,3,4,5,6",
		"  0  3 * * MON-FRI": "0 3 * * MON-FRI",
		"0 3 ? * 1":          "0 3 * * 1",
		"*/7 * * * *":        "*/7 * * * *",
		"@Daily ":            "@daily",
	} {
		got, err := Normalize(in)
		if err != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, err, want)
			continue
		}
		a, _ := Parse(in)
		b, err := Parse(got)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 11, 11, 10, 7, 0, 0, time.UTC)
		for range 10 {
			x, y := a.Next(at), b.Next(at)
			if !x.Equal(y) {
				t.Errorf("%q runs at %v, %q at %v", in, x, got, y)
			}
			at = x
		}
	}
	for _, in := range []string{"", "0 25 * * *", "99 3 * * *", "0 3 0 * *", "0 3 * * 8", "0 3 * * 5-1", "---- 3 * * *", "0 3 * *", "@every 5m", "*/0 * * * *"} {
		if got, err := Normalize(in); !errors.Is(err, ErrInvalid) {
			t.Errorf("Normalize(%q) = %q, %v; want ErrInvalid", in, got, err)
		}
	}
}

// Kubernetes ends an open weekday range at Saturday: 1/2 is 1, 3 and 5.
func TestOpenWeekdayRangeEndsAtSaturday(t *testing.T) {
	t.Parallel()
	s, err := Parse("0 0 * * 1/2")
	if err != nil {
		t.Fatal(err)
	}
	friday := time.Date(2026, 11, 13, 1, 0, 0, 0, time.UTC)
	if got, want := s.Next(friday), time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("Next = %v, want Monday %v", got, want)
	}
}
