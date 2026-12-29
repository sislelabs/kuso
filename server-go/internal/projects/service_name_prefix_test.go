package projects

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

func TestRenameService_RefusesProjectPrefixedName(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("shop", kube.KusoProjectSpec{}),
		seedService("shop", "api", kube.KusoServiceSpec{Project: "shop"}),
	)
	_, err := s.RenameService(context.Background(), "shop", "api", "shop-web")
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("RenameService err = %v, want ErrInvalid", err)
	}
}
