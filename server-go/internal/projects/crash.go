package projects

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
	"kuso/server/internal/linescan"
)

// CrashReport is the wire shape for GET .../services/{s}/crash: the last
// time one of the env's containers died, what it printed before dying,
// and the classifier's reading of that output. It answers "why does it
// keep crashing" without leaving the deployments view.
type CrashReport struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Restarts  int32  `json:"restarts"`
	// Reason/ExitCode/FinishedAt come from the container's last
	// termination (Error, OOMKilled, Completed …).
	Reason     string `json:"reason,omitempty"`
	ExitCode   int32  `json:"exitCode"`
	FinishedAt string `json:"finishedAt,omitempty"`
	// Log is the tail of the run that died, oldest first.
	Log []string `json:"log"`
	// LogUnavailable: the container's output could not be read, so an empty
	// Log doesn't mean it printed nothing.
	LogUnavailable bool `json:"logUnavailable,omitempty"`
	// TerminationMessage is what the container left in its termination log.
	TerminationMessage string                   `json:"terminationMessage,omitempty"`
	Classification     *failures.Classification `json:"classification,omitempty"`
	// StoppedByHealthcheck: the kubelet stopped this run because its
	// liveness check failed; ExitCode is the app's answer to that stop.
	StoppedByHealthcheck bool `json:"stoppedByHealthcheck,omitempty"`
}

// ContainerWaiting is a current container that cannot start at all
// (ErrImagePull, CreateContainerConfigError …): there is no exit to
// explain, so the kubelet's full message is the answer.
type ContainerWaiting struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Reason    string `json:"reason"`
	Message   string `json:"message,omitempty"`
}

const (
	crashClassifyLines = 50
	crashShownLines    = 12
)

// crashTarget is the container whose last run is the one to explain.
type crashTarget struct {
	pod       *corev1.Pod
	container string
	restarts  int32
	term      *corev1.ContainerStateTerminated
	// previous: the termination belongs to an earlier container (the
	// kubelet already restarted it), so its logs are the Previous ones.
	previous bool
}

// pickCrash chooses the most recent termination among the env's pods,
// preferring pods of the current ReplicaSet (a draining old pod's exit
// isn't the failure being asked about) and non-zero exits.
func pickCrash(pods []corev1.Pod, currentRS string) *crashTarget {
	var best *crashTarget
	score := func(t *crashTarget) (int, time.Time) {
		s := 0
		if podIsCurrent(t.pod, currentRS) {
			s += 2
		}
		if t.term.ExitCode != 0 {
			s++
		}
		return s, t.term.FinishedAt.Time
	}
	for i := range pods {
		p := &pods[i]
		if p.DeletionTimestamp != nil {
			continue
		}
		if owner := metav1.GetControllerOf(p); owner != nil && owner.Kind == "Job" {
			continue
		}
		for _, cs := range p.Status.ContainerStatuses {
			var t *crashTarget
			switch {
			case cs.State.Terminated != nil:
				t = &crashTarget{pod: p, container: cs.Name, restarts: cs.RestartCount, term: cs.State.Terminated}
			case cs.LastTerminationState.Terminated != nil && cs.RestartCount > 0:
				t = &crashTarget{pod: p, container: cs.Name, restarts: cs.RestartCount, term: cs.LastTerminationState.Terminated, previous: true}
			default:
				continue
			}
			if best == nil {
				best = t
				continue
			}
			bs, bt := score(best)
			ts, tt := score(t)
			if ts > bs || (ts == bs && tt.After(bt)) {
				best = t
			}
		}
	}
	return best
}

// pickWaiting finds a current pod's container that is stuck before it
// ever ran. Reasons that resolve on their own, or that a termination
// already explains (CrashLoopBackOff), don't count.
func pickWaiting(pods []corev1.Pod, currentRS string) *ContainerWaiting {
	for i := range pods {
		p := &pods[i]
		if !podIsCurrent(p, currentRS) {
			continue
		}
		for _, list := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses} {
			for _, cs := range list {
				w := cs.State.Waiting
				if w == nil {
					continue
				}
				switch w.Reason {
				case "", "ContainerCreating", "PodInitializing", "CrashLoopBackOff":
					continue
				}
				return &ContainerWaiting{Pod: p.Name, Container: cs.Name, Reason: w.Reason, Message: w.Message}
			}
		}
	}
	return nil
}

