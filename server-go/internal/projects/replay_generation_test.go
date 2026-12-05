package projects

import (
	"context"
	"testing"
	"time"

	"kuso/server/internal/kube"
)

// C-2: a service-wide image save whose production write failed is owed to
// the repair loop. A deploy to production after that save is newer: neither
// the deploy's own answer nor the replay may put the older save back.
func TestImageDeployAfterFailedSave_ReplayKeepsTheDeploy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, ask string }{
		{"new tag", "v3"},
		{"the tag it already runs", "v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := imageDeployService(t, nil, nil)
			saved := time.Now().Add(-time.Minute).UTC()
			if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(svc *kube.KusoService) error {
				svc.Spec.Image.Tag = "v2"
				p := pendingPropagation{ID: "failed-save", At: saved, Since: saved, Envs: []string{"alpha-web-production"}}
				p.set(svc, changedFields{Image: true})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DeployEnvImage(ctx, "alpha", "web", "production", DeployImageRequest{Tag: tc.ask, AllowExec: true}); err != nil {
				t.Fatal(err)
			}
			svc, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-web")
			if err != nil {
				t.Fatal(err)
			}
			if svc.Spec.Image.Tag != tc.ask {
				t.Errorf("service image = %s, want the deployed %s", svc.Spec.Image.Tag, tc.ask)
			}
			if err := s.repairService(ctx, svc, time.Now().Add(time.Hour)); err != nil {
				t.Fatal(err)
			}
			if got := envByName(t, s, "alpha", "web")["alpha-web-production"].Spec.Image.Tag; got != tc.ask {
				t.Errorf("after the replay production runs %s, want %s", got, tc.ask)
			}
		})
	}
}

// The replay itself compares too: an env deployed after the save keeps its
// image even when the service never learned of the deploy.
func TestPropagationReplay_SkipsImageOfEnvDeployedSince(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	saved := time.Now().Add(-time.Minute).UTC()
	s := imageDeployService(t, func(e *kube.KusoEnvironment) {
		e.Spec.Image.Tag = "v3"
		kube.StampPromotedAt(e, saved.Add(30*time.Second))
	}, nil)
	if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(svc *kube.KusoService) error {
		svc.Spec.Image.Tag = "v2"
		p := pendingPropagation{ID: "failed-save", At: saved, Since: saved, Envs: []string{"alpha-web-production"}}
		p.set(svc, changedFields{Image: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	svc, _ := s.Kube.GetKusoService(ctx, "kuso", "alpha-web")
	if err := s.repairService(ctx, svc, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := envByName(t, s, "alpha", "web")["alpha-web-production"].Spec.Image.Tag; got != "v3" {
		t.Errorf("replay put production on %s, want the newer deploy v3", got)
	}
}
