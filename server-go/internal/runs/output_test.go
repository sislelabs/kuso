package runs

import (
	"context"
	"errors"
	"log/slog"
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
	kfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

type fakeArchive struct {
	rows map[string]string
	err  error
}

func (f *fakeArchive) SaveBuildLog(_ context.Context, name, project, service, phase, logs string) error {
	if f.err != nil {
		return f.err
	}
	f.rows[name] = project + "/" + service + "/" + phase + ": " + logs
	return nil
}

const runName = "alpha-web-run-1"

func runFixture(t *testing.T, ann map[string]string, job batchv1.JobStatus, pod *corev1.PodStatus) (*Poller, *fakeArchive) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kube.GVRRuns: "KusoRunList"})
	if ann == nil {
		ann = map[string]string{annRunPhase: "running"}
	}
	m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoRun{
		ObjectMeta: metav1.ObjectMeta{Name: runName, Namespace: "kuso", Annotations: ann},
		Spec:       kube.KusoRunSpec{Project: "alpha", Service: "alpha-web", TimeoutSeconds: 60},
	})
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRRuns.GroupVersion().WithKind("KusoRun"))
	if err := dyn.Tracker().Create(kube.GVRRuns, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	cs := kfake.NewSimpleClientset(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: runName, Namespace: "kuso"}, Status: job})
	if pod != nil {
		if err := cs.Tracker().Add(&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: runName + "-x", Namespace: "kuso", Labels: map[string]string{"kuso.sislelabs.com/run": runName}},
			Status:     *pod,
		}); err != nil {
			t.Fatal(err)
		}
	}
	arch := &fakeArchive{rows: map[string]string{}}
	return &Poller{Svc: &Service{Kube: &kube.Client{Dynamic: dyn, Clientset: cs}, Namespace: "kuso", Logger: slog.Default(), LogArchive: arch}, Logger: slog.Default()}, arch
}

func observed(t *testing.T, p *Poller) *kube.KusoRun {
	t.Helper()
	ctx := context.Background()
	r, err := p.Svc.Kube.GetKusoRun(ctx, "kuso", runName)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.observe(ctx, "kuso", r); err != nil {
		t.Fatalf("observe: %v", err)
	}
	r, err = p.Svc.Kube.GetKusoRun(ctx, "kuso", runName)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func jobCond(typ batchv1.JobConditionType, reason string) batchv1.JobStatus {
	return batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: typ, Status: corev1.ConditionTrue, Reason: reason,
		Message: "Job has reached the specified backoff limit", LastTransitionTime: metav1.Now()}}}
}

func terminated(code int32, reason, msg string) *corev1.PodStatus {
	return &corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: "run",
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason, Message: msg, StartedAt: metav1.Now()}}}}}
}

// H3: spec.done removes the pod, so the output must be kept first.
func TestObserve_KeepsOutputBeforeTheRunIsDone(t *testing.T) {
	t.Parallel()
	p, arch := runFixture(t, nil, jobCond(batchv1.JobComplete, ""), terminated(0, "Completed", ""))
	r := observed(t, p)
	if got := arch.rows[ArchiveKey(runName)]; got != "alpha/web/succeeded: fake logs" {
		t.Errorf("archived = %q", got)
	}
	if r.Annotations[annRunPhase] != "succeeded" || r.Annotations[annRunExitCode] != "0" || !r.Spec.Done {
		t.Errorf("run = %v done=%v", r.Annotations, r.Spec.Done)
	}
}

func TestObserve_OutputNotKeptHoldsDoneForABit(t *testing.T) {
	t.Parallel()
	p, arch := runFixture(t, nil, jobCond(batchv1.JobComplete, ""), terminated(0, "Completed", ""))
	arch.err = errors.New("db down")
	r, _ := p.Svc.Kube.GetKusoRun(context.Background(), "kuso", runName)
	if err := p.observe(context.Background(), "kuso", r); err == nil {
		t.Fatal("observe ended the run although its output was not kept")
	}
	old := jobCond(batchv1.JobComplete, "")
	old.Conditions[0].LastTransitionTime = metav1.NewTime(time.Now().Add(-2 * logRetryFor))
	p, arch = runFixture(t, nil, old, terminated(0, "Completed", ""))
	arch.err = errors.New("db down")
	if r := observed(t, p); r.Annotations[annRunPhase] != "succeeded" {
		t.Errorf("phase = %q, want succeeded once the wait is over", r.Annotations[annRunPhase])
	}
}

