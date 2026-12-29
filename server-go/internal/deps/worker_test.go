package deps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

const testNS = "kuso"

func toUnstructured(t *testing.T, obj any, kind string, gvr schema.GroupVersionResource) *unstructured.Unstructured {
	t.Helper()
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		t.Fatalf("to unstructured: %v", err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: gvr.Group, Version: gvr.Version, Kind: kind})
	return u
}

// fakeCluster seeds two projects on two installations; project "b" keeps
// its services in its own namespace so the cluster-wide list matters.
func fakeCluster(t *testing.T) (*kube.Client, *k8sfake.Clientset) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList",
		kube.GVRServices: "KusoServiceList",
		kube.GVRKuso:     "KusoList",
	})
	pa := proj("a", "https://github.com/o/ra", 7, nil)
	pa.Namespace = testNS
	pb := proj("b", "https://github.com/q/rb", 9, nil)
	pb.Namespace = testNS
	sa := svc("a", "web", nil, nil)
	sa.Namespace = testNS
	sa2 := svc("a", "api", &kube.KusoRepoRef{URL: "https://github.com/o/ra2"}, nil)
	sa2.Namespace = testNS
	sb := svc("b", "web", nil, nil)
	sb.Namespace = "kuso-b"
	for _, p := range []kube.KusoProject{pa, pb} {
		if err := dyn.Tracker().Create(kube.GVRProjects, toUnstructured(t, &p, "KusoProject", kube.GVRProjects), p.Namespace); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []kube.KusoService{sa, sa2, sb} {
		if err := dyn.Tracker().Create(kube.GVRServices, toUnstructured(t, &s, "KusoService", kube.GVRServices), s.Namespace); err != nil {
			t.Fatal(err)
		}
	}
	cs := k8sfake.NewSimpleClientset()
	return &kube.Client{Clientset: cs, Dynamic: dyn}, cs
}

type mintCall struct {
	inst  int64
	repos []string
}

type testWorker struct {
	*Worker
	now   time.Time
	beats int
	mints []mintCall
}

func newTestWorker(t *testing.T, enabled bool) (*testWorker, *k8sfake.Clientset) {
	t.Helper()
	kc, cs := fakeCluster(t)
	tw := &testWorker{now: time.Date(2026, 12, 7, 3, 1, 0, 0, time.UTC)}
	tw.Worker = &Worker{
		Kube:      kc,
		Namespace: testNS,
		Image:     "renovate:test",
		Author:    DefaultAuthor,
		Settings:  func() Settings { return Settings{Enabled: enabled, Hour: 3} },
		Mint: func(_ context.Context, inst int64, repos []string) (string, []string, error) {
			tw.mints = append(tw.mints, mintCall{inst, repos})
			return "ghs_secret", nil, nil
		},
		Now:  func() time.Time { return tw.now },
		Beat: func() { tw.beats++ },
	}
	return tw, cs
}

func listJobs(t *testing.T, cs *k8sfake.Clientset) []batchv1.Job {
	t.Helper()
	l, err := cs.BatchV1().Jobs(testNS).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sort.Slice(l.Items, func(i, j int) bool { return l.Items[i].Name < l.Items[j].Name })
	return l.Items
}

