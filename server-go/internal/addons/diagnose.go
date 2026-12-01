package addons

import (
	"bufio"
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/linescan"
	"kuso/server/internal/podreason"
)

const (
	addonLogTailDefault = 100
	AddonLogTailMax     = 1000
	addonLogMaxPods     = 5
	addonEventsMax      = 50
)

// AddonLog is the tail of one container's run.
type AddonLog struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
	// Previous: the run before the container's last restart.
	Previous bool     `json:"previous,omitempty"`
	Lines    []string `json:"lines"`
	// Error says why there are no lines ("the container hasn't started").
	Error string `json:"error,omitempty"`
}

// AddonEvent is one kube event about the addon's pods or workload. Same
// wire shape as a service's pod events.
type AddonEvent struct {
	Type      string `json:"type"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
	Summary   string `json:"summary,omitempty"`
	Object    string `json:"object"`
	Count     int32  `json:"count"`
	FirstSeen string `json:"firstSeen,omitempty"`
	LastSeen  string `json:"lastSeen,omitempty"`
}

// addonPods is the addon's own pods, newest first. Backup and other Job
// pods share the instance label and aren't the addon.
func (s *Service) addonPods(ctx context.Context, project, addon string) (*kube.KusoAddon, string, []corev1.Pod, error) {
	if project == "" || addon == "" {
		return nil, "", nil, fmt.Errorf("%w: project and addon are required", ErrInvalid)
	}
	cr, err := s.GetOwned(ctx, project, addon)
	if err != nil {
		return nil, "", nil, err
	}
	ns := s.nsFor(ctx, project)
	list, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/instance=" + cr.Name,
	})
	if err != nil {
		return nil, "", nil, fmt.Errorf("list pods: %w", err)
	}
	pods := make([]corev1.Pod, 0, len(list.Items))
	for _, p := range list.Items {
		if o := metav1.GetControllerOf(&p); o != nil && o.Kind == "Job" {
			continue
		}
		pods = append(pods, p)
	}
	sort.SliceStable(pods, func(i, j int) bool { return pods[j].CreationTimestamp.Before(&pods[i].CreationTimestamp) })
	return cr, ns, pods, nil
}

// Logs returns the recent log lines of the addon's pods, with the run
// before the last restart for a container that has restarted. Values of
// the addon's own connection Secret are masked: a datastore echoes the
// statement that failed, and that can be one that sets a password.
func (s *Service) Logs(ctx context.Context, project, addon string, tail int64) ([]AddonLog, error) {
	if tail <= 0 {
		tail = addonLogTailDefault
	}
	tail = min(tail, AddonLogTailMax)
	cr, ns, pods, err := s.addonPods(ctx, project, addon)
	if err != nil {
		return nil, err
	}
	mask, err := s.connMasker(ctx, ns, ConnSecretName(cr.Name))
	if err != nil {
		return nil, err
	}
	out := []AddonLog{}
	for i := range pods[:min(len(pods), addonLogMaxPods)] {
		p := &pods[i]
		for _, list := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses} {
			for _, cs := range list {
				// A finished init container has nothing to explain.
				if t := cs.State.Terminated; t != nil && t.ExitCode == 0 {
					continue
				}
				if cs.RestartCount > 0 {
					out = append(out, AddonLog{Pod: p.Name, Container: cs.Name, Previous: true})
				}
				l := AddonLog{Pod: p.Name, Container: cs.Name}
				if w := cs.State.Waiting; w != nil && cs.RestartCount == 0 {
					l.Error = podreason.SummarizeContainer(p, cs.Name, w.Reason, w.Message)
				}
				out = append(out, l)
			}
		}
	}
	var wg sync.WaitGroup
	for i := range out {
		out[i].Lines = []string{}
		if out[i].Error != "" {
			continue
		}
		wg.Add(1)
		go func(l *AddonLog) {
			defer wg.Done()
			lines, lerr := s.addonLogTail(ctx, ns, l, tail)
			if lerr != nil {
				l.Error = "no log available yet"
				return
			}
			for _, line := range lines {
				l.Lines = append(l.Lines, mask.Replace(line))
			}
		}(&out[i])
	}
	wg.Wait()
	return out, nil
}

func (s *Service) addonLogTail(ctx context.Context, ns string, l *AddonLog, tail int64) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	stream, err := s.Kube.Clientset.CoreV1().Pods(ns).GetLogs(l.Pod, &corev1.PodLogOptions{
		Container: l.Container, Previous: l.Previous, TailLines: &tail,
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
		if t := sc.Text(); t != "" {
			out = append(out, t)
		}
	}
	return out, nil
}

// connMasker replaces the conn Secret's credential values. Short values
// (ports, database names) aren't credentials and would mask ordinary words.
func (s *Service) connMasker(ctx context.Context, ns, name string) (*strings.Replacer, error) {
	var vals []string
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("read conn secret: %w", err)
	}
	if err == nil {
		for k, v := range sec.Data {
			up := strings.ToUpper(k)
			if len(v) >= 8 && (strings.Contains(up, "PASS") || strings.Contains(up, "SECRET") || strings.Contains(up, "URL") || strings.Contains(up, "DSN") || strings.Contains(up, "TOKEN") || strings.Contains(up, "KEY")) {
				vals = append(vals, string(v))
			}
		}
	}
	// Longest first, so a URL is masked whole before the password in it.
	sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	pairs := make([]string, 0, len(vals)*2)
	for _, v := range vals {
		pairs = append(pairs, v, "••••••••")
	}
	return strings.NewReplacer(pairs...), nil
}

// Events returns recent kube events for the addon's pods and workload,
// newest first.
func (s *Service) Events(ctx context.Context, project, addon string) ([]AddonEvent, error) {
	cr, ns, pods, err := s.addonPods(ctx, project, addon)
	if err != nil {
		return nil, err
	}
	type target struct{ kind, name string }
	targets := []target{{"StatefulSet", cr.Name}}
	for i := range pods[:min(len(pods), addonLogMaxPods)] {
		targets = append(targets, target{"Pod", pods[i].Name})
		for _, v := range pods[i].Spec.Volumes {
			if v.PersistentVolumeClaim != nil {
				targets = append(targets, target{"PersistentVolumeClaim", v.PersistentVolumeClaim.ClaimName})
			}
		}
	}
	out := []AddonEvent{}
	for _, t := range targets {
		sel := fields.Set{"involvedObject.kind": t.kind, "involvedObject.name": t.name}.AsSelector().String()
		list, err := s.Kube.Clientset.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: sel})
		if err != nil {
			return nil, fmt.Errorf("list events: %w", err)
		}
		for i := range list.Items {
			out = append(out, addonEventOf(&list.Items[i]))
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastSeen > out[j].LastSeen })
	return out[:min(len(out), addonEventsMax)], nil
}

func addonEventOf(e *corev1.Event) AddonEvent {
	last := e.LastTimestamp.Time
	if last.IsZero() {
		last = e.EventTime.Time
	}
	first := e.FirstTimestamp.Time
	if first.IsZero() {
		first = last
	}
	count := e.Count
	if count == 0 && e.Series != nil {
		count = e.Series.Count
	}
	ev := AddonEvent{
		Type: e.Type, Reason: e.Reason, Message: e.Message,
		Object: strings.ToLower(e.InvolvedObject.Kind) + "/" + e.InvolvedObject.Name,
		Count:  max(count, 1),
	}
	if !first.IsZero() {
		ev.FirstSeen = first.UTC().Format(time.RFC3339)
	}
	if !last.IsZero() {
		ev.LastSeen = last.UTC().Format(time.RFC3339)
	}
	if e.Reason == "FailedScheduling" {
		ev.Summary = podreason.SummarizeScheduling(e.Message)
	}
	return ev
}

// Restart replaces the addon's pods: the ones that aren't ready when any
// isn't (a StatefulSet never replaces a broken pod on its own), else the
// whole workload one pod at a time. Data volumes stay. Returns the pods
// being replaced, or the workload when it rolls.
func (s *Service) Restart(ctx context.Context, project, addon string) ([]string, error) {
	cr, ns, pods, err := s.addonPods(ctx, project, addon)
	if err != nil {
		return nil, err
	}
	if cr.Spec.UseInstanceAddon != "" || (cr.Spec.External != nil && len(pods) == 0) {
		return nil, fmt.Errorf("%w: %s has no pods of its own to restart", ErrInvalid, cr.Name)
	}
	broken := []string{}
	for i := range pods {
		if pods[i].DeletionTimestamp == nil && !podReady(&pods[i]) {
			broken = append(broken, pods[i].Name)
		}
	}
	if len(broken) > 0 {
		first, err := s.neverStarted(ctx, ns, cr, pods)
		if err != nil {
			return nil, err
		}
		if first {
			if err := s.markNeverStarted(ctx, ns, project, cr.Name); err != nil {
				return nil, err
			}
		}
		for _, name := range broken {
			if derr := s.Kube.Clientset.CoreV1().Pods(ns).Delete(ctx, name, metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
				return nil, fmt.Errorf("restart pod %s: %w", name, derr)
			}
		}
		return broken, nil
	}
	_, done, err := s.beginOp(ctx, ns, cr.Name, addonop.Restart, addonop.StartTTL)
	if err != nil {
		return nil, err
	}
	defer done()
	patch := fmt.Appendf(nil, `{"spec":{"template":{"metadata":{"annotations":{"kuso.sislelabs.com/restartedAt":%q}}}}}`, time.Now().UTC().Format(time.RFC3339))
	_, err = s.Kube.Clientset.AppsV1().StatefulSets(ns).Patch(ctx, cr.Name, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: %s is healthy and its pods are managed by an operator, so it can't be restarted here", ErrInvalid, cr.Name)
	}
	if err != nil {
		return nil, fmt.Errorf("restart %s: %w", cr.Name, err)
	}
	return []string{cr.Name}, nil
}
