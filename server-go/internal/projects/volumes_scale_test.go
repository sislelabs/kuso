package projects

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

// BLOB-9: a ReadWriteOnce volume on a service that runs, or autoscales
// to, more than one replica gives the extra pods the same disk.
func TestPatchService_RejectsSingleWriterVolumeOnScaledService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	one, three := 1, 3
	newSvc := func(scaleMax int) *Service {
		sc := &kube.KusoScaleSpec{Max: scaleMax}
		sc.SetMin(1)
		return fakeService(t,
			seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com"}),
			seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000, Scale: sc}),
		)
	}
	rwo := []VolumePatch{{Name: "data", MountPath: "/data", SizeGi: 1}}
	if _, err := newSvc(5).PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &rwo}); !errors.Is(err, ErrInvalid) {
		t.Errorf("RWO volume on an autoscaled service: err=%v, want invalid", err)
	}
	rwx := []VolumePatch{{Name: "data", MountPath: "/data", SizeGi: 1, AccessMode: "RWX"}}
	if _, err := newSvc(5).PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &rwx}); err != nil {
		t.Errorf("RWX volume on an autoscaled service: %v", err)
	}
	s := newSvc(1)
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &rwo}); err != nil {
		t.Fatalf("RWO volume on a single replica: %v", err)
	}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &one, Max: &three}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("scaling a service with an RWO volume to 3: err=%v, want invalid", err)
	}
}

func TestAddService_SingleWriterVolumeDefaultsToOneReplica(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"},
		BaseDomain:  "alpha.example.com",
	}))
	svc, err := s.AddService(ctx, "alpha", CreateServiceRequest{
		Name: "web", Runtime: "dockerfile", Port: 3000,
		Volumes: []VolumePatch{{Name: "data", MountPath: "/data", SizeGi: 1}},
	})
	if err != nil {
		t.Fatalf("AddService: %v", err)
	}
	if svc.Spec.Scale == nil || svc.Spec.Scale.Max > 1 {
		t.Errorf("scale = %+v, want a single replica", svc.Spec.Scale)
	}
	if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{
		Name: "api", Runtime: "dockerfile", Port: 3000, Scale: &ServiceScale{Max: 4},
		Volumes: []VolumePatch{{Name: "data", MountPath: "/data", SizeGi: 1}},
	}); !errors.Is(err, ErrInvalid) {
		t.Errorf("explicit max 4 with an RWO volume: err=%v, want invalid", err)
	}
}

// Services created before BLOB-9 often pair an RWO volume with the old
// autoscale default; an unrelated scale edit on them must keep working.
func TestPatchService_GrandfathersExistingVolumeScaleConflict(t *testing.T) {
	t.Parallel()
	sc := &kube.KusoScaleSpec{Max: 5}
	sc.SetMin(1)
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com"}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000, Scale: sc,
			Volumes: []kube.KusoVolume{{Name: "data", MountPath: "/data", SizeGi: 1}}}),
	)
	one, three := 1, 3
	if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &one, Max: &three}}); err != nil {
		t.Errorf("scale edit on a pre-existing RWO+autoscale service: %v", err)
	}
}

func TestScaleMinAboveStoredMaxIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sc := &kube.KusoScaleSpec{Max: 2}
	sc.SetMin(1)
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com", DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000, Scale: sc}),
	)
	one, five := 1, 5
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &five}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("min 5 over max 2: err=%v, want invalid", err)
	}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &five, Max: &five}}); err != nil {
		t.Errorf("min and max together: %v", err)
	}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Max: &one}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("max 1 under min 5: err=%v, want invalid", err)
	}
	svc, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "big", Runtime: "dockerfile", Port: 3000, Scale: &ServiceScale{Min: intp(8)}})
	if err != nil || svc.Spec.Scale.Max != 8 {
		t.Errorf("create with min 8 and no max: %+v, %v; want max 8", svc, err)
	}
	if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "bad", Runtime: "dockerfile", Port: 3000, Scale: &ServiceScale{Min: intp(8), Max: 2}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("create with min 8, max 2: err=%v, want invalid", err)
	}
}

func TestService_RejectsPortOutOfRange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com", DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
	)
	for _, port := range []int32{-1, 65536} {
		if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port}); !errors.Is(err, ErrInvalid) {
			t.Errorf("patch port %d: err=%v, want invalid", port, err)
		}
		if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "bad", Runtime: "dockerfile", Port: port}); !errors.Is(err, ErrInvalid) {
			t.Errorf("create with port %d: err=%v, want invalid", port, err)
		}
	}
	top := int32(65535)
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &top}); err != nil {
		t.Errorf("patch port 65535: %v", err)
	}
}
