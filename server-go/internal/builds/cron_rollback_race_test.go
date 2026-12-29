package builds

import (
	"context"
	"log/slog"
	"testing"

	"kuso/server/internal/kube"
)

// CON-8: a rollback lands between a build's env write and its cron pass. The
// crons follow the env, whichever pass runs last.
func TestRepointCrons_FollowsTheEnvAcrossARollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		seedEnv("alpha", "web", "production", "main"),
		seedCron("alpha-web-sweeps", "alpha", "alpha-web", "service", "v1"),
	)
	setEnv := func(tag string) {
		if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error {
			e.Spec.Image = &kube.KusoImage{Repository: "r/web", Tag: tag}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	cron := func() string {
		c, err := s.Kube.GetKusoCron(ctx, "kuso", "alpha-web-sweeps")
		if err != nil {
			t.Fatal(err)
		}
		return c.Spec.Image.Tag
	}
	repoint := func(tag string) {
		if err := s.repointCrons(ctx, "kuso", "alpha", "web", kube.KusoImage{Repository: "r/web", Tag: tag}, slog.Default()); err != nil {
			t.Fatal(err)
		}
	}
	setEnv("v1") // build v2 promoted, then rolled back to v1
	repoint("v2")
	if cron() != "v1" {
		t.Errorf("cron on %s while production runs v1", cron())
	}
	setEnv("v2")
	repoint("v2")
	if cron() != "v2" {
		t.Errorf("cron on %s, want v2", cron())
	}
}