// completeAll marks every Job finished, as the Job controller would.
func completeAll(t *testing.T, cs *k8sfake.Clientset) {
	t.Helper()
	for _, j := range listJobs(t, cs) {
		j.Status.Conditions = append(j.Status.Conditions, batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue})
		if _, err := cs.BatchV1().Jobs(testNS).UpdateStatus(context.Background(), &j, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func jobConfig(t *testing.T, j batchv1.Job) map[string]any {
	t.Helper()
	for _, e := range j.Spec.Template.Spec.Containers[0].Env {
		if e.Name == "RENOVATE_CONFIG" {
			var m map[string]any
			if err := json.Unmarshal([]byte(e.Value), &m); err != nil {
				t.Fatal(err)
			}
			return m
		}
	}
	t.Fatal("no RENOVATE_CONFIG")
	return nil
}

func TestWorkerTick_DisabledLaunchesNothing(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, false)
	tw.tick(context.Background())
	if tw.beats != 1 {
		t.Fatalf("beats = %d, want 1", tw.beats)
	}
	if n := len(listJobs(t, cs)); n != 0 {
		t.Fatalf("jobs = %d, want 0", n)
	}
	if len(tw.mints) != 0 {
		t.Fatalf("minted %d tokens while disabled", len(tw.mints))
	}
}

func TestWorkerTick_LaunchesOncePerDay(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	ctx := context.Background()

	tw.now = time.Date(2026, 12, 7, 2, 59, 0, 0, time.UTC)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 0 {
		t.Fatalf("before the hour: jobs = %d, want 0", n)
	}

	tw.now = time.Date(2026, 12, 7, 3, 1, 0, 0, time.UTC)
	tw.tick(ctx)
	jobs := listJobs(t, cs)
	if len(jobs) != 2 {
		t.Fatalf("jobs = %d, want one per installation (2)", len(jobs))
	}
	insts := map[string]bool{}
	for _, j := range jobs {
		insts[j.Labels[labelInstallation]] = true
	}
	if !insts["7"] || !insts["9"] {
		t.Fatalf("installations = %v", insts)
	}
	completeAll(t, cs)

	tw.now = time.Date(2026, 12, 7, 23, 59, 0, 0, time.UTC)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 2 {
		t.Fatalf("second tick same day: jobs = %d, want 2", n)
	}

	tw.now = time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 4 {
		t.Fatalf("next day: jobs = %d, want 4", n)
	}
	if tw.beats != 4 {
		t.Fatalf("beats = %d, want 4", tw.beats)
	}
}

func TestWorkerTick_SkipsActiveJob(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	ctx := context.Background()
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 2 {
		t.Fatalf("jobs = %d, want 2", n)
	}
	// Yesterday's run still going at today's hour: nothing new starts.
	tw.now = tw.now.Add(24 * time.Hour)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 2 {
		t.Fatalf("active jobs were not skipped: jobs = %d, want 2", n)
	}
	if len(tw.mints) != 2 {
		t.Fatalf("minted %d tokens, want 2", len(tw.mints))
	}
}

func TestRunNow_Disabled(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, false)
	n, err := tw.RunNow(context.Background(), "", "")
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v, want ErrDisabled", err)
	}
	if n != 0 || len(listJobs(t, cs)) != 0 {
		t.Fatalf("launched %d jobs while disabled", n)
	}
}

func TestRunNow_ProjectScoped(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	n, err := tw.RunNow(context.Background(), "b", "")
	if err != nil || n != 1 {
		t.Fatalf("RunNow = %d, %v; want 1, nil", n, err)
	}
	jobs := listJobs(t, cs)
	if len(jobs) != 1 || jobs[0].Labels[labelInstallation] != "9" {
		t.Fatalf("jobs = %+v", jobs)
	}
}

func TestRunNow_ServiceScoped(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	for _, name := range []string{"api", "a-api"} {
		n, err := tw.RunNow(context.Background(), "a", name)
		if err != nil || n != 1 {
			t.Fatalf("RunNow(a, %s) = %d, %v; want 1, nil", name, n, err)
		}
		if got := tw.mints[len(tw.mints)-1]; got.inst != 7 || len(got.repos) != 1 || got.repos[0] != "ra2" {
			t.Fatalf("RunNow(a, %s) minted %+v, want installation 7 for ra2 only", name, got)
		}
		completeAll(t, cs)
		tw.now = tw.now.Add(time.Minute)
	}
	if _, err := tw.RunNow(context.Background(), "a", "nope"); !errors.Is(err, ErrNoSuchService) {
		t.Fatalf("unknown service: err = %v, want ErrNoSuchService", err)
	}
}

func TestRunRequest_RoundTrip(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ project, service, encoded string }{
		{"", "", "*"}, {"a", "", "a"}, {"a", "web", "a/web"},
	} {
		if got := encodeRunRequest(c.project, c.service); got != c.encoded {
			t.Fatalf("encode(%q,%q) = %q, want %q", c.project, c.service, got, c.encoded)
		}
		p, s := decodeRunRequest(c.encoded)
		if p != c.project || s != c.service {
			t.Fatalf("decode(%q) = %q,%q", c.encoded, p, s)
		}
	}
}

