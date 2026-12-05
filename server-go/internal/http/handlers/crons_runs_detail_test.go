package handlers

import (
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func cronPod(job string, age int64, code int32, reason string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: job + "-x", Labels: map[string]string{"job-name": job}, CreationTimestamp: metav1.NewTime(time.Unix(age, 0))},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: "cron", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason}},
		}}},
	}
}

func TestCronRun_SaysHowTheCommandEnded(t *testing.T) {
	t.Parallel()
	failed := func(msg string) *batchv1.Job {
		return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j"}, Status: batchv1.JobStatus{Failed: 3, Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Message: msg},
		}}}
	}
	const limit = "Job has reached the specified backoff limit"
	for _, tc := range []struct {
		name string
		job  *batchv1.Job
		pods []corev1.Pod
		code int32
		msg  string
	}{
		{"one try", failed(limit), []corev1.Pod{cronPod("j", 1, 9, "Error")}, 9, "the command exited with code 9"},
		{"the last of three", failed(limit), []corev1.Pod{cronPod("j", 3, 4, "Error"), cronPod("j", 1, 9, "Error"), cronPod("j", 2, 9, "Error"), cronPod("k", 9, 1, "Error")}, 4, "the command exited with code 4 (tried 3 times)"},
		{"out of memory", failed(limit), []corev1.Pod{cronPod("j", 1, 137, "OOMKilled")}, 137, "OOMKilled"},
		{"too slow", failed("Job was active longer than specified deadline"), []corev1.Pod{cronPod("j", 1, 137, "Error")}, 137, "Job was active longer than specified deadline"},
	} {
		run := jobRun(tc.job)
		run.addPodDetail(tc.pods)
		if run.ExitCode == nil || *run.ExitCode != tc.code || run.Message != tc.msg {
			t.Errorf("%s: %+v, want %d %q", tc.name, run, tc.code, tc.msg)
		}
	}
}

func TestRunningJob_SaysWhyItsPodIsWaiting(t *testing.T) {
	t.Parallel()
	pending := func(status corev1.PodStatus) []corev1.Pod {
		status.Phase = corev1.PodPending
		return []corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "j-x", Labels: map[string]string{"job-name": "j"}}, Status: status}}
	}
	for _, tc := range []struct {
		name string
		pods []corev1.Pod
		msg  string
	}{
		{"unschedulable", pending(corev1.PodStatus{Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable,
			Message: "0/3 nodes are available: 3 Insufficient memory.",
		}}}), "Unschedulable 0/3 nodes are available: 3 Insufficient memory."},
		{"init container image", pending(corev1.PodStatus{InitContainerStatuses: []corev1.ContainerStatus{{
			Name: "wait", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "back-off pulling"}},
		}}, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "c", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
		}}}), "ImagePullBackOff back-off pulling"},
		{"just started", pending(corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name: "c", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}},
		}}}), ""},
	} {
		run := jobRun(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j"}, Status: batchv1.JobStatus{Active: 1}})
		if run.Phase != "Running" {
			t.Fatalf("phase %q", run.Phase)
		}
		run.addPodDetail(tc.pods)
		if run.Message != tc.msg {
			t.Errorf("%s: message %q, want %q", tc.name, run.Message, tc.msg)
		}
	}
}
