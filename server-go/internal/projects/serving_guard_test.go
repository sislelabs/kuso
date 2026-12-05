package projects

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

// The deploy check's guard goes back after the rollout finished, when the
// version before has no pods left and the serving revert has nothing to
// go back to.
func TestGuardRevertAfterTheRolloutFinished(t *testing.T) {
	t.Parallel()
	s, op := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80})
	ctx := context.Background()
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "production", DeployImageRequest{Tag: "2", AllowExec: true}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 0)
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "production", DeployImageRequest{Tag: "3", AllowExec: true}); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 1)
	if plan, err := s.PlanServingRevert(ctx, "alpha", "web", "production"); err != nil || plan.Available {
		t.Fatalf("serving revert after the rollout finished: %+v %v", plan, err)
	}
	if _, err := s.GuardRevert(ctx, "alpha", "kuso", "alpha-web-production", "nginx:2"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a revert of an image the env no longer runs: %v, want a conflict", err)
	}
	if _, err := s.GuardRevert(ctx, "alpha", "kuso", "alpha-web-production", "nginx:3"); err != nil {
		t.Fatal(err)
	}
	if svc, env, _ := servingState3(t, s); svc.Image.Tag != "2" || env.Image.Tag != "2" {
		t.Errorf("image after the guard revert: %+v %+v", svc.Image, env.Image)
	}
}
