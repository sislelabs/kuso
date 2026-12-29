// Package podreason turns the scheduler's and kubelet's raw reasons for a
// pod that isn't running ("0/1 nodes are available: 1 node(s) had
// untolerated taint {node.kubernetes.io/disk-pressure: }") into one plain
// sentence, keeping the raw text as detail. The service rollup, the addon
// rollup and the pod/event endpoints all use it, so every surface explains
// a stuck pod the same way.
package podreason

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Kind values cross the wire (status.stuckReason); never rename them.
const (
	KindUnschedulable = "unschedulable"
	KindImagePull     = "image_pull"
	KindConfig        = "config_error"
	KindCrashLoop     = "crashloop"
	KindRolloutStall  = "rollout_stalled"
	KindNotListening  = "not_listening"
	KindNodeDown      = "node_down"
)

// StallAfter is how long a pod may stay not-ready, with no more specific
// reason, before its rollout counts as stuck.
const StallAfter = 10 * time.Minute

// NotListeningAfter is how long an app may run without answering its
// startup port before that counts as a problem rather than a slow start;
// NotListeningHint is when it is worth saying.
const (
	NotListeningAfter = 2 * time.Minute
	NotListeningHint  = 30 * time.Second
)

// startupKill is the shortest run a startup probe's kill can end (the chart
// allows 300s); a shorter one is the app's own exit.
const startupKill = 4 * time.Minute

// PortWait is an app container that runs while its startup port doesn't
// answer.
type PortWait struct {
	Port int32
	// For is how long the current run has lasted, Killed that an earlier
	// run ended the same way.
	For    time.Duration
	Killed bool
}

// NotListening reports an app that is up but whose port refuses the TCP
// startup probe. nil for addons, jobs and workers, which have none.
func NotListening(p *corev1.Pod, now time.Time) *PortWait {
	if p == nil || p.DeletionTimestamp != nil {
		return nil
	}
	var port int32
	for _, c := range p.Spec.Containers {
		if c.Name == "app" && c.StartupProbe != nil && c.StartupProbe.TCPSocket != nil {
			port = int32(c.StartupProbe.TCPSocket.Port.IntValue())
		}
	}
	if port == 0 {
		return nil
	}
	for i := range p.Status.ContainerStatuses {
		cs := &p.Status.ContainerStatuses[i]
		if cs.Name != "app" || cs.State.Running == nil || cs.Started == nil || *cs.Started {
			continue
		}
		w := &PortWait{Port: port, For: now.Sub(cs.State.Running.StartedAt.Time)}
		if t := cs.LastTerminationState.Terminated; t != nil && t.FinishedAt.Sub(t.StartedAt.Time) >= startupKill {
			w.Killed = true
		}
		if w.For >= NotListeningHint {
			return w
		}
	}
	return nil
}

// Summary is the sentence shown for it; listening is the port the app says
// it uses, 0 when unknown.
func (w *PortWait) Summary(listening int32) string {
	s := fmt.Sprintf("The app is running but nothing is listening on port %d", w.Port)
	if listening > 0 && listening != w.Port {
		s += fmt.Sprintf("; its log says it listens on %d", listening)
	} else if listening <= 0 {
		s += " (if it serves no port, make it a worker: --runtime worker)"
	}
	return s
}

// Issue is why one pod isn't serving.
type Issue struct {
	Kind string
	// Summary is the human sentence; Message is the raw scheduler/kubelet text.
	Summary string
	Message string
	Since   time.Time
	// Pod is the pod this is about, for an event lookup.
	Pod string
}

// PlacementGrace is how long a pod may wait for a node before that is a
// failure: services rolling together free each other's room in seconds, and a
// node autoscaler needs a minute or two.
const PlacementGrace = 2 * time.Minute

// AwaitingPlacement: no node has room yet, but it is too early to call that
// a failure.
func (i *Issue) AwaitingPlacement(now time.Time) bool {
	return i != nil && i.Kind == KindUnschedulable && now.Sub(i.Since) < PlacementGrace
}

// WaitingKind is the Kind of a container waiting on reason when it won't start
// without help, "" while it is only starting.
func WaitingKind(reason string) string {
	switch reason {
	case "ImagePullBackOff", "ErrImagePull", "InvalidImageName", "ErrImageNeverPull":
		return KindImagePull
	case "CreateContainerConfigError", "CreateContainerError", "RunContainerError":
		return KindConfig
	case "CrashLoopBackOff":
		return KindCrashLoop
	}
	return ""
}