func TestTriggerRepo_Debounced(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	ctx := context.Background()

	tw.TriggerRepo(ctx, "o", "RA")
	jobs := listJobs(t, cs)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1", len(jobs))
	}
	got, _ := jobConfig(t, jobs[0])["repositories"].([]any)
	if len(got) != 1 {
		t.Fatalf("repositories = %v, want only o/ra", got)
	}
	if o, _ := got[0].(map[string]any); o["repository"] != "o/ra" {
		t.Fatalf("repositories = %v, want only o/ra", got)
	}
	if len(tw.mints) != 1 || len(tw.mints[0].repos) != 1 || tw.mints[0].repos[0] != "ra" {
		t.Fatalf("token scope = %+v, want [ra]", tw.mints)
	}
	completeAll(t, cs)

	tw.now = tw.now.Add(4 * time.Minute)
	tw.TriggerRepo(ctx, "o", "ra")
	if n := len(listJobs(t, cs)); n != 1 {
		t.Fatalf("second trigger inside 5 min: jobs = %d, want 1", n)
	}

	tw.now = tw.now.Add(2 * time.Minute)
	tw.TriggerRepo(ctx, "o", "ra")
	if n := len(listJobs(t, cs)); n != 2 {
		t.Fatalf("trigger after 5 min: jobs = %d, want 2", n)
	}
}

func TestTriggerRepo_DisabledOrUnknown(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, false)
	tw.TriggerRepo(context.Background(), "o", "ra")
	tw.Settings = func() Settings { return Settings{Enabled: true, Hour: 3} }
	tw.TriggerRepo(context.Background(), "o", "nope")
	if n := len(listJobs(t, cs)); n != 0 {
		t.Fatalf("jobs = %d, want 0", n)
	}
}

func TestLaunch_SecretOwnedByJob(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	tw.Identity = func(context.Context) (string, string, error) {
		return "kuso-app[bot]", "kuso-app[bot] <1+kuso-app[bot]@users.noreply.github.com>", nil
	}
	tw.TriggerRepo(context.Background(), "o", "ra")
	jobs := listJobs(t, cs)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d", len(jobs))
	}
	j := jobs[0]
	secrets, err := cs.CoreV1().Secrets(testNS).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(secrets.Items) != 1 {
		t.Fatalf("secrets = %v, %v", secrets, err)
	}
	s := secrets.Items[0]
	if s.Name != j.Name || string(s.Data[tokenKey]) != "ghs_secret" {
		t.Fatalf("secret %s data %v", s.Name, s.Data)
	}
	if len(s.OwnerReferences) != 1 || s.OwnerReferences[0].Kind != "Job" || s.OwnerReferences[0].Name != j.Name {
		t.Fatalf("secret owner refs = %+v", s.OwnerReferences)
	}
	env := map[string]string{}
	for _, e := range j.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["RENOVATE_USERNAME"] != "kuso-app[bot]" || env["RENOVATE_GIT_AUTHOR"] == "" {
		t.Fatalf("identity env missing: %v", env)
	}
}

func TestLaunch_JobCreateFailureDeletesSecret(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	// A Job already holding the name makes Create fail.
	name := jobName(7, tw.now)
	if _, err := cs.BatchV1().Jobs(testNS).Create(context.Background(), &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNS},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	tw.TriggerRepo(context.Background(), "o", "ra")
	secrets, _ := cs.CoreV1().Secrets(testNS).List(context.Background(), metav1.ListOptions{})
	if len(secrets.Items) != 0 {
		t.Fatalf("token secret left behind: %v", secrets.Items[0].Name)
	}
}

