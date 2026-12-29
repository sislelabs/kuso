package backupgate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/volbackup"
)

func backupJob(name string, created time.Time) *batchv1.Job {
	yes := true
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: "kuso-" + name, CreationTimestamp: metav1.NewTime(created),
		Labels:          map[string]string{"kuso.sislelabs.com/role": "backup"},
		OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: name, Controller: &yes}},
	}}
}

func TestGateQueuesTheStormAndDrainsIt(t *testing.T) {
	t.Parallel()
	now := time.Now()
	var objs []runtime.Object
	for i := range 20 {
		objs = append(objs, backupJob(fmt.Sprintf("j%02d", i), now))
	}
	manual := backupJob("manual", now)
	manual.Annotations = map[string]string{"cronjob.kubernetes.io/instantiate": "manual"}
	// Long running: never interrupted, whatever the limit.
	old := backupJob("old", now.Add(-time.Hour))
	old.Status.StartTime = &metav1.Time{Time: now.Add(-time.Hour)}
	held := backupJob("held", now)
	held.Labels = map[string]string{"kuso.sislelabs.com/role": volbackup.RoleBackup, volbackup.LabelHold: "true"}
	// Suspended by somebody else: not ours to resume.
	foreign := backupJob("foreign", now.Add(-time.Hour))
	yes := true
	foreign.Spec.Suspend = &yes
	objs = append(objs, manual, old, foreign, held)

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	})
	cs := kubefake.NewSimpleClientset(objs...)
	kc := &kube.Client{Dynamic: dyn, Clientset: cs}
	kc.Cache = kube.NewCache(kc)
	kc.Cache.Start()
	t.Cleanup(kc.Cache.Stop)
	if !kc.Cache.WaitForSync(t.Context()) {
		t.Fatal("cache never synced")
	}
	g := &Gate{Kube: kc, Limit: 5, Logger: slog.New(slog.DiscardHandler)}

	active := func() (names []string) {
		list, err := cs.BatchV1().Jobs("").List(context.Background(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for i := range list.Items {
			j := &list.Items[i]
			if !finished(j) && (j.Spec.Suspend == nil || !*j.Spec.Suspend) {
				names = append(names, j.Name)
			}
		}
		return names
	}
	settle := func(want int) []string {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			g.sweep(t.Context(), now)
			names := active()
			if len(names) == want {
				return names
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d running %v, want %d", len(names), names, want)
			}
		}
	}
	first := settle(5)
	for _, must := range []string{"manual", "old", "held"} {
		found := false
		for _, n := range first {
			found = found || n == must
		}
		if !found {
			t.Errorf("%s was held back: %v", must, first)
		}
	}
	ran := map[string]bool{}
	for left := 23; left > 0; {
		names := settle(min(5, left))
		for _, n := range names {
			ran[n] = true
			j, err := cs.BatchV1().Jobs("kuso-"+n).Get(t.Context(), n, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			j.Status.Conditions = append(j.Status.Conditions, batchv1.JobCondition{Type: batchv1.JobComplete, Status: corev1.ConditionTrue})
			if _, err := cs.BatchV1().Jobs(j.Namespace).UpdateStatus(t.Context(), j, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			left--
		}
	}
	if len(ran) != 23 || ran["foreign"] {
		t.Errorf("ran %d jobs, foreign %v", len(ran), ran["foreign"])
	}
}

// C-3: the cache still shows a run the gate just resumed as queued. A run
// that starts meanwhile must be counted against the resumed one, not run too.
func TestGateCountsWhatItResumedBeforeTheCacheSeesIt(t *testing.T) {
	t.Parallel()
	now := time.Now()
	yes := true
	var cached []*batchv1.Job
	for i := range 4 {
		j := backupJob(fmt.Sprintf("r%d", i), now.Add(-time.Hour))
		j.Status.StartTime = &metav1.Time{Time: now.Add(-time.Hour)}
		cached = append(cached, j)
	}
	q := backupJob("q", now.Add(-time.Minute))
	q.Spec.Suspend = &yes
	q.Annotations = map[string]string{AnnQueued: "x"}
	cached = append(cached, q)
	late := backupJob("late", now)
	cs := kubefake.NewSimpleClientset(q, late)
	g := &Gate{Kube: &kube.Client{Clientset: cs}, Limit: 5, Logger: slog.New(slog.DiscardHandler),
		jobs: func() ([]*batchv1.Job, bool) { return cached, true }}
	g.sweep(t.Context(), now)
	got, err := cs.BatchV1().Jobs(q.Namespace).Get(t.Context(), "q", metav1.GetOptions{})
	if err != nil || *got.Spec.Suspend {
		t.Fatalf("q not resumed: %v", err)
	}
	cached = append(cached, late)
	g.sweep(t.Context(), now.Add(tick))
	got, err = cs.BatchV1().Jobs(late.Namespace).Get(t.Context(), "late", metav1.GetOptions{})
	if err != nil || got.Spec.Suspend == nil || !*got.Spec.Suspend {
		t.Errorf("a sixth run started while the resumed one was not yet in the cache")
	}
}

func TestGateOffResumesWhatItQueued(t *testing.T) {
	t.Parallel()
	yes := true
	q := backupJob("q", time.Now())
	q.Spec.Suspend = &yes
	q.Annotations = map[string]string{AnnQueued: "x"}
	s, r := plan([]*batchv1.Job{q, backupJob("a", time.Now())}, 0, time.Now(), func(*batchv1.Job) bool { return false })
	if len(s) != 0 || len(r) != 1 {
		t.Errorf("suspend %d resume %d", len(s), len(r))
	}
}

// C-7: a dump that its schedule starts during a restore is held before it has
// read anything, and runs once the restore is over, with the limit off too.
func TestGateHoldsARunWhileItsAddonIsBusy(t *testing.T) {
	t.Parallel()
	now := time.Now()
	mk := func(name string) *batchv1.Job {
		j := backupJob(name, now)
		j.UID = types.UID(name)
		j.OwnerReferences[0].Name = name + "-backup"
		return j
	}
	for _, limit := range []int{0, 5} {
		asked := map[string]int{}
		busy := map[string]error{"db": fmt.Errorf("%w: restoring", addonop.ErrBusy), "odd": errors.New("apiserver down")}
		g := &Gate{Limit: limit, Logger: slog.New(slog.DiscardHandler), Busy: func(_ context.Context, ns, addon string) error {
			asked[addon]++
			return busy[addon]
		}}
		ask := func(at time.Time) func(*batchv1.Job) bool {
			return func(j *batchv1.Job) bool { return g.busy(t.Context(), j, at) }
		}
		db, free, odd, manual := mk("db"), mk("free"), mk("odd"), mk("manual")
		manual.Annotations = map[string]string{"cronjob.kubernetes.io/instantiate": "manual"}
		busy["manual"] = busy["db"]
		running := mk("running")
		running.CreationTimestamp = metav1.NewTime(now.Add(-time.Hour))
		busy["running"] = busy["db"]
		all := []*batchv1.Job{db, free, odd, manual, running}
		s, r := plan(all, limit, now, ask(now))
		if len(s) != 1 || s[0] != db || len(r) != 0 {
			t.Fatalf("limit %d: suspend %v resume %v", limit, s, r)
		}
		plan(all, limit, now, ask(now))
		if asked["free"] != 1 || asked["running"] != 0 || asked["manual"] != 0 {
			t.Errorf("limit %d: asked %v", limit, asked)
		}
		yes := true
		db.Spec.Suspend = &yes
		db.Annotations = map[string]string{AnnQueued: "x"}
		for i := range 15 {
			at := now.Add(time.Duration(i) * tick)
			if s, r = plan(all, limit, at, ask(at)); len(s) != 0 || len(r) != 0 {
				t.Fatalf("limit %d: suspend %v resume %v", limit, s, r)
			}
		}
		if asked["db"] != 2 {
			t.Errorf("limit %d: asked about a held run %d times", limit, asked["db"])
		}
		delete(busy, "db")
		at := now.Add(time.Minute)
		if _, r = plan(all, limit, at, ask(at)); len(r) != 1 || r[0] != db {
			t.Errorf("limit %d: not resumed: %v", limit, r)
		}
	}
}
