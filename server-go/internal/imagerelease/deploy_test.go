package imagerelease

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/releaserun"
)

type okRunner struct{ runs int }

func (c *okRunner) Run(context.Context, string, *kube.KusoEnvironment, *kube.KusoImage) (releaserun.Result, error) {
	c.runs++
	return releaserun.Result{Outcome: releaserun.OutcomeSucceeded, JobName: "j"}, nil
}

func TestRelease_SnapshotPrecedesTheHookAndPromotionIsReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, c := range []struct {
		name    string
		snapErr error
		live    bool
	}{{"snapshot taken", nil, true}, {"snapshot failed", errors.New("no bucket"), false}} {
		kc := fakeKube(t, seedEnv("alpha-web-production", kube.KusoEnvironmentSpec{
			Project: "alpha", Service: "alpha-web", Kind: "production",
			SnapshotBeforeDeploy: true,
			Release:              &kube.KusoReleaseSpec{Command: []string{"migrate"}},
			Image:                &kube.KusoImage{Repository: "r", Tag: "v1"},
			PendingImage:         &kube.KusoImage{Repository: "r", Tag: "v2", Digest: digest, DigestRef: "r:v2"},
		}))
		if _, err := kc.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error {
			e.Annotations = map[string]string{kube.AnnPendingBuild: "b7"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		run := &okRunner{}
		snaps, promoted := 0, ""
		w := &Watcher{Kube: kc, Namespace: "kuso", Logger: slog.Default(), Release: run,
			Snapshot: func(context.Context, string, *kube.KusoEnvironment) ([]string, error) { snaps++; return nil, c.snapErr },
			OnPromoted: func(_ context.Context, e *kube.KusoEnvironment, img kube.KusoImage, build string) error {
				promoted = e.Name + " " + img.Ref() + " " + build
				return nil
			},
		}
		if err := w.reconcileOnce(ctx); err != nil {
			t.Fatal(err)
		}
		w.wait()
		env, _ := kc.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
		if snaps != 1 || (run.runs == 1) != c.live {
			t.Errorf("%s: snapshots %d, hook runs %d", c.name, snaps, run.runs)
		}
		if !c.live {
			if env.Spec.Image.Tag != "v1" || env.Spec.PendingImage == nil || env.Annotations[AnnFailedAttempts] != "1" || promoted != "" {
				t.Errorf("%s: %+v %v", c.name, env.Spec, env.Annotations)
			}
			continue
		}
		if env.Spec.Image.Ref() != "r:v2@"+digest || env.Annotations[kube.AnnPromotedBuild] != "b7" || env.Annotations[kube.AnnPendingBuild] != "" {
			t.Errorf("%s: %+v %v", c.name, env.Spec.Image, env.Annotations)
		}
		if promoted != "alpha-web-production r:v2@"+digest+" b7" {
			t.Errorf("%s: reported %q", c.name, promoted)
		}
	}
}

type scriptedRunner struct{ errs []error }

func (r *scriptedRunner) Run(context.Context, string, *kube.KusoEnvironment, *kube.KusoImage) (releaserun.Result, error) {
	err := r.errs[0]
	r.errs = r.errs[1:]
	return releaserun.Result{Outcome: releaserun.OutcomeSucceeded}, err
}

// A hook still running when the watcher's time ran out is picked up again
// without a second snapshot; one that never started gets a fresh one.
func TestRelease_ResumedHookIsNotSnapshottedAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		err  error
		want int
	}{{context.DeadlineExceeded, 1}, {addonop.ErrBusy, 2}} {
		kc := fakeKube(t, seedEnv("alpha-web-production", kube.KusoEnvironmentSpec{
			Project: "alpha", Service: "alpha-web", Kind: "production", SnapshotBeforeDeploy: true,
			Release:      &kube.KusoReleaseSpec{Command: []string{"migrate"}},
			PendingImage: &kube.KusoImage{Repository: "r", Tag: "v2"},
		}))
		snaps := 0
		w := &Watcher{Kube: kc, Namespace: "kuso", Logger: slog.Default(), Release: &scriptedRunner{errs: []error{c.err, nil}},
			Snapshot: func(context.Context, string, *kube.KusoEnvironment) ([]string, error) { snaps++; return nil, nil }}
		for range 2 {
			if err := w.reconcileOnce(ctx); err != nil {
				t.Fatal(err)
			}
			w.wait()
		}
		if snaps != c.want {
			t.Errorf("after %v: %d snapshots, want %d", c.err, snaps, c.want)
		}
	}
}
