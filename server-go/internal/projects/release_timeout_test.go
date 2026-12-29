package projects

import (
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

func TestReleaseTimeoutSeconds(t *testing.T) {
	old := &kube.KusoReleaseSpec{TimeoutSeconds: 9000}
	for _, c := range []struct {
		want int
		cur  *kube.KusoReleaseSpec
		out  int
	}{{0, nil, 900}, {7200, nil, 7200}, {7201, nil, 0}, {9000, old, 9000}, {9001, old, 0}} {
		got, err := releaseTimeoutSeconds(c.want, c.cur)
		if got != c.out || (c.out == 0) != errors.Is(err, ErrInvalid) {
			t.Errorf("%d over %+v: %d, %v; want %d", c.want, c.cur, got, err, c.out)
		}
	}
}