func TestSettingsFrom(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		spec map[string]any
		want Settings
	}{
		{"missing", nil, Settings{Enabled: false, Hour: 3}},
		{"garbled", map[string]any{"dependencyUpdates": "yes"}, Settings{Enabled: false, Hour: 3}},
		{"enabled default hour", map[string]any{"dependencyUpdates": map[string]any{"enabled": true}}, Settings{Enabled: true, Hour: 3}},
		{"float hour from json", map[string]any{"dependencyUpdates": map[string]any{"enabled": true, "hourUTC": float64(14)}}, Settings{Enabled: true, Hour: 14}},
		{"int64 hour from unstructured", map[string]any{"dependencyUpdates": map[string]any{"enabled": true, "hourUTC": int64(0)}}, Settings{Enabled: true, Hour: 0}},
		{"out of range hour", map[string]any{"dependencyUpdates": map[string]any{"enabled": true, "hourUTC": int64(24)}}, Settings{Enabled: true, Hour: 3}},
		{"fractional hour", map[string]any{"dependencyUpdates": map[string]any{"enabled": true, "hourUTC": 2.5}}, Settings{Enabled: true, Hour: 3}},
		{"enabled not bool", map[string]any{"dependencyUpdates": map[string]any{"enabled": "true"}}, Settings{Enabled: false, Hour: 3}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := SettingsFrom(c.spec); got != c.want {
				t.Fatalf("SettingsFrom = %+v, want %+v", got, c.want)
			}
		})
	}
}

func seedKusoCR(t *testing.T, kc *kube.Client, annos map[string]string) {
	t.Helper()
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
	u.SetGroupVersionKind(kube.GVRKuso.GroupVersion().WithKind("Kuso"))
	u.SetName("kuso")
	u.SetNamespace(testNS)
	u.SetAnnotations(annos)
	if _, err := kc.Dynamic.Resource(kube.GVRKuso).Namespace(testNS).Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func runRequest(t *testing.T, kc *kube.Client) (string, bool) {
	t.Helper()
	u, err := kc.Dynamic.Resource(kube.GVRKuso).Namespace(testNS).Get(context.Background(), "kuso", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := u.GetAnnotations()[AnnotationRunRequested]
	return v, ok
}

func TestWorkerTick_ConsumesRunRequest(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	tw.now = time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC) // before the daily hour
	ctx := context.Background()
	if err := RequestRun(ctx, tw.Kube, testNS, "a", ""); err == nil {
		t.Fatal("RequestRun with no Kuso CR succeeded")
	}
	seedKusoCR(t, tw.Kube, map[string]string{"other": "kept"})
	if err := RequestRun(ctx, tw.Kube, testNS, "a", ""); err != nil {
		t.Fatal(err)
	}

	// A request for every project lands while project a's run launches:
	// clearing must not swallow it.
	tw.Mint = func(_ context.Context, inst int64, repos []string) (string, []string, error) {
		tw.mints = append(tw.mints, mintCall{inst, repos})
		if len(tw.mints) == 1 {
			if err := RequestRun(ctx, tw.Kube, testNS, "", ""); err != nil {
				t.Fatal(err)
			}
		}
		return "ghs_secret", nil, nil
	}
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 1 || tw.mints[0].inst != 7 {
		t.Fatalf("jobs = %d, mints = %v, want one run for project a (installation 7)", n, tw.mints)
	}
	if v, ok := runRequest(t, tw.Kube); !ok || v != "*" {
		t.Fatalf("request = %q (present %v), want the newer \"*\" kept", v, ok)
	}

	completeAll(t, cs)
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 3 {
		t.Fatalf("jobs = %d, want 3 after the all-projects run", n)
	}
	if v, ok := runRequest(t, tw.Kube); ok {
		t.Fatalf("request %q still present after it ran", v)
	}
	u, _ := tw.Kube.Dynamic.Resource(kube.GVRKuso).Namespace(testNS).Get(ctx, "kuso", metav1.GetOptions{})
	if u.GetAnnotations()["other"] != "kept" {
		t.Fatalf("annotations = %v, other annotation lost", u.GetAnnotations())
	}

	completeAll(t, cs)
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 3 {
		t.Fatalf("jobs = %d after a tick with no request, want 3", n)
	}
}

func TestWorkerTick_DisabledClearsRunRequest(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, false)
	seedKusoCR(t, tw.Kube, map[string]string{AnnotationRunRequested: "*"})
	tw.tick(context.Background())
	if n := len(listJobs(t, cs)); n != 0 {
		t.Fatalf("jobs = %d, want 0 while disabled", n)
	}
	if _, ok := runRequest(t, tw.Kube); ok {
		t.Fatal("request kept while disabled; it would fire whenever the switch is turned on")
	}
}

