package projects

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

// Sleep scales production to zero; a floor of two or more always-on
// replicas says the opposite. A patch that creates the pair is refused,
// whichever half it sets.
func TestPatchService_RefusesSleepWithMultiReplicaFloor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	on, two, one := true, 2, 1
	newSvc := func(min int, sleep bool) *Service {
		sc := &kube.KusoScaleSpec{Max: 5}
		sc.SetMin(min)
		return fakeService(t,
			seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com"}),
			seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000, Scale: sc, Sleep: &kube.KusoServiceSleep{Enabled: sleep}}),
		)
	}
	if _, err := newSvc(2, false).PatchService(ctx, "alpha", "web", PatchServiceRequest{Sleep: &PatchSleepRequest{Enabled: &on}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("sleep on with min 2: err=%v, want invalid", err)
	}
	if _, err := newSvc(1, true).PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &two}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("min 2 on a sleeping service: err=%v, want invalid", err)
	}
	if _, err := newSvc(1, false).PatchService(ctx, "alpha", "web", PatchServiceRequest{Sleep: &PatchSleepRequest{Enabled: &on}}); err != nil {
		t.Errorf("sleep on with min 1: %v", err)
	}
	// A service that already has the pair (set before this rule) can still
	// be fixed one half at a time.
	if _, err := newSvc(2, true).PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &one}}); err != nil {
		t.Errorf("fixing a pre-existing conflict: %v", err)
	}
	port := int32(8080)
	if _, err := newSvc(2, true).PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port}); err != nil {
		t.Errorf("unrelated edit on a pre-existing conflict: %v", err)
	}
}

func TestAddService_RefusesSleepWithMultiReplicaFloor(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"},
		BaseDomain:  "alpha.example.com",
	}))
	_, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name: "web", Runtime: "dockerfile", Port: 3000, Scale: &ServiceScale{Min: intp(3), Max: 3}, Sleep: &ServiceSleep{Enabled: true},
	})
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("create with sleep and min 3: err=%v, want invalid", err)
	}
}