// CrashReport reads the env's latest container termination, and a
// container stuck waiting to start. Both nil when there is nothing to
// explain.
func (s *Service) CrashReport(ctx context.Context, project, service, env string) (*CrashReport, *ContainerWaiting, error) {
	ns, envCR, err := s.resolveOwnedEnv(ctx, project, service, env)
	if err != nil {
		return nil, nil, err
	}
	pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/instance=" + envCR.Name,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list pods: %w", err)
	}
	currentRS := s.currentReplicaSet(ctx, ns, envCR.Name)
	waiting := pickWaiting(pods.Items, currentRS)
	t := pickCrash(pods.Items, currentRS)
	if t == nil {
		return nil, waiting, nil
	}
	lines, logErr := s.containerLogTail(ctx, ns, t.pod.Name, t.container, t.previous, crashClassifyLines)
	if logErr != nil {
		slog.Warn("crash report: read log", "ns", ns, "pod", t.pod.Name, "container", t.container, "previous", t.previous, "err", logErr)
	}
	evidence := lines
	if len(evidence) == 0 {
		evidence = messageLines(t.term.Message)
	}
	cls := failures.Classify(evidence, failures.Signal{Reason: t.term.Reason, ExitCode: t.term.ExitCode, Runtime: true})
	stopped := t.term.Reason != "OOMKilled" && livenessOn(&envCR.Spec) && s.livenessKilled(ctx, ns, t.pod.Name)
	if stopped {
		cls = livenessClassification(project, kube.ServiceShort(project, service), envCR, t.term.ExitCode)
	}
	shown := lines
	if len(shown) > crashShownLines {
		shown = shown[len(shown)-crashShownLines:]
	}
	out := &CrashReport{
		Pod:       t.pod.Name,
		Container: t.container,
		Restarts:  t.restarts,
		Reason:    t.term.Reason,
		ExitCode:  t.term.ExitCode,
		Log:       shown,

		LogUnavailable:     logErr != nil,
		TerminationMessage: strings.TrimSpace(t.term.Message),

		StoppedByHealthcheck: stopped,
	}
	if !t.term.FinishedAt.IsZero() {
		out.FinishedAt = t.term.FinishedAt.UTC().Format(time.RFC3339)
	}
	if out.Log == nil {
		out.Log = []string{}
	}
	if cls.Kind != failures.KindGeneric {
		if r := cls.Remediation; r != nil {
			// The classifier doesn't know which service it read.
			rem := *r
			rem.Fix = strings.ReplaceAll(rem.Fix, "<project> <service>", project+" "+kube.ServiceShort(project, service))
			cls.Remediation = &rem
		}
		out.Classification = &cls
	}
	return out, waiting, nil
}

// livenessClassification explains a container its liveness check keeps
// stopping: the exit code is the app's answer to that stop, so the fix is
// the check, not the app's start.
func livenessClassification(project, service string, envCR *kube.KusoEnvironment, exitCode int32) failures.Classification {
	envFlag := ""
	if !isProductionEnv(envCR) {
		envFlag = " --env " + envCR.Labels[labelEnv]
	}
	set := fmt.Sprintf("kuso service set %s %s", project, service)
	exit := ""
	if exitCode > 0 {
		exit = fmt.Sprintf(" Exit code %d is how the app answered being stopped, not a crash.", exitCode)
	}
	path := hcPathOf(&envCR.Spec)
	if path == "" {
		return failures.Classification{
			Kind: failures.KindHealthcheckFailed, Tab: failures.TabSettings,
			Summary: "The port check found nothing answering on the service's port, so the app was stopped and restarted." + exit,
			Remediation: &failures.Remediation{
				Title:  "Make the app listen on its port, or run it as a worker",
				Detail: "A process that serves no port (a queue consumer, a scheduler) should be a worker: no port checks, no address.",
				Fix:    fmt.Sprintf("%s --port <port the app listens on>\n%s --runtime worker", set, set),
			},
		}
	}
	test := fmt.Sprintf("kuso service test-healthcheck %s %s --path %s", project, service, path)
	if p := envCR.Spec.Healthcheck.Port; p > 0 {
		test += fmt.Sprintf(" --port %d", p)
	}
	return failures.Classification{
		Kind: failures.KindHealthcheckFailed, Tab: failures.TabSettings,
		Summary: fmt.Sprintf("The health check (GET %s) kept failing, so the app was stopped and restarted.%s", path, exit),
		Remediation: &failures.Remediation{
			Title:  "Fix the health check settings",
			Detail: "See what the check gets, then point it at a path and port that answer, or remove it to go back to the port check.",
			Fix:    fmt.Sprintf("%s%s\n%s --healthcheck-path <path that answers>\n%s --healthcheck-path ''", test, envFlag, set, set),
		},
	}
}

// containerLogTail reads the last n lines of one container's run.
// On an error the lines read so far come with it.
func (s *Service) containerLogTail(ctx context.Context, ns, pod, container string, previous bool, n int64) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stream, err := s.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pod, &corev1.PodLogOptions{
		Container: container,
		Previous:  previous,
		TailLines: &n,
	}).Stream(ctx)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	var out []string
	sc := bufio.NewScanner(stream)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	sc.Split(linescan.Lines(linescan.DefaultMaxLine))
	for sc.Scan() {
		if l := sc.Text(); l != "" {
			out = append(out, l)
		}
	}
	return out, sc.Err()
}

func messageLines(msg string) []string {
	var out []string
	for l := range strings.Lines(msg) {
		if l = strings.TrimRight(l, "\r\n"); l != "" {
			out = append(out, l)
		}
	}
	return out
}