// Summarize maps a waiting/condition reason plus its raw message to a
// plain sentence. Unknown reasons fall back to the raw text.
func Summarize(reason, message string) string {
	switch reason {
	case "Unschedulable", "SchedulerError":
		return SummarizeScheduling(message)
	case "ImagePullBackOff", "ErrImagePull":
		// The kubelet alternates between these two while retrying, and only
		// ErrImagePull carries the registry's reason, so the summary stays
		// generic and the specific cause lives in the raw message.
		if noArchVariant(message) {
			return "The image has no build for this node's CPU; use an image built for it, or run this on another node"
		}
		return "The image can't be pulled (check the image name, tag and registry access)"
	case "InvalidImageName":
		return "The image name is invalid"
	case "ErrImageNeverPull":
		return "The image isn't on the node and may not be pulled"
	case "CreateContainerConfigError":
		if miss, ok := parseMissing(message); ok {
			return "The" + strings.TrimPrefix(miss.text(), "the")
		}
		if strings.Contains(message, "not found") {
			return "A secret or config value the container needs is missing"
		}
		return "The container's configuration is invalid"
	case "CreateContainerError", "RunContainerError":
		return "The container couldn't be started"
	case "CrashLoopBackOff":
		return "The app keeps crashing on start"
	case "OOMKilled":
		return "The app ran out of memory and was killed; raise its memory limit in Settings → Scale"
	case "ContainerCreating", "PodInitializing":
		return "The container is still being created"
	}
	if message != "" {
		return message
	}
	return reason
}

var (
	missingSecretRE = regexp.MustCompile(`secret "([^"]+)" not found`)
	missingKeyRE    = regexp.MustCompile(`couldn't find key (\S+) in Secret (?:[^/\s]+/)?(\S+)`)
)

// SummarizeContainer is Summarize with the pod at hand: a missing Secret or
// key is named along with the variables that read it, which is what the
// user has to fix. Names only; no value is ever in scope here.
func SummarizeContainer(p *corev1.Pod, container, reason, message string) string {
	if reason != "CreateContainerConfigError" {
		return Summarize(reason, message)
	}
	var secret, key string
	if m := missingKeyRE.FindStringSubmatch(message); m != nil {
		key, secret = m[1], m[2]
	} else if m := missingSecretRE.FindStringSubmatch(message); m != nil {
		secret = m[1]
	}
	if secret == "" {
		return configSummary(p, container, message)
	}
	what := fmt.Sprintf("the secret %s doesn't exist", secret)
	if addon, ok := strings.CutSuffix(secret, "-conn"); ok {
		if project := p.Labels["kuso.sislelabs.com/project"]; project != "" {
			addon = strings.TrimPrefix(addon, project+"-")
		}
		what = fmt.Sprintf("%s has no connection secret (%s); no addon has that name, or it isn't ready yet", addon, secret)
	}
	if key != "" {
		what = fmt.Sprintf("the secret %s has no key %s", secret, key)
	}
	vars := secretVars(p, container, secret, key)
	switch {
	case len(vars) == 0:
		return strings.ToUpper(what[:1]) + what[1:]
	case len(vars) == 1:
		return fmt.Sprintf("Variable %s can't be read: %s", vars[0], what)
	case len(vars) > 3:
		return fmt.Sprintf("Variables %s and %d more can't be read: %s", strings.Join(vars[:3], ", "), len(vars)-3, what)
	}
	return fmt.Sprintf("Variables %s can't be read: %s", strings.Join(vars, ", "), what)
}

// secretVars names the container's variables that read secret (and key,
// when one is given) and aren't optional.
func secretVars(p *corev1.Pod, container, secret, key string) []string {
	var out []string
	for _, list := range [][]corev1.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for _, c := range list {
			if c.Name != container {
				continue
			}
			for _, e := range c.Env {
				if e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil {
					continue
				}
				ref := e.ValueFrom.SecretKeyRef
				if ref.Name != secret || (key != "" && ref.Key != key) || (ref.Optional != nil && *ref.Optional) || slices.Contains(out, e.Name) {
					continue
				}
				out = append(out, e.Name)
			}
		}
	}
	return out
}

// schedulingCauses is checked in order; the first hit names the cause.
var schedulingCauses = []struct{ needle, text string }{
	{"node.kubernetes.io/disk-pressure", "The node is low on disk, so the pod can't be scheduled"},
	{"node.kubernetes.io/memory-pressure", "The node is low on memory, so the pod can't be scheduled"},
	{"node.kubernetes.io/pid-pressure", "The node is running too many processes, so the pod can't be scheduled"},
	{"node.kubernetes.io/not-ready", "The node isn't ready, so the pod can't be scheduled"},
	{"node.kubernetes.io/unreachable", "The node is unreachable, so the pod can't be scheduled"},
	{"node.kubernetes.io/unschedulable", "The node is cordoned, so the pod can't be scheduled"},
	{"node(s) were unschedulable", "The node is cordoned, so the pod can't be scheduled"},
	{"insufficient cpu", "No node has enough unreserved CPU for the pod's request"},
	{"insufficient memory", "No node has enough unreserved memory for the pod's request"},
	{"insufficient ephemeral-storage", "No node has enough free disk for the pod's request"},
	{"too many pods", "Every node is at its pod limit"},
	{"didn't match pod's node affinity/selector", "No node matches the placement labels"},
	{"node affinity/selector", "No node matches the placement labels"},
	{"volume node affinity conflict", "The pod's volume lives on a node it can't run on"},
	{"unbound immediate persistentvolumeclaims", "The pod's storage volume isn't ready yet"},
	{"persistentvolumeclaim", "The pod's storage volume isn't ready yet"},
	{"didn't have free ports", "The port the pod needs is already taken on every node"},
	{"untolerated taint", genericTaint},
}

