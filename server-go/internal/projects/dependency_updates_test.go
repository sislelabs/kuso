package projects

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

func TestUpdateProject_DependencyUpdates(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}))
	off, am := false, "off"
	if _, err := s.Update(context.Background(), "alpha", UpdateProjectRequest{
		DependencyUpdates: &DependencyUpdatesPatch{Enabled: &off, Automerge: &am},
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, err := s.Get(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	d := got.Spec.DependencyUpdates
	if d == nil || d.Enabled == nil || *d.Enabled || d.Automerge != "off" {
		t.Errorf("dependencyUpdates = %+v, want enabled=false automerge=off", d)
	}
}

func TestPatchService_DependencyUpdatesInvalidAutomerge(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Port: 8080, Runtime: "dockerfile"}),
	)
	bad := "major"
	_, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{
		DependencyUpdates: &DependencyUpdatesPatch{Automerge: &bad},
	})
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
	if _, err := s.Update(context.Background(), "alpha", UpdateProjectRequest{
		DependencyUpdates: &DependencyUpdatesPatch{Automerge: &bad},
	}); !errors.Is(err, ErrInvalid) {
		t.Errorf("project err = %v, want ErrInvalid", err)
	}
}

func TestPatchService_DependencyUpdatesClear(t *testing.T) {
	t.Parallel()
	off := false
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{
			Port: 8080, Runtime: "dockerfile",
			DependencyUpdates: &kube.KusoDependencyUpdates{Enabled: &off, Automerge: "all"},
		}),
	)
	svc, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{
		DependencyUpdates: &DependencyUpdatesPatch{Clear: true},
	})
	if err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	if svc.Spec.DependencyUpdates != nil {
		t.Errorf("dependencyUpdates = %+v, want nil", svc.Spec.DependencyUpdates)
	}
}
