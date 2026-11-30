package backupjobs

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/volbackup"
)

var now = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func job(name string, labels map[string]string, phase batchv1.JobConditionType, at time.Time) *batchv1.Job {
	j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop"}}}
	for k, v := range labels {
		j.Labels[k] = v
	}
	if phase != "" {
		j.Status.Conditions = []batchv1.JobCondition{{Type: phase, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at), Message: "Job has reached the specified backoff limit"}}
	}
	return j
}

func manual(name string, phase batchv1.JobConditionType) *batchv1.Job {
	j := job(name, nil, phase, now)
	j.Annotations = map[string]string{manualAnn: "manual"}
	j.Spec.Template.Labels = map[string]string{roleLabel: "backup", addonLabel: "shop-db", kube.LabelProject: "shop"}
	return j
}

func vol(role, kind string) map[string]string {
	return map[string]string{volbackup.LabelRole: role, volbackup.LabelKind: kind, volbackup.LabelEnv: "shop-web-production", volbackup.LabelVolume: "uploads"}
}

// Every one-off restore, backup and drill that fails is announced once, a
// restore that worked too; scheduled runs, other Jobs and old news are not.
func TestWatcher_AnnouncesOutcomes(t *testing.T) {
	restore := map[string]string{roleLabel: roleRestore, addonLabel: "db"}
	cron := manual("cron-run", batchv1.JobFailed)
	cron.Spec.Template.Labels = map[string]string{"kuso.sislelabs.com/cron": "c"}
	unmanual := manual("shop-db-backup-123", batchv1.JobFailed)
	unmanual.Annotations = nil
	cs := kubefake.NewSimpleClientset(
		job("r-failed", restore, batchv1.JobFailed, now.Add(-time.Minute)),
		job("r-ok", restore, batchv1.JobComplete, now),
		job("r-running", restore, "", now),
		job("r-old", restore, batchv1.JobFailed, now.Add(-2*time.Hour)),
		job("drill", map[string]string{roleLabel: roleDrill, addonLabel: "shop-db"}, batchv1.JobFailed, now),
		job("vr-failed", vol(volbackup.RoleRestore, "restore"), batchv1.JobFailed, now),
		job("vr-ok", vol(volbackup.RoleRestore, "restore"), batchv1.JobComplete, now),
		job("vb-manual", vol(volbackup.RoleBackup, "manual"), batchv1.JobFailed, now),
		job("vb-manual-ok", vol(volbackup.RoleBackup, "manual"), batchv1.JobComplete, now),
		job("vb-scheduled", vol(volbackup.RoleBackup, "scheduled"), batchv1.JobFailed, now),
		manual("backup", batchv1.JobFailed), manual("backup-ok", batchv1.JobComplete), cron, unmanual,
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "kuso", Labels: map[string]string{"job-name": "r-failed"}},
			Status: corev1.PodStatus{
				InitContainerStatuses: []corev1.ContainerStatus{{Name: "fetch", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}}},
				ContainerStatuses:     []corev1.ContainerStatus{{Name: "restore", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}},
			},
		},
	)
	got := map[string]notify.Event{}
	w := &Watcher{Kube: &kube.Client{Clientset: cs}, Logger: slog.New(slog.DiscardHandler), now: func() time.Time { return now },
		emit: func(e notify.Event) {
			if _, dup := got[e.Extra["job"]]; dup {
				t.Errorf("%s announced twice", e.Extra["job"])
			}
			got[e.Extra["job"]] = e
		}}
	w.tick(context.Background())
	w.tick(context.Background())
	want := map[string]notify.EventType{
		"r-failed": notify.EventBackupFailed, "r-ok": notify.EventBackupOK, "drill": notify.EventBackupFailed,
		"vr-failed": notify.EventBackupFailed, "vr-ok": notify.EventBackupOK, "vb-manual": notify.EventBackupFailed, "backup": notify.EventBackupFailed,
	}
	for name, typ := range want {
		e, ok := got[name]
		if !ok || e.Type != typ || e.Project != "shop" || e.URL == "" || e.Body == "" {
			t.Errorf("%s: %+v", name, e)
		}
		delete(got, name)
	}
	for name := range got {
		t.Errorf("%s was announced", name)
	}
	// The log the fake serves; what matters is that the reason outlives the pod.
	j, err := cs.BatchV1().Jobs("kuso").Get(context.Background(), "r-failed", metav1.GetOptions{})
	if err != nil || j.Annotations[ReasonAnnotation] != "fake logs" {
		t.Fatalf("recorded reason = %q %v", j.Annotations[ReasonAnnotation], err)
	}
	if err := cs.CoreV1().Pods("kuso").Delete(context.Background(), "p", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := Reason(context.Background(), w.Kube, j); got != "fake logs" {
		t.Errorf("reason after the pod is gone = %q", got)
	}
	j, _ = cs.BatchV1().Jobs("kuso").Get(context.Background(), "backup", metav1.GetOptions{})
	if j.Annotations[ReasonAnnotation] != "Job has reached the specified backoff limit" {
		t.Errorf("no pod left: %q", j.Annotations[ReasonAnnotation])
	}
}

func TestFromLog(t *testing.T) {
	for in, want := range map[string]string{
		"==> start\nERROR: relation x\n==> cleanup\n":                                                 "relation x",
		"ERROR:  cannot drop table users because other objects depend on it\nDETAIL:  view v depends": "cannot drop table users because other objects depend on it",
		"one\n\ntwo\n": "two",
		"==> checksum MISMATCH: manifest=a actual=b\n": "==> checksum MISMATCH: manifest=a actual=b",
	} {
		if got := FromLog(in); got != want {
			t.Errorf("FromLog(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPublic_HidesRows(t *testing.T) {
	for _, in := range []string{
		"psql:<stdin>:9: ERROR:  duplicate key value violates unique constraint \"users_email_key\"\nDETAIL:  Key (email)=(secret@example.com) already exists.\nCONTEXT:  COPY users, line 1: \"secret@example.com\"",
		"ERROR 1062 (23000) at line 45: Duplicate entry 'secret@example.com' for key 'users.email'",
		`E11000 duplicate key error collection: shop.users index: _id_ dup key: { _id: "secret@example.com" }`,
		`invalid input syntax for type integer: "secret@example.com"`,
	} {
		got := Public(in)
		if strings.Contains(got, "secret@") || got == "" {
			t.Errorf("Public(%q) = %q", in, got)
		}
	}
	if got := Public("cannot drop table users because other objects depend on it"); !strings.Contains(got, "depend on it") {
		t.Errorf("a harmless reason was hidden: %q", got)
	}
}
