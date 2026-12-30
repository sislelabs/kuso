package builds

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// Rollback re-points an env CR at a prior SUCCEEDED build's image —
// the user-facing "roll back to a known-good deploy" path. These tests
// pin its branches: a succeeded build patches the env image; anything
// else refuses (rather than silently deploying a half-built or missing
// image). Driven through the public Service.Rollback against a fake
// apiserver.

// seedSucceededBuild creates a KusoBuild stamped phase=succeeded with a
// resolved image, mirroring what the poller writes on a clean build.
func seedSucceededBuild(project, service, name, repo, tag string) seed {
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   "kuso",
			Annotations: map[string]string{annPhase: "succeeded"},
		},
		Spec: kube.KusoBuildSpec{
			Project: project,
			Service: project + "-" + service,
			Image:   &kube.KusoImage{Repository: repo, Tag: tag},
		},
	}
	return seedBuild(b)
}

// Every refusal must error (wantIs, when set, pins the sentinel) and,
// where checkEnv is set, must leave that env off the build's image.
func TestRollback_Refuses(t *testing.T) {
	t.Parallel()
	webSeeds := func(extra ...seed) []seed {
		return append([]seed{seedService("alpha", "web"), seedProductionEnv("alpha", "web")}, extra...)
	}
	cases := []struct {
		name                    string
		seeds                   []seed
		project, service, build string
		wantIs                  error
		checkEnv, forbiddenTag  string
	}{
		{
			name: "non-succeeded build",
			seeds: webSeeds(seedBuild(&kube.KusoBuild{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-failed", Namespace: "kuso",
					Annotations: map[string]string{annPhase: "failed"}},
				Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web",
					Image: &kube.KusoImage{Repository: "reg/alpha/web", Tag: "failsha"}},
			})),
			project: "alpha", service: "web", build: "alpha-web-failed",
		},
		{
			name: "succeeded build with no image",
			seeds: webSeeds(seedBuild(&kube.KusoBuild{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-noimg", Namespace: "kuso",
					Annotations: map[string]string{annPhase: "succeeded"}},
				Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web"}, // Image nil
			})),
			project: "alpha", service: "web", build: "alpha-web-noimg",
		},
		{
			// No RecordLookup wired → a NotFound build CR with no archive
			// fallback must surface an error, not patch the env.
			name:    "missing build",
			seeds:   webSeeds(),
			project: "alpha", service: "web", build: "alpha-web-ghost",
		},
		{
			name:    "other project's build",
			seeds:   webSeeds(seedSucceededBuild("beta", "api", "beta-api-abc", "reg/beta/api", "abcdef012345")),
			project: "alpha", service: "web", build: "beta-api-abc",
			wantIs:   ErrNotFound,
			checkEnv: "alpha-web-production", forbiddenTag: "abcdef012345",
		},
		{
			name:    "same project, other service's build",
			seeds:   webSeeds(seedSucceededBuild("alpha", "worker", "alpha-worker-abc", "reg/alpha/worker", "abcdef012345")),
			project: "alpha", service: "web", build: "alpha-worker-abc",
			wantIs: ErrNotFound,
		},
		{
			// "foo"+"bar-api" and "foo-bar"+"api" derive the same env CR name; the
			// env must still be refused when it belongs to the other project.
			name: "env owned by overlapping project",
			seeds: []seed{
				seedService("foo-bar", "api"),
				seedProductionEnv("foo-bar", "api"),
				seedSucceededBuild("foo", "bar-api", "foo-bar-api-abc", "reg/foo/bar-api", "abcdef012345"),
			},
			project: "foo", service: "bar-api", build: "foo-bar-api-abc",
			wantIs:   ErrNotFound,
			checkEnv: "foo-bar-api-production", forbiddenTag: "abcdef012345",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeService(t, tc.seeds...)
			_, err := s.Rollback(context.Background(), tc.project, tc.service, "production", tc.build, RollbackOptions{})
			if err == nil || (tc.wantIs != nil && !errors.Is(err, tc.wantIs)) {
				t.Fatalf("Rollback(%s/%s, %s): err = %v, want refusal (%v)", tc.project, tc.service, tc.build, err, tc.wantIs)
			}
			if tc.checkEnv == "" {
				return
			}
			env, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", tc.checkEnv)
			if err != nil {
				t.Fatalf("get env: %v", err)
			}
			if env.Spec.Image != nil && env.Spec.Image.Tag == tc.forbiddenTag {
				t.Errorf("%s was repointed at the refused build's image", tc.checkEnv)
			}
		})
	}
}

