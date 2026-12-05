package projects

import (
	"errors"
	"fmt"
	"testing"

	"kuso/server/internal/builds"
)

func TestPromotionErrOnePrefix(t *testing.T) {
	t.Parallel()
	err := promotionErr(fmt.Errorf("%w: staging runs no kuso build", builds.ErrInvalid), true)
	if !errors.Is(err, ErrInvalid) || err.Error() != "projects: invalid: staging runs no kuso build" {
		t.Fatalf("got %q", err)
	}
}

// r9b:UX-promote: only a caller who may force is told to.
func TestPromotionErrOffersForceOnlyWhenAllowed(t *testing.T) {
	t.Parallel()
	refusal := fmt.Errorf("%w: build b1 is too old; rebuild the commit"+builds.OrForce, builds.ErrInvalid)
	if got := promotionErr(refusal, true).Error(); got != "projects: invalid: build b1 is too old; rebuild the commit, or force the promotion" {
		t.Errorf("admin: %q", got)
	}
	if got := promotionErr(refusal, false).Error(); got != "projects: invalid: build b1 is too old; rebuild the commit" {
		t.Errorf("editor: %q", got)
	}
}
