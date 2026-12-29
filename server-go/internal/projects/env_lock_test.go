package projects

import (
	"context"
	"errors"
	"testing"
	"time"

	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// The wait for a held env lock ends inside the request, as a conflict.
func TestLockEnv_BusyIsAConflictWithinTheRequest(t *testing.T) {
	t.Parallel()
	s := &Service{Kube: &kube.Client{Clientset: kubefake.NewSimpleClientset()}}
	if _, err := addonop.For(s.Kube).Lock(context.Background(), "kuso", "e", addonop.Delete, time.Hour); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), envLockAnswer+300*time.Millisecond)
	defer cancel()
	_, _, err := s.lockEnv(ctx, "kuso", "e", addonop.Delete)
	if !errors.Is(err, ErrConflict) || ctx.Err() != nil {
		t.Errorf("err = %v, ctx = %v", err, ctx.Err())
	}
}
