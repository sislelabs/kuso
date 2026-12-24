package cronwatch

import (
	"context"
	"errors"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

func runningJob(name, cron string, created time.Time) *batchv1.Job {
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: "kuso", UID: types.UID("uid-" + name),
		Labels:            map[string]string{"kuso.sislelabs.com/cron": cron},
		CreationTimestamp: metav1.NewTime(created),
	}}
}

func scheduledCron(t *testing.T, name, schedule, policy string, deadline int) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRCrons: "KusoCronList",
	})
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec:       kube.KusoCronSpec{Project: "alpha", Service: "alpha-web", Schedule: schedule, ConcurrencyPolicy: policy, ActiveDeadlineSeconds: deadline},
	})
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRCrons.GroupVersion().WithKind("KusoCron"))
	if err := dyn.Tracker().Create(kube.GVRCrons, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	return dyn
}

// A Forbid cron's run that hangs past its next start makes the CronJob
// controller skip every later run with nothing failing. That has to page
// once, and not before the skipped start.
func TestTick_RunBlockingScheduleAlertsOnce(t *testing.T) {
	created := time.Date(2026, 11, 14, 10, 1, 0, 0, time.UTC)
	cases := []struct {
		name     string
		policy   string
		deadline int
		now      time.Time
		want     int
	}{
		{"forbid, past the 10:05 start", "Forbid", 0, time.Date(2026, 11, 14, 10, 7, 0, 0, time.UTC), 1},
		{"default policy is forbid", "", 0, time.Date(2026, 11, 14, 10, 7, 0, 0, time.UTC), 1},
		{"before the next start", "Forbid", 0, time.Date(2026, 11, 14, 10, 4, 0, 0, time.UTC), 0},
		{"inside the grace", "Forbid", 0, time.Date(2026, 11, 14, 10, 5, 30, 0, time.UTC), 0},
		{"allow doesn't block", "Allow", 0, time.Date(2026, 11, 14, 10, 30, 0, 0, time.UTC), 0},
		{"a deadline bounds the run", "Forbid", 2700, time.Date(2026, 11, 14, 10, 30, 0, 0, time.UTC), 0},
	}
	for _, c := range cases {
		cs := fake.NewSimpleClientset(runningJob("sync-1", "alpha-web-sync", created))
		w := newTestWatcher(t, cs, scheduledCron(t, "alpha-web-sync", "*/5 * * * *", c.policy, c.deadline))
		w.now = func() time.Time { return c.now }
		var got []notify.Event
		w.emit = func(e notify.Event) error {
			got = append(got, e)
			return nil
		}
		w.tick(context.Background())
		w.tick(context.Background())
		if len(got) != c.want {
			t.Errorf("%s: events = %d, want %d", c.name, len(got), c.want)
			continue
		}
		if c.want == 0 {
			continue
		}
		j, err := cs.BatchV1().Jobs("kuso").Get(context.Background(), "sync-1", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if j.Annotations[overrunAnnotation] == "" {
			t.Errorf("%s: Job not stamped, a restart would page again", c.name)
		}
	}
}

func TestTick_FinishedJobNeverOverruns(t *testing.T) {
	j := runningJob("sync-1", "alpha-web-sync", time.Date(2026, 11, 14, 10, 1, 0, 0, time.UTC))
	j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}}
	w := newTestWatcher(t, fake.NewSimpleClientset(j), scheduledCron(t, "alpha-web-sync", "*/5 * * * *", "Forbid", 0))
	w.now = func() time.Time { return time.Date(2026, 11, 14, 11, 0, 0, 0, time.UTC) }
	var got []notify.Event
	w.emit = func(e notify.Event) error {
		got = append(got, e)
		return nil
	}
	w.tick(context.Background())
	if len(got) != 0 {
		t.Errorf("events = %d, want 0", len(got))
	}
}

// A cron that ran to the end closes its open failure once; a run that
// finished before the failure does not.
func TestTick_GoodRunClosesTheOpenFailure(t *testing.T) {
	failedAt := time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC)
	done := func(name, cron string, at time.Time) *batchv1.Job {
		j := runningJob(name, cron, at)
		j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}}
		j.Status.CompletionTime = &metav1.Time{Time: at}
		return j
	}
	cs := fake.NewSimpleClientset(done("s1", "alpha-sync", failedAt.Add(time.Hour)), done("o1", "alpha-old", failedAt.Add(-time.Hour)))
	w := newTestWatcher(t, cs, scheduledCron(t, "alpha-sync", "0 4 * * *", "", 0))
	w.openEvents = func(context.Context, ...notify.EventType) ([]db.NotificationEvent, error) {
		return []db.NotificationEvent{
			{Project: "alpha", Service: "web", Title: "✗ Cron failed · alpha/alpha-sync", CreatedAt: failedAt},
			{Project: "alpha", Service: "web", Extra: map[string]string{"cron": "alpha-old"}, CreatedAt: failedAt},
		}, nil
	}
	var got []notify.Event
	w.emit = func(e notify.Event) error {
		got = append(got, e)
		return nil
	}
	w.tick(context.Background())
	w.tick(context.Background())
	if len(got) != 1 || got[0].Extra["cron"] != "alpha-sync" || got[0].Extra["state"] != "resolved" || got[0].Audience != notify.AudienceFeedOnly {
		t.Fatalf("events = %+v", got)
	}
}

// refuses fails the first event of each title.
type refuses struct {
	seen map[string]bool
	got  []notify.Event
}

func (r *refuses) emit(e notify.Event) error {
	if !r.seen[e.Title] {
		if r.seen == nil {
			r.seen = map[string]bool{}
		}
		r.seen[e.Title] = true
		return errors.New("database is down")
	}
	r.got = append(r.got, e)
	return nil
}

func TestTick_FailedWritesAreTriedAgain(t *testing.T) {
	created := time.Date(2026, 11, 14, 10, 1, 0, 0, time.UTC)
	good := runningJob("good", "alpha-good", created)
	good.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}}
	good.Status.CompletionTime = &metav1.Time{Time: created.Add(time.Minute)}
	cs := fake.NewSimpleClientset(runningJob("hung", "alpha-web-sync", created), good)
	w := newTestWatcher(t, cs, scheduledCron(t, "alpha-web-sync", "*/5 * * * *", "Forbid", 0))
	w.now = func() time.Time { return created.Add(10 * time.Minute) }
	w.openEvents = func(context.Context, ...notify.EventType) ([]db.NotificationEvent, error) {
		return []db.NotificationEvent{{Project: "alpha", Title: "x", Extra: map[string]string{"cron": "alpha-good"}, CreatedAt: created}}, nil
	}
	r := &refuses{}
	w.emit = r.emit
	for range 4 {
		w.tick(context.Background())
	}
	if len(r.got) != 2 {
		t.Fatalf("events = %+v, want the overrun and the closed failure once each", r.got)
	}
}
