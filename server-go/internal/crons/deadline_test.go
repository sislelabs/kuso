package crons

import (
	"errors"
	"testing"
	"time"
)

func TestDefaultActiveDeadline_UnparseableFallsBackTo24h(t *testing.T) {
	t.Parallel()
	if got := defaultActiveDeadline(0, "@reboot", time.Now()); got != 86400 {
		t.Errorf("got %d, want 86400", got)
	}
}

// A default deadline follows the schedule it came from; one that was asked
// for, or removed, stays.
func TestUpdate_DefaultDeadlineFollowsTheSchedule(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		from, to    string
		asked, want int
	}{
		{"0 3 * * *", "*/5 * * * *", 0, 600},
		{"*/5 * * * *", "0 3 * * *", 0, 86400},
		{"0 3 * * *", "*/5 * * * *", 1800, 1800},
	} {
		s := egressFixture(t, false, false)
		if _, err := s.Add(t.Context(), "alpha", "web", CreateCronRequest{Name: "job", Schedule: c.from, Command: []string{"echo"}, ActiveDeadlineSeconds: c.asked}); err != nil {
			t.Fatal(err)
		}
		cr, err := s.Update(t.Context(), "alpha", "web", "job", UpdateCronRequest{Schedule: &c.to})
		if err != nil {
			t.Fatal(err)
		}
		if got := cr.Spec.ActiveDeadlineSeconds; got != c.want {
			t.Errorf("%s -> %s (asked %d): deadline %d, want %d", c.from, c.to, c.asked, got, c.want)
		}
	}
}

func TestUpdate_RefusesANegativeDeadline(t *testing.T) {
	t.Parallel()
	s := egressFixture(t, false, false)
	if _, err := s.Add(t.Context(), "alpha", "web", CreateCronRequest{Name: "job", Schedule: "0 3 * * *", Command: []string{"echo"}}); err != nil {
		t.Fatal(err)
	}
	v := -1
	if _, err := s.Update(t.Context(), "alpha", "web", "job", UpdateCronRequest{ActiveDeadlineSeconds: &v}); !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
}
