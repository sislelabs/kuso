package projects

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

// A path that asks the database restarted every replica 30s into an outage of
// it. Services that already have a check keep their timing.
func TestEditedHealthcheck_FirstCheckIsPatient(t *testing.T) {
	saved := func(liveness int32) *kube.KusoHealthcheck {
		return &kube.KusoHealthcheck{Path: "/health", LivenessFailureThreshold: liveness}
	}
	for _, c := range []struct {
		name string
		cur  *kube.KusoHealthcheck
		want kube.KusoHealthcheck
		out  int32
	}{
		{"first check", nil, kube.KusoHealthcheck{Path: "/health"}, 12},
		{"first, own period", nil, kube.KusoHealthcheck{Path: "/health", PeriodSeconds: 25}, 5},
		{"first, own threshold", nil, kube.KusoHealthcheck{Path: "/health", FailureThreshold: 2}, 0},
		{"edit of an old one", saved(0), kube.KusoHealthcheck{Path: "/ready"}, 0},
		{"edit keeps it", saved(12), kube.KusoHealthcheck{Path: "/ready"}, 12},
		{"edit sets it", saved(12), kube.KusoHealthcheck{Path: "/ready", LivenessFailureThreshold: 4}, 4},
	} {
		got, err := editedHealthcheck(c.cur, c.want)
		if err != nil || got.LivenessFailureThreshold != c.out {
			t.Errorf("%s: %+v, %v; want threshold %d", c.name, got, err, c.out)
		}
	}
}

func TestStopGraceReachesTheEnvs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "jobs", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "jobs", "production", "main", "alpha-jobs-production"))
	if _, err := s.PatchService(ctx, "alpha", "jobs", PatchServiceRequest{StopGraceSeconds: new(601)}); err == nil {
		t.Error("601 seconds accepted, longer than a node drain waits")
	}
	if _, err := s.PatchService(ctx, "alpha", "jobs", PatchServiceRequest{StopGraceSeconds: new(300)}); err != nil {
		t.Fatal(err)
	}
	if env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-jobs-production"); err != nil || env.Spec.StopGraceSeconds != 300 {
		t.Errorf("env: %+v, %v", env, err)
	}
}