// BLD-23: a build whose promotion hold expired is stamped cancelled, and
// its message says to deploy it with `kuso build rollback`. Rollback
// refused every non-succeeded build, so that advice always failed.
func TestRollback_AcceptsHoldExpiredBuild(t *testing.T) {
	t.Parallel()
	mk := func(name string, ann map[string]string) seed {
		return seedBuild(&kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Annotations: ann},
			Spec: kube.KusoBuildSpec{
				Project: "alpha", Service: "alpha-web",
				Image: &kube.KusoImage{Repository: "reg/alpha/web", Tag: name},
			},
		})
	}
	s := fakeService(t,
		seedService("alpha", "web"),
		seedProductionEnv("alpha", "web"),
		mk("alpha-web-held", map[string]string{annPhase: "cancelled", annHoldExpired: "2026-10-07T00:00:00Z"}),
		mk("alpha-web-cancelled", map[string]string{annPhase: "cancelled"}),
	)
	env, err := s.Rollback(context.Background(), "alpha", "web", "production", "alpha-web-held", RollbackOptions{})
	if err != nil {
		t.Fatalf("Rollback to a hold-expired build: %v", err)
	}
	if env.Spec.Image == nil || env.Spec.Image.Tag != "alpha-web-held" {
		t.Errorf("env image = %+v", env.Spec.Image)
	}
	if _, err := s.Rollback(context.Background(), "alpha", "web", "production", "alpha-web-cancelled", RollbackOptions{}); err == nil {
		t.Error("Rollback accepted a plain cancelled build")
	}
}

func TestCancel_RefusesOtherProjectsBuild(t *testing.T) {
	t.Parallel()
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "beta-api-run", Namespace: "kuso"},
		Spec: kube.KusoBuildSpec{
			Project: "beta",
			Service: "beta-api",
			Image:   &kube.KusoImage{Repository: "reg/beta/api", Tag: "abc"},
		},
	}
	s := fakeService(t, seedBuild(b))
	if err := s.Cancel(context.Background(), "alpha", "web", "beta-api-run"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Cancel of beta's build via alpha: want ErrNotFound, got %v", err)
	}
	got, err := s.Kube.GetKusoBuild(context.Background(), "kuso", "beta-api-run")
	if err != nil {
		t.Fatalf("get build: %v", err)
	}
	if buildPhase(got) == "cancelled" {
		t.Error("beta's build was cancelled via alpha")
	}
}

// B-04: a hold-expired build never ran its release hook. Rolling an env
// that has one onto it would skip the migration, so Rollback refuses.
func TestRollback_RefusesHoldExpiredBuildWhenEnvHasReleaseHook(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedService("alpha", "web"),
		seedEnvWithRelease("alpha", "web", []string{"sh", "-c", "migrate up"}),
		seedBuild(&kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-held", Namespace: "kuso",
				Annotations: map[string]string{annPhase: "cancelled", annHoldExpired: "2026-10-07T00:00:00Z"}},
			Spec: kube.KusoBuildSpec{
				Project: "alpha", Service: "alpha-web",
				Image: &kube.KusoImage{Repository: "reg/alpha/web", Tag: "held"},
			},
		}),
	)
	_, err := s.Rollback(context.Background(), "alpha", "web", "production", "alpha-web-held", RollbackOptions{})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("Rollback to never-promoted build with a release hook: want ErrInvalid, got %v", err)
	}
	env, gerr := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if gerr != nil {
		t.Fatal(gerr)
	}
	if env.Spec.Image != nil && env.Spec.Image.Tag == "held" {
		t.Errorf("env patched to the un-migrated image: %+v", env.Spec.Image)
	}
}

// A worker reusing web's image (fromService) stayed on the bad build
// after web was rolled back.
func TestRollback_MovesFromServiceWorkers(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedService("alpha", "web"),
		seedProductionEnv("alpha", "web"),
		seedWorkerService("alpha", "jobs", "web"),
		seedProductionEnv("alpha", "jobs"),
		seedService("alpha", "other"),
		seedProductionEnv("alpha", "other"),
		seedSucceededBuild("alpha", "web", "alpha-web-oldsha", "reg/alpha/web", "oldsha123456"),
	)
	if _, err := s.Rollback(context.Background(), "alpha", "web", "production", "alpha-web-oldsha", RollbackOptions{}); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	worker, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-jobs-production")
	if err != nil {
		t.Fatalf("get worker env: %v", err)
	}
	if worker.Spec.Image == nil || worker.Spec.Image.Tag != "oldsha123456" {
		t.Errorf("worker image = %+v, want tag oldsha123456", worker.Spec.Image)
	}
	if worker.Annotations[annPromotedBuild] != "alpha-web-oldsha" {
		t.Errorf("worker promoted-build = %q, want alpha-web-oldsha", worker.Annotations[annPromotedBuild])
	}
	other, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-other-production")
	if err != nil {
		t.Fatalf("get other env: %v", err)
	}
	if other.Spec.Image != nil && other.Spec.Image.Tag == "oldsha123456" {
		t.Error("unrelated service was moved onto the rolled-back image")
	}
}