func TestRunNow_RefusesInstallationThatLacksPermissions(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	tw.MissingPermissions = func(_ context.Context, inst int64) ([]string, error) {
		if inst == 7 {
			return []string{"issues:read"}, nil
		}
		return nil, nil
	}
	n, err := tw.RunNow(context.Background(), "", "")
	if !errors.Is(err, ErrMissingPermissions) || !strings.Contains(err.Error(), "issues:read") {
		t.Fatalf("err = %v, want ErrMissingPermissions naming issues:read", err)
	}
	jobs := listJobs(t, cs)
	if n != 1 || len(jobs) != 1 || jobs[0].Labels[labelInstallation] != "9" {
		t.Fatalf("launched %d (%d jobs), want only installation 9", n, len(jobs))
	}
	for _, m := range tw.mints {
		if m.inst == 7 {
			t.Fatal("minted a token for installation 7, which GitHub would refuse")
		}
	}
}

// An installation token lasts an hour, and Renovate needed more than that
// for an 18-repo installation: each Job takes a chunk of repos, and the
// next tick continues the chain once it's done, failed or not.
func TestWorkerTick_ChunksAnInstallationsRepos(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	tw.ChunkRepos = 1
	ctx := context.Background()

	tw.tick(ctx)
	jobs := listJobs(t, cs)
	if len(jobs) != 2 {
		t.Fatalf("jobs = %d, want one per installation", len(jobs))
	}
	var first batchv1.Job
	for _, j := range jobs {
		if j.Labels[labelInstallation] == "7" {
			first = j
		}
	}
	if got := first.Annotations[annotationPending]; got != "o/ra2" {
		t.Fatalf("pending = %q, want o/ra2", got)
	}
	if repos := jobConfig(t, first)["repositories"].([]any); len(repos) != 1 {
		t.Fatalf("first chunk repos = %v", repos)
	}

	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 2 {
		t.Fatalf("continued while the chunk was still running: jobs = %d", n)
	}

	for _, j := range listJobs(t, cs) {
		j.Status.Conditions = append(j.Status.Conditions, batchv1.JobCondition{Type: batchv1.JobFailed, Status: corev1.ConditionTrue})
		if _, err := cs.BatchV1().Jobs(testNS).UpdateStatus(ctx, &j, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	jobs = listJobs(t, cs)
	if len(jobs) != 3 {
		t.Fatalf("after the chunk failed: jobs = %d, want 3", len(jobs))
	}
	var next batchv1.Job
	for _, j := range jobs {
		if j.Annotations[annotationContinues] != "" {
			next = j
		}
	}
	if next.Annotations[annotationContinues] != first.Name || next.Labels[labelRunKind] != runScheduled || next.Annotations[annotationPending] != "" {
		t.Fatalf("continuation = %+v %+v", next.Labels, next.Annotations)
	}
	if last := tw.mints[len(tw.mints)-1]; len(last.repos) != 1 || last.repos[0] != "ra2" {
		t.Fatalf("continuation token repos = %+v", last)
	}

	completeAll(t, cs)
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != 3 {
		t.Fatalf("chain ended but jobs = %d, want 3", n)
	}
}

// A green check while its installation's run is going used to be dropped,
// leaving the merge for the next day's run.
func TestTriggerRepo_QueuedWhileInstallationRuns(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	ctx := context.Background()
	tw.tick(ctx)
	before := len(listJobs(t, cs))

	tw.TriggerRepo(ctx, "o", "ra")
	if n := len(listJobs(t, cs)); n != before {
		t.Fatalf("launched beside a running job: jobs = %d, want %d", n, before)
	}
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != before {
		t.Fatalf("launched while the run is still going: jobs = %d", n)
	}

	completeAll(t, cs)
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	jobs := listJobs(t, cs)
	if len(jobs) != before+1 {
		t.Fatalf("queued trigger not run: jobs = %d, want %d", len(jobs), before+1)
	}
	var repoRun *batchv1.Job
	for i := range jobs {
		if jobs[i].Labels[labelRunKind] == runRepo {
			repoRun = &jobs[i]
		}
	}
	if repoRun == nil {
		t.Fatal("no repo run")
	}
	completeAll(t, cs)
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != before+1 {
		t.Fatalf("queued trigger ran twice: jobs = %d", n)
	}
}

// Back-to-back requests while every installation is busy must all run once
// the installations free up: neither overwritten nor cleared unrun.
func TestRunRequests_KeptWhileInstallationsRun(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	ctx := context.Background()
	seedKusoCR(t, tw.Kube, nil)
	tw.tick(ctx)
	before := len(listJobs(t, cs))

	if err := RequestRun(ctx, tw.Kube, testNS, "a", "api"); err != nil {
		t.Fatal(err)
	}
	if err := RequestRun(ctx, tw.Kube, testNS, "b", ""); err != nil {
		t.Fatal(err)
	}
	if v, _ := runRequest(t, tw.Kube); v != "a/api,b" {
		t.Fatalf("request = %q, want both kept", v)
	}
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != before {
		t.Fatalf("launched beside running jobs: jobs = %d, want %d", n, before)
	}

	completeAll(t, cs)
	tw.mints = nil
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	var got []string
	for _, m := range tw.mints {
		got = append(got, m.repos...)
	}
	sort.Strings(got)
	if want := []string{"ra2", "rb"}; !slices.Equal(got, want) {
		t.Fatalf("ran %v, want %v", got, want)
	}
	if v, ok := runRequest(t, tw.Kube); ok {
		t.Fatalf("request %q still present after it ran", v)
	}
}

// A repo queued earlier runs first, however often others are re-queued.
func TestTriggerRepo_QueueRunsOldestFirst(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	ctx := context.Background()
	tw.tick(ctx)
	tw.TriggerRepo(ctx, "o", "ra2")
	tw.now = tw.now.Add(time.Minute)
	tw.TriggerRepo(ctx, "o", "ra")

	completeAll(t, cs)
	tw.mints = nil
	tw.now = tw.now.Add(time.Minute)
	tw.tick(ctx)
	if len(tw.mints) == 0 || tw.mints[0].inst != 7 || !slices.Equal(tw.mints[0].repos, []string{"ra2"}) {
		t.Fatalf("mints = %v, want the earlier ra2 first", tw.mints)
	}
}

// A queued repo survives a leader change: the next tenure's Worker loads
// it from the Kuso CR and runs it, oldest first.
func TestRepoQueue_SurvivesLeaderChange(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	ctx := context.Background()
	seedKusoCR(t, tw.Kube, nil)
	tw.tick(ctx)
	tw.TriggerRepo(ctx, "o", "ra2")
	tw.now = tw.now.Add(time.Minute)
	tw.TriggerRepo(ctx, "o", "ra")
	u, _ := tw.Kube.Dynamic.Resource(kube.GVRKuso).Namespace(testNS).Get(ctx, "kuso", metav1.GetOptions{})
	if v := u.GetAnnotations()[annotationQueued]; v != "o/ra2,o/ra" {
		t.Fatalf("persisted queue = %q, want o/ra2,o/ra", v)
	}

	next := &Worker{
		Kube: tw.Kube, Namespace: testNS, Image: "renovate:test", Author: DefaultAuthor,
		Settings: tw.Settings, Mint: tw.Mint, Now: tw.Now, Beat: tw.Beat,
	}
	completeAll(t, cs)
	tw.mints = nil
	tw.now = tw.now.Add(time.Minute)
	next.tick(ctx)
	if len(tw.mints) != 1 || !slices.Equal(tw.mints[0].repos, []string{"ra2"}) {
		t.Fatalf("new leader minted %v, want the persisted ra2 first", tw.mints)
	}
	completeAll(t, cs)
	tw.now = tw.now.Add(time.Minute)
	next.tick(ctx)
	if len(tw.mints) != 2 || !slices.Equal(tw.mints[1].repos, []string{"ra"}) {
		t.Fatalf("new leader minted %v, want ra next", tw.mints)
	}
	u, _ = tw.Kube.Dynamic.Resource(kube.GVRKuso).Namespace(testNS).Get(ctx, "kuso", metav1.GetOptions{})
	if v, ok := u.GetAnnotations()[annotationQueued]; ok {
		t.Fatalf("queue %q still persisted after it drained", v)
	}
}

func TestQueuedRepoSurvivesFailedLaunch(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	ctx := context.Background()
	seedKusoCR(t, tw.Kube, nil)
	tw.tick(ctx)
	tw.TriggerRepo(ctx, "o", "ra")
	completeAll(t, cs)
	before := len(listJobs(t, cs))
	mint, tries := tw.Mint, 0
	tw.Mint = func(context.Context, int64, []string) (string, []string, error) {
		tries++
		return "", nil, errors.New("github: 502")
	}
	for range 5 {
		tw.now = tw.now.Add(time.Minute)
		tw.tick(ctx)
	}
	if tries != 1 {
		t.Errorf("%d launches tried in 5 minutes, want 1", tries)
	}
	tw.Mint = mint
	tw.now = tw.now.Add(launchRetry)
	tw.tick(ctx)
	if n := len(listJobs(t, cs)); n != before+1 || len(tw.queuedOldestFirst()) != 0 {
		t.Errorf("after GitHub came back: %d new Jobs, queue %v; want the queued run started", n-before, tw.queuedOldestFirst())
	}
}

func TestRunLeavesOutReposTheAppCannotAccess(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	ctx := context.Background()
	gone := []string{"ra2"}
	tw.Mint = func(_ context.Context, inst int64, repos []string) (string, []string, error) {
		tw.mints = append(tw.mints, mintCall{inst, repos})
		var missing []string
		for _, r := range repos {
			if slices.Contains(gone, r) {
				missing = append(missing, r)
			}
		}
		if len(missing) == len(repos) {
			return "", missing, nil
		}
		return "ghs_secret", missing, nil
	}
	launch := func(kind string, repos ...string) error {
		r := Run{InstallationID: 7}
		for _, n := range repos {
			r.Repos = append(r.Repos, RepoPolicy{Owner: "o", Repo: n})
		}
		return tw.launch(ctx, r, kind, "")
	}
	if err := launch(runScheduled, "ra", "ra2"); err != nil {
		t.Fatal(err)
	}
	jobs := listJobs(t, cs)
	if len(jobs) != 1 {
		t.Fatalf("%d jobs, want one for the healthy repo", len(jobs))
	}
	if got := fmt.Sprint(jobConfig(t, jobs[0])["repositories"]); !strings.Contains(got, "o/ra") || strings.Contains(got, "ra2") {
		t.Errorf("repositories = %s, want o/ra alone", got)
	}

	// A chunk of nothing but unreachable repos goes on with the next one.
	tw.ChunkRepos = 1
	tw.now = tw.now.Add(time.Minute)
	if err := launch(runScheduled, "ra2", "ra", "rb"); err != nil {
		t.Fatal(err)
	}
	jobs = listJobs(t, cs)
	if len(jobs) != 2 {
		t.Fatalf("%d jobs, want 2", len(jobs))
	}
	if got := jobs[1].Annotations[annotationPending]; got != "o/rb" {
		t.Errorf("pending = %q, want o/rb", got)
	}
	if err := launch(runRepo, "ra2"); !errors.Is(err, ErrInaccessibleRepos) || !strings.Contains(err.Error(), "ra2") {
		t.Errorf("err = %v, want ErrInaccessibleRepos naming ra2", err)
	}
}

// A run asked for one service must not end the daily run it came between.
func TestWorkerTick_ScopedRunKeepsTheDailyChain(t *testing.T) {
	t.Parallel()
	tw, cs := newTestWorker(t, true)
	tw.ChunkRepos = 1
	ctx := context.Background()
	tw.tick(ctx)
	completeAll(t, cs)
	tw.now = tw.now.Add(30 * time.Second)
	if n, err := tw.RunNow(ctx, "a", "web"); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	for range 5 {
		completeAll(t, cs)
		tw.now = tw.now.Add(time.Minute)
		tw.tick(ctx)
	}
	ran := 0
	for _, m := range tw.mints {
		if m.inst == 7 && slices.Contains(m.repos, "ra2") {
			ran++
		}
	}
	if ran != 1 {
		t.Errorf("the daily run's pending repo ran %d times, want 1; runs: %+v", ran, tw.mints)
	}
}
