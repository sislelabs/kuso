package backupgate

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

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

func TestGateOffResumesWhatItQueued(t *testing.T) {
	yes := true
	q := backupJob("q", time.Now())
	q.Spec.Suspend = &yes
	q.Annotations = map[string]string{AnnQueued: "x"}
	s, r := plan([]*batchv1.Job{q, backupJob("a", time.Now())}, 0, time.Now())
	if len(s) != 0 || len(r) != 1 {
		t.Errorf("suspend %d resume %d", len(s), len(r))
	}
}