// BLD-2: deleting feat/x in repo A must not cancel repo B's feat/x build
// in the same project.
func TestCancelBuildsForRepoRef_OnlyThatRepo(t *testing.T) {
	t.Parallel()
	mk := func(name, service, repoURL string) seed {
		return seedBuild(&kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "shop"},
			},
			Spec: kube.KusoBuildSpec{
				Project: "shop", Service: "shop-" + service, Branch: "feat/checkout",
				Repo:  &kube.KusoRepoRef{URL: repoURL},
				Image: &kube.KusoImage{Repository: "reg/shop/" + service, Tag: "abc"},
			},
		})
	}
	s := fakeService(t,
		mk("shop-api-1", "api", "https://github.com/Acme/API.git"),
		mk("shop-web-1", "web", "https://github.com/acme/web"),
	)
	n, err := s.CancelBuildsForRepoRef(context.Background(), "shop", "acme/api", "feat/checkout", "ref deleted")
	if err != nil || n != 1 {
		t.Fatalf("CancelBuildsForRepoRef = (%d, %v), want (1, nil)", n, err)
	}
	for name, want := range map[string]bool{"shop-api-1": true, "shop-web-1": false} {
		b, err := s.Kube.GetKusoBuild(context.Background(), "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		if got := buildPhase(b) == "cancelled"; got != want {
			t.Errorf("%s cancelled = %v, want %v", name, got, want)
		}
	}
}

// change-2: deleting a branch leaves the repo's other branches building,
// production's included.
func TestCancelBuildsForRepoRef_OnlyThatBranch(t *testing.T) {
	t.Parallel()
	mk := func(name, branch string) seed {
		return seedBuild(&kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop"}},
			Spec: kube.KusoBuildSpec{
				Project: "shop", Service: "shop-api", Branch: branch,
				Repo:  &kube.KusoRepoRef{URL: "https://github.com/acme/api"},
				Image: &kube.KusoImage{Repository: "reg/shop/api", Tag: "abc"},
			},
		})
	}
	s := fakeService(t, mk("shop-api-feat", "feat/checkout"), mk("shop-api-main", "main"))
	n, err := s.CancelBuildsForRepoRef(context.Background(), "shop", "acme/api", "feat/checkout", "ref deleted")
	if err != nil || n != 1 {
		t.Fatalf("CancelBuildsForRepoRef = (%d, %v), want (1, nil)", n, err)
	}
	for name, want := range map[string]bool{"shop-api-feat": true, "shop-api-main": false} {
		b, err := s.Kube.GetKusoBuild(context.Background(), "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		if got := buildPhase(b) == "cancelled"; got != want {
			t.Errorf("%s cancelled = %v, want %v", name, got, want)
		}
	}
}

// A deploy hook's branch delete cancels that service's builds of the branch
// on any git host, and nothing else.
func TestCancelBranchBuilds(t *testing.T) {
	t.Parallel()
	mk := func(name, service, branch string, mut func(*kube.KusoBuild)) seed {
		b := &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "shop", kube.LabelService: "shop-" + service}},
			Spec: kube.KusoBuildSpec{
				Project: "shop", Service: "shop-" + service, Branch: branch,
				Repo:  &kube.KusoRepoRef{URL: "https://gitea.example.com/acme/api"},
				Image: &kube.KusoImage{Repository: "reg/shop/" + service, Tag: "abc"},
			},
		}
		if mut != nil {
			mut(b)
		}
		return seedBuild(b)
	}
	s := fakeService(t,
		mk("api-staging", "api", "staging", nil),
		mk("api-main", "api", "main", nil),
		mk("web-staging", "web", "staging", nil),
		mk("api-preview", "api", "staging", func(b *kube.KusoBuild) { b.Annotations = map[string]string{AnnPreviewEnv: "shop-api-pr-3"} }),
	)
	n, err := s.CancelBranchBuilds(context.Background(), "shop", "api", "staging", "branch deleted")
	if err != nil || n != 1 {
		t.Fatalf("CancelBranchBuilds = (%d, %v), want (1, nil)", n, err)
	}
	for _, name := range []string{"api-staging", "api-main", "web-staging", "api-preview"} {
		b, err := s.Kube.GetKusoBuild(context.Background(), "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		if got := buildPhase(b) == "cancelled"; got != (name == "api-staging") {
			t.Errorf("%s cancelled = %v", name, got)
		}
	}
}

// Cancelling blanks the image tag, which a release retry needs.
func TestCancel_LeavesAReleaseFailedBuildRetryable(t *testing.T) {
	t.Parallel()
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-1", Namespace: "kuso", Annotations: map[string]string{annPhase: "release-failed"}},
		Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Image: &kube.KusoImage{Repository: "reg/alpha/web", Tag: "abc"}},
	}
	s := fakeService(t, seedBuild(b))
	if err := s.Cancel(context.Background(), "alpha", "web", "alpha-web-1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if got, _ := s.Kube.GetKusoBuild(context.Background(), "kuso", "alpha-web-1"); got.Spec.Image.Tag != "abc" {
		t.Errorf("image tag = %q, want it kept", got.Spec.Image.Tag)
	}
}
