package projects

import (
	"fmt"
	"testing"

	"kuso/server/internal/builds"
)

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
