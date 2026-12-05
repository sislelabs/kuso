package runs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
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
	now := time.Now()
	for i := range pods {
		if is := podreason.ForPod(&pods[i], now); is != nil && is.Kind != podreason.KindRolloutStall {
			return issueText(is), nil
		}
	}
	for i := range pods {
		if msg := s.addonWait(ctx, ns, &pods[i], now); msg != "" {
			return msg, nil
		}
	}
	for i := range pods {
		if pods[i].Status.Phase == corev1.PodRunning && pods[i].DeletionTimestamp == nil {
			return "", nil
		}
	}
	// An active Job whose pod is still pulling its image or in its init
	// containers: exec and logs need a running container (SandboxPod).
	return StillStarting, nil
}

// StillStarting is the message of a run whose pod doesn't run yet.
const StillStarting = "still starting: pulling the image or waiting for its init containers"

const (
	waitForAddonsContainer = "wait-for-addons"
	// addonWaitQuiet: a fresh pod's first probes are often dropped until its
	// network policy lands; only a longer wait is worth naming.
	addonWaitQuiet = 15 * time.Second
)

// addonWait is why p still sits in its wait-for-addons init: the addon it
// is waiting for, and what state that addon is in. "" when it isn't there,
// or only just got there.
func (s *Service) addonWait(ctx context.Context, ns string, p *corev1.Pod, now time.Time) string {
	var started time.Time
	for _, st := range p.Status.InitContainerStatuses {
		if st.Name == waitForAddonsContainer && st.State.Running != nil {
			started = st.State.Running.StartedAt.Time
		}
	}
	if started.IsZero() || now.Sub(started) < addonWaitQuiet {
		return ""
	}
	tail := int64(20)
	lctx, cancel := context.WithTimeout(ctx, logTimeout)
	defer cancel()
	raw, _ := s.Kube.Clientset.CoreV1().Pods(ns).GetLogs(p.Name, &corev1.PodLogOptions{Container: waitForAddonsContainer, TailLines: &tail}).DoRaw(lctx)
	waiting := waitingAddons(string(raw))
	if len(waiting) == 0 {
		return fmt.Sprintf("waiting for its addons to answer (the %s step, for %s)", waitForAddonsContainer, now.Sub(started).Round(time.Second))
	}
	parts := make([]string, 0, len(waiting))
	for _, w := range waiting {
		parts = append(parts, fmt.Sprintf("%s host %s (%s)", w.name, w.addr, s.addonState(ctx, ns, w.addr)))
	}
	return fmt.Sprintf("waiting for %s, for %s; the command starts once it answers or the wait gives up", strings.Join(parts, " and "), now.Sub(started).Round(time.Second))
}

type addonTarget struct{ name, addr string }

// waitingAddons reads the wait-for-addons output: the addons it started
// waiting for and has not reached.
func waitingAddons(out string) []addonTarget {
	var waiting []addonTarget
	for _, line := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "wait-for-addons: ")
		if !ok {
			continue
		}
		if what, ok := strings.CutPrefix(rest, "waiting for "); ok {
			if name, addr, ok := strings.Cut(what, " at "); ok {
				waiting = append(waiting, addonTarget{name, addr})
			}
			continue
		}
		if name, _, ok := strings.Cut(rest, " reachable at "); ok {
			waiting = slices.DeleteFunc(waiting, func(t addonTarget) bool { return t.name == name })
		}
	}
	return waiting
}

// addonState says why the addon behind addr may not answer. In-cluster
// addon hosts start with the addon's CR name.
func (s *Service) addonState(ctx context.Context, ns, addr string) string {
	host, _, _ := strings.Cut(addr, ":")
	label, _, _ := strings.Cut(host, ".")
	for _, name := range []string{label, strings.TrimSuffix(label, "-pooler")} {
		a, err := s.Kube.GetKusoAddon(ctx, ns, name)
		if err != nil {
			continue
		}
		short := strings.TrimPrefix(a.Name, a.Spec.Project+"-")
		switch {
		case kube.InBin(a.Annotations):
			return fmt.Sprintf("addon %s is in the recycle bin; bring it back with `kuso trash restore %s addon/%s`", short, a.Spec.Project, short)
		case a.Spec.Stopped:
			return fmt.Sprintf("addon %s is stopped", short)
		default:
			return fmt.Sprintf("addon %s is not answering; see why with `kuso project addon logs %s %s`", short, a.Spec.Project, short)
		}
	}
	return "no addon of this project answers to that host"
}
