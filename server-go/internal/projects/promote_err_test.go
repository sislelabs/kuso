package projects

import (
	"errors"
	"fmt"
	"testing"

	"kuso/server/internal/builds"
)

func TestPromotionErrOnePrefix(t *testing.T) {
	t.Parallel()
	err := promotionErr(fmt.Errorf("%w: staging runs no kuso build", builds.ErrInvalid))
	if !errors.Is(err, ErrInvalid) || err.Error() != "projects: invalid: staging runs no kuso build" {
		t.Fatalf("got %q", err)
	}
}
