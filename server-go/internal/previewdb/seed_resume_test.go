package previewdb

import (
	"context"
	"slices"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// cancelledCtx returns an already-cancelled context. Used as the Cloner's
// BaseCtx in these tests so any seedAsync goroutine the code spawns exits
// on its first ctx-poll instead of grinding a 5-minute ready loop against
// the fake cluster.
func cancelledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// TestEnsureEnvAddons_StampsSeedPendingBeforeAsyncSeed is half of the
// restart-resume contract: the durable in-flight marker must be written
// BEFORE the async seed work starts. If the marker were written from
// inside the goroutine (or after it), a server restart between clone
// creation and the goroutine's first instruction would strand a
// half-seeded clone with no durable evidence that a seed was ever owed —
// exactly the gap ResumePendingSeeds exists to close.
func TestEnsureEnvAddons_StampsSeedPendingBeforeAsyncSeed(t *testing.T) {
	t.Parallel()
	c, dyn := newTestCloner(t, "alpha", addonCR("alpha", "pg", "postgres"), stagingPGClone())
	c.Namespace = "kuso" // newTestCloner builds the struct directly, skipping New()'s default
	c.Kube.Clientset = kubefake.NewSimpleClientset()
	c.BaseCtx = cancelledCtx() // seed goroutine exits immediately, never clears

	if _, err := c.EnsureEnvAddons(context.Background(), "alpha", "preview-pr-7", EnvAddonOpts{
		Kinds:         []string{"postgres"},
		SeedAll:       true,
		SeedFromScope: "staging",
		NameSuffix:    "-pr-7",
		PreviewPR:     "7",
	}); err != nil {
		t.Fatalf("EnsureEnvAddons: %v", err)
	}

	clone := getAddon(t, dyn, "alpha-pg-pr-7")
	if clone == nil {
		t.Fatal("clone alpha-pg-pr-7 not created")
	}
	if got := clone.Annotations[seedPendingAnnotation]; got != "alpha-pg-staging" {
		t.Fatalf("clone %s annotation = %q, want source FQN %q (marker must be durable before the async seed starts)",
			seedPendingAnnotation, got, "alpha-pg-staging")
	}
}

// TestResumePendingSeeds_RekicksInterruptedSeed is the restart scenario:
// a clone CR carries the seed-pending marker (the server died mid-seed),
// no seed Job ever completed. The boot sweep must re-kick seedAsync for
// it — and must leave clean addons (no marker) alone.
func TestResumePendingSeeds_RekicksInterruptedSeed(t *testing.T) {
	t.Parallel()
	pending := addonCR("alpha", "pg-pr-9", "postgres")
	pending.Labels[kube.LabelEnv] = "preview-pr-9"
	pending.Annotations = map[string]string{seedPendingAnnotation: "alpha-pg"}

	clean := addonCR("alpha", "pg", "postgres") // source addon, no marker

	c, dyn := newTestCloner(t, "alpha", pending, clean)
	c.Kube.Clientset = kubefake.NewSimpleClientset() // no seed Jobs exist
	c.BaseCtx = cancelledCtx()

	resumed := c.ResumePendingSeeds(context.Background())

	if len(resumed) != 1 || resumed[0] != "alpha-pg-pr-9" {
		t.Fatalf("resumed = %v, want [alpha-pg-pr-9] (interrupted seed must be re-kicked, clean addons skipped)", resumed)
	}
	// The marker must survive until the re-kicked seed actually completes —
	// clearing it on resume (rather than on completion) would re-open the
	// same restart gap one crash later.
	if a := getAddon(t, dyn, "alpha-pg-pr-9"); a == nil || a.Annotations[seedPendingAnnotation] != "alpha-pg" {
		t.Fatalf("seed-pending marker must persist until seed completion; got %+v", a)
	}
}

// waitForAddon polls until cond holds for the named addon, for the async
// migrate-then-clear the resume sweep runs.
func waitForAddon(t *testing.T, dyn *dynamicfake.FakeDynamicClient, name string, cond func(*kube.KusoAddon) bool) *kube.KusoAddon {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		a := getAddon(t, dyn, name)
		if (a != nil && cond(a)) || time.Now().After(deadline) {
			return a
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestResumePendingSeeds_CompletedSeedIsNoOp: the crash happened AFTER the
// seed Job succeeded but before the marker was cleared. Re-seeding here
// would pg_dump --clean over a live preview DB, so the sweep must observe
// the succeeded Job, record the seed as done, run the post-seed migration
// (which the crash may have skipped), clear the marker, and NOT re-seed.
func TestResumePendingSeeds_CompletedSeedIsNoOp(t *testing.T) {
	t.Parallel()
	pending := addonCR("alpha", "pg-pr-9", "postgres")
	pending.Labels[kube.LabelEnv] = "preview-pr-9"
	pending.Annotations = map[string]string{seedPendingAnnotation: "alpha-pg"}

	c, dyn := newTestCloner(t, "alpha", pending)
	// A seed Job for this clone already succeeded.
	c.Kube.Clientset = kubefake.NewSimpleClientset(&batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "alpha-pg-pr-9-seed-from-pg-1780000000",
			Namespace: "kuso",
			Labels: map[string]string{
				"kuso.sislelabs.com/role":        "preview-seed",
				"kuso.sislelabs.com/clone-addon": "pg-pr-9",
			},
		},
		Status: batchv1.JobStatus{Succeeded: 1},
	})

	if resumed := c.ResumePendingSeeds(context.Background()); len(resumed) != 0 {
		t.Fatalf("resumed = %v, want none (seed Job already succeeded; re-seeding would wipe the preview DB)", resumed)
	}
	a := waitForAddon(t, dyn, "alpha-pg-pr-9", func(a *kube.KusoAddon) bool {
		_, still := a.Annotations[seedPendingAnnotation]
		return !still
	})
	if a == nil {
		t.Fatal("clone alpha-pg-pr-9 missing")
	}
	if _, still := a.Annotations[seedPendingAnnotation]; still {
		t.Fatal("stale seed-pending marker must be cleared once the completed seed is migrated (else every boot re-checks it forever)")
	}
	if a.Annotations[seededAtAnnotation] == "" {
		t.Fatal("seed completion must be recorded on the clone so a later restart doesn't depend on the TTL'd Job")
	}
}

// DATA-6: the seed Job was TTL-reaped (1h) before the restart, but the
// clone records that the seed completed. The sweep must migrate, not
// re-seed: a re-seed `pg_dump --clean`s over the reviewers' data.
func TestResumePendingSeeds_SeededAtSurvivesJobTTL(t *testing.T) {
	t.Parallel()
	pending := addonCR("alpha", "pg-pr-9", "postgres")
	pending.Labels[kube.LabelEnv] = "preview-pr-9"
	pending.Annotations = map[string]string{
		seedPendingAnnotation: "alpha-pg",
		seededAtAnnotation:    "2026-10-01T00:00:00Z",
	}
	c, dyn := newTestCloner(t, "alpha", pending)
	mustSeed(t, dyn, kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-web-pr-9", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: "preview-pr-9"},
		},
		Spec: kube.KusoEnvironmentSpec{
			Kind:           "preview",
			EnvFromSecrets: []string{"alpha-pg-pr-9-conn"},
			Image:          &kube.KusoImage{Repository: "r", Tag: "abc"},
			Release:        &kube.KusoReleaseSpec{Command: []string{"migrate"}},
		},
	})
	cs := kubefake.NewSimpleClientset() // no seed Job: reaped by its TTL
	c.Kube.Clientset = cs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // stops the migrate goroutine's wait on the fake Job
	c.BaseCtx = ctx

	if resumed := c.ResumePendingSeeds(context.Background()); len(resumed) != 0 {
		t.Fatalf("resumed = %v, want none: a recorded seed must not be re-run", resumed)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		jobs, _ := cs.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
		var roles []string
		for _, j := range jobs.Items {
			roles = append(roles, j.Labels["kuso.sislelabs.com/role"])
		}
		if slices.Contains(roles, "preview-seed") {
			t.Fatalf("resume re-seeded a clone whose seed had completed: %v", roles)
		}
		if slices.Contains(roles, "preview-migrate") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no post-seed migrate Job created; jobs = %v", roles)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func runningJob(name, role string, extra map[string]string) *batchv1.Job {
	labels := map[string]string{"kuso.sislelabs.com/role": role, "kuso.sislelabs.com/clone-addon": "pg-pr-9"}
	for k, v := range extra {
		labels[k] = v
	}
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: labels}, Status: batchv1.JobStatus{Active: 1}}
}

