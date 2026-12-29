package handlers

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/backupjobs"
	"kuso/server/internal/kube"
)

// How a restore ended stays readable after its pod is gone, and a
// point-in-time restore is answered for by the same endpoint.
func TestAddonJobs_OutcomeOfEveryRestore(t *testing.T) {
	t.Parallel()
	h := backupsHandlerWithAddons(t,
		&kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg"}, Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}},
		&kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-copy"}, Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres",
			RestoreFrom: &kube.KusoAddonRestoreFrom{ID: "alpha-pg-1", SourceAddon: "alpha-pg", TargetTime: "2026-11-30T12:00:00Z"}}})
	restore := cronRunJob("alpha-pg-restore-1", "", true)
	restore.OwnerReferences = nil
	restore.Labels = map[string]string{"kuso.sislelabs.com/role": "restore", labelRestoreDest: "alpha-pg"}
	restore.Annotations = map[string]string{backupjobs.ReasonAnnotation: "cannot drop table users"}
	h.Kube.Clientset = fake.NewSimpleClientset(restore, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-copy-0", Namespace: "kuso"},
		Status: corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{Name: "pitr-fetch",
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: "restore failed: wrong key"}}}}},
	})
	h.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	r := chi.NewRouter()
	h.Mount(r)
	get := func(path string) string {
		t.Helper()
		rec := cronRunsReq(r, http.MethodGet, "/api/projects/alpha/addons/"+path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	if b := get("pg/backups/jobs/alpha-pg-restore-1"); !strings.Contains(b, `"phase":"Failed"`) || !strings.Contains(b, "cannot drop table users") {
		t.Errorf("failed restore: %s", b)
	}
	if b := get("copy/backups/jobs"); !strings.Contains(b, `"kind":"pitr-restore"`) || !strings.Contains(b, `"phase":"Failed"`) {
		t.Errorf("restored addon's jobs: %s", b)
	}
	if b := get("copy/backups/jobs/alpha-pg-1"); !strings.Contains(b, "wrong key") {
		t.Errorf("failed point-in-time restore: %s", b)
	}
	if b := get("pg/backups/jobs"); strings.Contains(b, "pitr-restore") {
		t.Errorf("the source lists its copy's restore: %s", b)
	}
}

func TestAddonJobs_UnschedulableBackupSaysWhy(t *testing.T) {
	t.Parallel()
	h := backupsHandlerWithAddons(t, &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg"}, Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}})
	job := cronRunJob("alpha-pg-backup-1", "alpha-pg-backup", false)
	job.Status.Active = 1
	h.Kube.Clientset = fake.NewSimpleClientset(job, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg-backup-1-x", Namespace: "kuso", Labels: map[string]string{"job-name": "alpha-pg-backup-1"}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
			Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes are available: 3 Insufficient memory."}}},
	})
	h.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	r := chi.NewRouter()
	h.Mount(r)
	rec := cronRunsReq(r, http.MethodGet, "/api/projects/alpha/addons/pg/backups/jobs")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"phase":"Running"`) || !strings.Contains(rec.Body.String(), "Insufficient memory") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
}

// A Job that gives up under OnFailure deletes its pod and the log with it.
func TestManualBackupKeepsItsFailedPod(t *testing.T) {
	t.Parallel()
	j := &batchv1.Job{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyOnFailure}}}}
	if keepFailedPods(j); j.Spec.Template.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Error(j.Spec.Template.Spec.RestartPolicy)
	}
}
