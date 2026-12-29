package projects

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

// A min raised past the service's current max is refused without writing.
func TestValidatePatch_ScaleAgainstCurrentSpec(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080, Scale: &kube.KusoScaleSpec{Max: 3}}),
	)
	five, two := 5, 2
	if err := s.ValidatePatch(context.Background(), "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &five}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("min 5 over max 3: err = %v, want ErrInvalid", err)
	}
	if err := s.ValidatePatch(context.Background(), "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &two}}); err != nil {
		t.Fatalf("min 2 under max 3: %v", err)
	}
}