func listJobs(t *testing.T, c *Cloner) []string {
	t.Helper()
	l, err := c.Kube.Clientset.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := range l.Items {
		out = append(out, l.Items[i].Name)
	}
	return out
}

// CON-10: the server restarted while the seed Job runs. A second
// `pg_dump --clean | psql` into the same database wrecks both.
func TestSeedAndMigrate_WaitsForRunningSeedJob(t *testing.T) {
	t.Parallel()
	const running = "alpha-pg-pr-9-seed-from-pg-1780000000"
	c, dyn := newTestCloner(t, "alpha", func() *kube.KusoAddon {
		a := addonCR("alpha", "pg-pr-9", "postgres")
		a.Labels[kube.LabelEnv] = "preview-pr-9"
		return a
	}())
	c.Namespace = "kuso"
	cs := kubefake.NewSimpleClientset(runningJob(running, "preview-seed", nil))
	c.Kube.Clientset = cs
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.seedAndMigrate(ctx, "kuso", "alpha", "alpha-pg", "alpha-pg-pr-9", "preview-pr-9") }()
	time.Sleep(200 * time.Millisecond)
	if got := listJobs(t, c); !slices.Equal(got, []string{running}) {
		t.Errorf("jobs = %v, want only the running seed", got)
	}
	job, _ := cs.BatchV1().Jobs("kuso").Get(ctx, running, metav1.GetOptions{})
	job.Status = batchv1.JobStatus{Succeeded: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}}}
	if _, err := cs.BatchV1().Jobs("kuso").UpdateStatus(ctx, job, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if a := getAddon(t, dyn, "alpha-pg-pr-9"); a.Annotations[seededAtAnnotation] == "" {
		t.Error("the adopted seed's completion was not recorded")
	}
}

