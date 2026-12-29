package previewdb

import (
	"context"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func existingPRClone() *kube.KusoAddon {
	a := addonCR("alpha", "pg-pr-7", "postgres")
	a.Labels[kube.LabelEnv] = "preview-pr-7"
	a.Labels[previewPRLabel] = "7"
	return a
}

func stagingPGClone() *kube.KusoAddon {
	a := addonCR("alpha", "pg-staging", "postgres")
	a.Labels[kube.LabelEnv] = "staging"
	a.Annotations = map[string]string{envGroupSourceAddonAnnotation: "alpha-pg"}
	return a
}

var prOpts = EnvAddonOpts{Kinds: []string{"postgres"}, SeedAll: true, SeedFromScope: "staging", NameSuffix: "-pr-7", PreviewPR: "7"}

// ISO-4: a preview's postgres clone is never a dump of production. With no
// seed-from env, or one without a clone of the source, it starts empty.
func TestEnsureEnvAddons_PreviewNeverSeedsFromProduction(t *testing.T) {
	t.Parallel()
	for _, seedFrom := range []string{"", "production", "staging"} {
		c, dyn := newTestCloner(t, "alpha", addonCR("alpha", "pg", "postgres"))
		c.Namespace = "kuso"
		c.Kube.Clientset = kubefake.NewSimpleClientset()
		c.BaseCtx = cancelledCtx()
		opts := prOpts
		opts.SeedFromScope = seedFrom
		if _, err := c.EnsureEnvAddons(context.Background(), "alpha", "preview-pr-7", opts); err != nil {
			t.Fatalf("seedFrom=%q: %v", seedFrom, err)
		}
		clone := getAddon(t, dyn, "alpha-pg-pr-7")
		if clone == nil {
			t.Fatalf("seedFrom=%q: clone not created", seedFrom)
		}
		if got := clone.Annotations[seedPendingAnnotation]; got != "" {
			t.Fatalf("seedFrom=%q: preview clone seeded from %q, want empty", seedFrom, got)
		}
	}
}

// A PR push re-runs EnsurePRAddons against the clone that already exists.
// It must not re-seed it: that pg_dump --clean'd the source over whatever
// the reviewers had in the preview, once per push.
func TestEnsureEnvAddons_ExistingCloneIsNotReseeded(t *testing.T) {
	t.Parallel()
	c, dyn := newTestCloner(t, "alpha", addonCR("alpha", "pg", "postgres"), existingPRClone(), stagingPGClone())
	c.Namespace = "kuso"
	c.Kube.Clientset = kubefake.NewSimpleClientset()
	c.BaseCtx = cancelledCtx()

	if _, err := c.EnsureEnvAddons(context.Background(), "alpha", "preview-pr-7", prOpts); err != nil {
		t.Fatalf("EnsureEnvAddons: %v", err)
	}
	if got := getAddon(t, dyn, "alpha-pg-pr-7").Annotations[seedPendingAnnotation]; got != "" {
		t.Fatalf("existing clone was re-seeded (seed-pending=%q)", got)
	}

	resync := prOpts
	resync.Resync = true
	if _, err := c.EnsureEnvAddons(context.Background(), "alpha", "preview-pr-7", resync); err != nil {
		t.Fatalf("EnsureEnvAddons resync: %v", err)
	}
	if got := getAddon(t, dyn, "alpha-pg-pr-7").Annotations[seedPendingAnnotation]; got != "alpha-pg-staging" {
		t.Fatalf("explicit resync: seed-pending=%q, want alpha-pg-staging", got)
	}
}

// --seed-from staging must dump staging's clone, not production.
func TestEnsureEnvAddons_SeedFromScopeUsesThatEnvsClone(t *testing.T) {
	t.Parallel()
	staging := addonCR("alpha", "pg-staging", "postgres")
	staging.Labels[kube.LabelEnv] = "staging"
	staging.Annotations = map[string]string{envGroupSourceAddonAnnotation: "alpha-pg"}
	c, dyn := newTestCloner(t, "alpha", addonCR("alpha", "pg", "postgres"), staging)
	c.Namespace = "kuso"
	c.Kube.Clientset = kubefake.NewSimpleClientset()
	c.BaseCtx = cancelledCtx()

	if _, err := c.EnsureEnvAddons(context.Background(), "alpha", "qa", EnvAddonOpts{
		Kinds: []string{"postgres"}, SeedAll: true, SeedFromScope: "staging",
	}); err != nil {
		t.Fatalf("EnsureEnvAddons: %v", err)
	}
	if got := getAddon(t, dyn, "alpha-pg-qa").Annotations[seedPendingAnnotation]; got != "alpha-pg-staging" {
		t.Fatalf("seed source = %q, want alpha-pg-staging", got)
	}
}

// With no re-seed, the push's new image still has to be migrated against the
// kept clone (the build poller skips release Jobs for previews).
func TestWatchAndMigrate_MigratesOnlyOnNewImage(t *testing.T) {
	t.Parallel()
	env := previewEnvCR("alpha-web-pr-7", []string{"alpha-pg-pr-7-conn"}, []string{"migrate"}, "new")
	env.Labels = map[string]string{kube.LabelEnv: "preview-pr-7"}
	c := newFakeCloner(t, &env)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	c.watchAndMigrate(ctx, "kuso", "alpha", "preview-pr-7", "alpha-pg-pr-7", map[string]string{"alpha-web-pr-7": "new"}, nil, 10*time.Millisecond)
	jobs, _ := c.Kube.Clientset.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
	if len(jobs.Items) != 0 {
		t.Fatalf("unchanged image migrated: %d jobs", len(jobs.Items))
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel2()
	c.watchAndMigrate(ctx2, "kuso", "alpha", "preview-pr-7", "alpha-pg-pr-7", map[string]string{"alpha-web-pr-7": "old"}, nil, 10*time.Millisecond)
	jobs, _ = c.Kube.Clientset.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
	if len(jobs.Items) != 1 {
		t.Fatalf("new image: %d migrate jobs, want 1", len(jobs.Items))
	}
}

// r9h A9H-2: a seed that cannot start is recorded on the clone, so status
// and needs can say the environment runs on an empty database; the next
// seed clears it.
func TestEnsureEnvAddons_RecordsAFailedSeed(t *testing.T) {
	t.Parallel()
	c, dyn := newTestCloner(t, "alpha", addonCR("alpha", "pg", "postgres"))
	c.Namespace = "kuso"
	c.Kube.Clientset = kubefake.NewSimpleClientset()
	c.BaseCtx = cancelledCtx()
	opts := EnvAddonOpts{Kinds: []string{"postgres"}, SeedAll: true, SeedFromScope: "staging"}
	if _, err := c.EnsureEnvAddons(context.Background(), "alpha", "qa", opts); err != nil {
		t.Fatalf("EnsureEnvAddons: %v", err)
	}
	if state, reason := kube.SeedStateOf(getAddon(t, dyn, "alpha-pg-qa").Annotations); state != kube.SeedFailed || !strings.Contains(reason, "staging has no copy of pg") {
		t.Fatalf("seed = %q %q, want failed", state, reason)
	}
	c.markSeedPending(context.Background(), "kuso", "alpha-pg-qa", "alpha-pg")
	if state, _ := kube.SeedStateOf(getAddon(t, dyn, "alpha-pg-qa").Annotations); state != kube.SeedRunning {
		t.Fatalf("after a new seed started: %q, want running", state)
	}
}

// ops-4: a push keeps the preview's old image until its build is done, so a
// seed that finishes first meets the old image. The new one still needs its
// migration.
func TestMigrateAfterSeed_AlsoMigratesTheNextImage(t *testing.T) {
	t.Parallel()
	env := previewEnvCR("alpha-web-pr-7", []string{"alpha-pg-pr-7-conn"}, []string{"migrate"}, "old")
	env.Labels = map[string]string{kube.LabelEnv: "preview-pr-7"}
	c := newFakeCloner(t, &env)
	c.migrateEvery = 5 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.BaseCtx = ctx
	images := make(chan string, 8)
	c.Kube.Clientset.(*kubefake.Clientset).PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		j := a.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
		images <- j.Spec.Template.Spec.Containers[0].Image
		return false, nil, nil
	})
	next := func() string {
		select {
		case img := <-images:
			return img
		case <-time.After(5 * time.Second):
			return "no migration"
		}
	}
	c.migrateAfterSeed(ctx, "kuso", "alpha", "preview-pr-7", "alpha-pg-pr-7", 1)
	if got := next(); got != "registry/app:old" {
		t.Fatalf("after the seed: %s", got)
	}
	if _, err := c.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", env.Name, func(e *kube.KusoEnvironment) error {
		e.Spec.Image.Tag = "new"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := next(); got != "registry/app:new" {
		t.Errorf("after the build: %s, want a migration of the new image", got)
	}
}
