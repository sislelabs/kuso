package projects

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

func TestStopProject_SkipsTheRecycleBin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	binned := seedService("p", "old", kube.KusoServiceSpec{Project: "p", Stopped: true})
	binned.obj.SetAnnotations(map[string]string{kube.AnnInBin: "item"})
	s := fakeService(t, seedProject("p", kube.KusoProjectSpec{}), binned,
		seedService("p", "web", kube.KusoServiceSpec{Project: "p"}),
		seedEnv("p", "web", "production", "main", "p-web-production"))
	if err := s.StopProject(ctx, "p"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := s.StartProject(ctx, "p"); err != nil {
		t.Fatalf("start: %v", err)
	}
	for name, want := range map[string]bool{"web": false, "old": true} {
		if svc, err := s.GetService(ctx, "p", name); err != nil || svc.Spec.Stopped != want {
			t.Errorf("%s: stopped=%v err=%v, want %v", name, svc.Spec.Stopped, err, want)
		}
	}
}