// The migration has the same shape: the resumed one must not run beside the
// Job the previous process started.
func TestCreateMigrateJob_WaitsForRunningMigration(t *testing.T) {
	t.Parallel()
	c, _ := newTestCloner(t, "alpha")
	labels := map[string]string{"kuso.sislelabs.com/env": "alpha-web-preview-pr-9"}
	cs := kubefake.NewSimpleClientset(runningJob("old-migrate", "preview-migrate", labels))
	c.Kube.Clientset = cs
	next := runningJob("new-migrate", "preview-migrate", labels)
	done := make(chan error, 1)
	go func() { done <- c.createMigrateJob(context.Background(), "kuso", next) }()
	time.Sleep(200 * time.Millisecond)
	if got := listJobs(t, c); !slices.Equal(got, []string{"old-migrate"}) {
		t.Errorf("jobs = %v: second migration started beside the first", got)
	}
	job, _ := cs.BatchV1().Jobs("kuso").Get(context.Background(), "old-migrate", metav1.GetOptions{})
	job.Status = batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: "True"}}}
	if _, err := cs.BatchV1().Jobs("kuso").UpdateStatus(context.Background(), job, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := listJobs(t, c); !slices.Contains(got, "new-migrate") {
		t.Errorf("jobs = %v: migration never ran", got)
	}
}

// A seed on a replica that died is taken up by the leader once its lock runs
// out; one that is still running or that failed is left alone.
func TestResumeAbandonedSeeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pending := addonCR("alpha", "pg-pr-9", "postgres")
	pending.Labels[kube.LabelEnv] = "preview-pr-9"
	pending.Annotations = map[string]string{seedPendingAnnotation: "alpha-pg"}
	c, _ := newTestCloner(t, "alpha", pending)
	c.Kube.Clientset = kubefake.NewSimpleClientset()
	c.BaseCtx = cancelledCtx()
	if got := c.resumeAbandonedSeeds(ctx); len(got) != 0 {
		t.Fatalf("a failed seed was restarted: %v", got)
	}
	other, err := addonop.For(c.Kube).Lock(ctx, "kuso", "alpha-pg-pr-9", addonop.Restore, addonop.KeepTTL)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.resumeAbandonedSeeds(ctx); len(got) != 0 {
		t.Fatalf("another replica's running seed was started twice: %v", got)
	}
	other.Abandon(ctx)
	if got := c.resumeAbandonedSeeds(ctx); len(got) != 1 {
		t.Fatalf("resumed = %v, want the abandoned one", got)
	}
}
