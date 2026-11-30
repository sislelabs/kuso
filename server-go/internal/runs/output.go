package runs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kuso/server/internal/kube"
	"kuso/server/internal/podreason"
)

const (
	annRunExitCode = "kuso.sislelabs.com/run-exit-code"

	// runContainer is the container name the kusorun chart renders.
	runContainer = "run"

	logTailLines = 2000
	logMaxBytes  = 256 << 10
	logTimeout   = 10 * time.Second
	// logRetryFor bounds how long a finished run waits for its output to
	// become readable before it is marked done without it.
	logRetryFor = time.Minute
)

// LogArchive keeps a finished run's output after its pod is gone.
// *db.DB implements it.
type LogArchive interface {
	SaveBuildLog(ctx context.Context, name, project, service, phase, logs string) error
}

// ArchiveKey is the archive row for a run. Build rows are keyed by CR
// name, which can't contain a colon.
func ArchiveKey(run string) string { return "run:" + run }

// runPods lists the pods of a run, live.
func (s *Service) runPods(ctx context.Context, ns, run string) ([]corev1.Pod, error) {
	list, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{"kuso.sislelabs.com/run": run}),
	})
	if err != nil {
		return nil, fmt.Errorf("list run pods: %w", err)
	}
	return list.Items, nil
}

// archiveOutput saves the run container's output (with kubelet timestamps,
// so followers can page it) before spec.done removes the pod.
func (s *Service) archiveOutput(ctx context.Context, ns string, r *kube.KusoRun, pods []corev1.Pod, phase string) error {
	if s.LogArchive == nil {
		return nil
	}
	lctx, cancel := context.WithTimeout(ctx, logTimeout)
	defer cancel()
	tail := int64(logTailLines)
	var out bytes.Buffer
	for i := range pods {
		if !runContainerStarted(&pods[i]) {
			continue
		}
		stream, err := s.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pods[i].Name, &corev1.PodLogOptions{
			Container: runContainer, TailLines: &tail, Timestamps: true,
		}).Stream(lctx)
		if err != nil {
			return fmt.Errorf("read run output: %w", err)
		}
		_, err = io.Copy(&out, stream)
		stream.Close()
		if err != nil {
			return fmt.Errorf("read run output: %w", err)
		}
	}
	if out.Len() == 0 {
		return nil
	}
	if err := s.LogArchive.SaveBuildLog(lctx, ArchiveKey(r.Name), r.Spec.Project,
		serviceShort(r.Spec.Project, r.Spec.Service), phase, lastBytes(out.String(), logMaxBytes)); err != nil {
		return fmt.Errorf("save run output: %w", err)
	}
	return nil
}

// lastBytes keeps at most max bytes from the end of s, from a line start.
// NULs are dropped: Postgres TEXT can't hold them.
func lastBytes(s string, max int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�")
	if len(s) <= max {
		return s
	}
	s = s[len(s)-max:]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return s
}

func runContainerState(p *corev1.Pod) *corev1.ContainerState {
	for i := range p.Status.ContainerStatuses {
		if p.Status.ContainerStatuses[i].Name == runContainer {
			return &p.Status.ContainerStatuses[i].State
		}
	}
	return nil
}

func runContainerStarted(p *corev1.Pod) bool {
	st := runContainerState(p)
	return st == nil || st.Running != nil || (st.Terminated != nil && !st.Terminated.StartedAt.IsZero())
}

// failure explains why a failed run failed, with the command's exit code
// when it ran at all.
func failure(r *kube.KusoRun, cond *batchv1.JobCondition, pods []corev1.Pod) (msg string, exitCode *int32) {
	if cond.Reason == batchv1.JobReasonDeadlineExceeded {
		msg = fmt.Sprintf("timed out after %ds", r.Spec.TimeoutSeconds)
		if why := r.Annotations[annRunMessage]; why != "" {
			msg += " without starting: " + why
		}
		return msg, nil
	}
	for i := range pods {
		p := &pods[i]
		st := runContainerState(p)
		if st == nil || st.Terminated == nil {
			if p.Status.Reason != "" { // Evicted, NodeLost, ...
				return strings.TrimSpace(p.Status.Reason + ": " + p.Status.Message), nil
			}
			continue
		}
		t := st.Terminated
		code := t.ExitCode
		switch {
		case t.Reason == "OOMKilled":
			return "killed: out of memory (raise it with --memory)", &code
		case t.Reason == "StartError" || t.Reason == "ContainerCannotRun":
			return "the command could not be started: " + startErrorText(t.Message), &code
		default:
			return fmt.Sprintf("the command exited with code %d", code), &code
		}
	}
	if cond.Message != "" {
		return cond.Message, nil
	}
	return "job failed", nil
}

// startErrorText keeps the part of an OCI runtime error that names the
// problem (`exec: "foo": executable file not found in $PATH`).
func startErrorText(m string) string {
	m = strings.TrimSpace(m)
	if i := strings.LastIndex(m, "exec: "); i >= 0 {
		return m[i:]
	}
	return m
}

func issueText(is *podreason.Issue) string {
	if is.Message == "" {
		return is.Summary
	}
	return is.Summary + " (" + is.Message + ")"
}

// waitingIssue is why a run's container hasn't started, "" when it has or
// is simply still starting.
func (s *Service) waitingIssue(ctx context.Context, ns, run string) (string, error) {
	var pods []corev1.Pod
	cached := false
	if s.Kube.Cache != nil {
		var list []*corev1.Pod
		if list, cached = s.Kube.Cache.ListPodsByLabel(labels.SelectorFromSet(labels.Set{"kuso.sislelabs.com/run": run})); cached {
			for _, p := range list {
				if p.Namespace == ns {
					pods = append(pods, *p)
				}
			}
		}
	}
	if !cached {
		var err error
		if pods, err = s.runPods(ctx, ns, run); err != nil {
			return "", err
		}
	}
	for i := range pods {
		if is := podreason.ForPod(&pods[i], time.Now()); is != nil && is.Kind != podreason.KindRolloutStall {
			return issueText(is), nil
		}
	}
	return "", nil
}
