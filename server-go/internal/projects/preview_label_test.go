package projects

import (
	"errors"
	"strings"
	"testing"
)

func TestValidatePreviewLabel(t *testing.T) {
	t.Parallel()
	if got, err := validatePreviewLabel("  needs preview "); err != nil || got != "needs preview" {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{strings.Repeat("x", 51), "pre\nview"} {
		if _, err := validatePreviewLabel(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: err = %v, want ErrInvalid", bad, err)
		}
	}
}