// SummarizeScheduling explains a PodScheduled=False message.
func SummarizeScheduling(message string) string {
	m := strings.ToLower(message)
	if strings.Contains(m, "topology spread") {
		for _, r := range []struct{ needle, name string }{{"insufficient cpu", "CPU"}, {"insufficient memory", "memory"}} {
			if strings.Contains(m, r.needle) {
				return "The replicas must run on different nodes, and no node left for this one has enough unreserved " + r.name + " for the pod's request"
			}
		}
	}
	for _, c := range schedulingCauses {
		if strings.Contains(m, c.needle) {
			if c.text == genericTaint {
				return taintSummary()
			}
			return c.text
		}
	}
	return "No node can run the pod right now"
}

// ForPod returns why the pod isn't serving, or nil when it's ready,
// finished, terminating, or simply still starting inside the stall
// window. Init containers gate the app containers, so they're read first.
func ForPod(p *corev1.Pod, now time.Time) *Issue {
	if p == nil || p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
		return nil
	}
	for _, list := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses} {
		for i := range list {
			w := list[i].State.Waiting
			if w == nil {
				continue
			}
			if kind := WaitingKind(w.Reason); kind != "" {
				reason := w.Reason
				if t := list[i].LastTerminationState.Terminated; kind == KindCrashLoop && t != nil && t.Reason == "OOMKilled" {
					reason = t.Reason
				}
				return &Issue{Kind: kind, Summary: SummarizeContainer(p, list[i].Name, reason, w.Message), Message: rawOf(w.Reason, w.Message), Since: sinceOf(p), Pod: p.Name}
			}
		}
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == "Unschedulable" {
			summary := archSummary(p)
			if summary == "" {
				summary = SummarizeScheduling(c.Message)
			}
			return &Issue{Kind: KindUnschedulable, Summary: summary, Message: rawOf(c.Reason, c.Message), Since: timeOr(c.LastTransitionTime, p.CreationTimestamp)}
		}
	}
	if podReady(p) {
		return nil
	}
	if since, down := nodeDown(p.Spec.NodeName); down {
		return &Issue{Kind: KindNodeDown, Summary: "Node " + p.Spec.NodeName + " isn't responding, so its pods can't run", Message: "node " + p.Spec.NodeName + " is NotReady", Since: since, Pod: p.Name}
	}
	if w := NotListening(p, now); w != nil && (w.Killed || w.For >= NotListeningAfter) {
		return &Issue{
			Kind:    KindNotListening,
			Summary: w.Summary(0),
			Message: fmt.Sprintf("running for %s, the TCP startup probe on port %d has not passed", roundDur(w.For), w.Port),
			Since:   now.Add(-w.For),
			Pod:     p.Name,
		}
	}
	since := p.CreationTimestamp.Time
	if since.IsZero() || now.Sub(since) < StallAfter {
		return nil
	}
	return &Issue{
		Kind:    KindRolloutStall,
		Summary: fmt.Sprintf("The new instance hasn't become ready in %s", roundDur(now.Sub(since))),
		Message: waitingText(p),
		Since:   since,
	}
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func waitingText(p *corev1.Pod) string {
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" {
			return rawOf(w.Reason, w.Message)
		}
	}
	return "pod " + string(p.Status.Phase) + ", not ready"
}

func rawOf(reason, message string) string {
	if message == "" {
		return reason
	}
	return reason + ": " + message
}

func sinceOf(p *corev1.Pod) time.Time { return p.CreationTimestamp.Time }

func timeOr(t, fallback metav1.Time) time.Time {
	if !t.IsZero() {
		return t.Time
	}
	return fallback.Time
}

func roundDur(d time.Duration) string {
	if d >= time.Hour {
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d min", int(d.Minutes()))
}

// Worst picks the issue to report for a set of pods: a hard cause
// (unschedulable, image, config) beats a crashloop, which beats a stall.
// Pods owned by a Job (release hooks share the instance label) are skipped.
func Worst(pods []*corev1.Pod, now time.Time) *Issue {
	var best *Issue
	rank := func(k string) int {
		switch k {
		case KindUnschedulable, KindImagePull, KindConfig, KindNodeDown:
			return 0
		case KindCrashLoop:
			return 1
		}
		return 2
	}
	for _, p := range pods {
		if owner := metav1.GetControllerOf(p); owner != nil && owner.Kind == "Job" {
			continue
		}
		is := ForPod(p, now)
		if is == nil {
			continue
		}
		if best == nil || rank(is.Kind) < rank(best.Kind) {
			best = is
		}
	}
	return best
}