// M4: exit codes and real reasons instead of "backoff limit".
func TestObserve_FailureReasonAndExitCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, code, want string
		pod              *corev1.PodStatus
	}{
		{"exit 7", "7", "exited with code 7", terminated(7, "Error", "")},
		{"oom", "137", "out of memory", terminated(137, "OOMKilled", "")},
		{"not found", "128", `exec: "nope": executable file not found`, terminated(128, "StartError",
			`failed to create containerd task: runc create failed: unable to start container process: exec: "nope": executable file not found in $PATH: unknown`)},
		{"evicted", "", "Evicted: The node was low on resource", &corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "The node was low on resource: ephemeral-storage."}},
		{"no pod", "", "backoff limit", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := runFixture(t, nil, jobCond(batchv1.JobFailed, "BackoffLimitExceeded"), tc.pod)
			r := observed(t, p)
			if msg := r.Annotations[annRunMessage]; !strings.Contains(msg, tc.want) {
				t.Errorf("message = %q, want %q", msg, tc.want)
			}
			if got := r.Annotations[annRunExitCode]; got != tc.code {
				t.Errorf("exit code = %q, want %q", got, tc.code)
			}
		})
	}
}

func TestObserve_TimedOutRunKeepsItsOutput(t *testing.T) {
	t.Parallel()
	p, arch := runFixture(t, nil, batchv1.JobStatus{Active: 1, Conditions: jobCond(batchv1.JobFailureTarget, "DeadlineExceeded").Conditions}, &corev1.PodStatus{Phase: corev1.PodRunning})
	observed(t, p)
	if arch.rows[ArchiveKey(runName)] == "" {
		t.Error("output of a timed-out run was not kept while its pod existed")
	}
	p, _ = runFixture(t, nil, jobCond(batchv1.JobFailed, "DeadlineExceeded"), nil)
	if msg := observed(t, p).Annotations[annRunMessage]; msg != "timed out after 60s" {
		t.Errorf("message = %q", msg)
	}
}

// M4: a container that can't start is pending with the reason, not running.
func TestObserve_WaitingReason(t *testing.T) {
	t.Parallel()
	waiting := &corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "run",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError", Message: `secret "alpha-nope-conn" not found`}}}}}
	p, _ := runFixture(t, map[string]string{annRunPhase: "pending"}, batchv1.JobStatus{Active: 1}, waiting)
	r := observed(t, p)
	if r.Annotations[annRunPhase] != "pending" || !strings.Contains(r.Annotations[annRunMessage], "alpha-nope-conn") {
		t.Errorf("annotations = %v", r.Annotations)
	}
	p, _ = runFixture(t, map[string]string{annRunPhase: "pending", annRunMessage: "stuck"}, batchv1.JobStatus{Active: 1}, &corev1.PodStatus{Phase: corev1.PodRunning})
	r = observed(t, p)
	if r.Annotations[annRunPhase] != "running" || r.Annotations[annRunMessage] != "" {
		t.Errorf("annotations = %v, want running without a message", r.Annotations)
	}
}

// A Job with an active pod still pulling its image isn't running: a
// sandbox reported running then refused its first exec.
func TestObserve_PullingIsNotRunning(t *testing.T) {
	t.Parallel()
	pulling := &corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "run",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}}}}
	p, _ := runFixture(t, map[string]string{annRunPhase: "pending"}, batchv1.JobStatus{Active: 1}, pulling)
	if r := observed(t, p); r.Annotations[annRunPhase] != "pending" || r.Annotations[annRunMessage] != StillStarting {
		t.Errorf("pulling: %v, want pending and still starting", r.Annotations)
	}
	p, _ = runFixture(t, map[string]string{annRunPhase: "pending", annRunMessage: StillStarting}, batchv1.JobStatus{Active: 1}, &corev1.PodStatus{Phase: corev1.PodRunning})
	if r := observed(t, p); r.Annotations[annRunPhase] != "running" || r.Annotations[annRunMessage] != "" {
		t.Errorf("started: %v, want running", r.Annotations)
	}
}

func TestLastBytes(t *testing.T) {
	t.Parallel()
	if got := lastBytes("aaa\nbbb\nccc\n", 9); got != "ccc\n" && got != "bbb\nccc\n" {
		t.Errorf("got %q", got)
	}
	if got := lastBytes("a\x00b", 10); got != "ab" {
		t.Errorf("got %q", got)
	}
}
