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
