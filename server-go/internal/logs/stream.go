// Package logs streaming: WebSocket-driven follow tail across all pods
// in an environment. Each pod gets a goroutine that reads from the kube
// log stream line-by-line and forwards JSON frames to the multiplexer
// channel. The handler reads from that channel and writes WS frames
// until the client disconnects or the context expires.
//
// The frame envelope mirrors what the frontend expects:
//
//	{ "type": "log",   "pod": "...", "stream": "stdout", "line": "...", "ts": "RFC3339" }
//	{ "type": "phase", "value": "BUILDING" }   // future
//	{ "type": "ping" }                          // server heartbeat
//	{ "type": "error", "message": "..." }
//
// Auth is handled by the caller — by the time Stream is invoked, the
// upgrade has succeeded and the user has a valid bearer (or
// kuso.JWT_TOKEN cookie). See handlers/logs_ws.go.
package logs

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kuso/server/internal/kube"
	"kuso/server/internal/linescan"
)

// Caps. maxTailLinesPerPod bounds the historical tail kube returns
// for any one pod; maxAggregateTailFrames bounds the total backlog
// across every pod in a single stream session before we drop with
// a warning. Tuned for a 768 MiB pod and a 50-pod env: 50 × 1000 ×
// ~4 KB ≈ 200 MB worst-case, which fits even with the sink stalled.
const (
	maxTailLinesPerPod     = 1000
	maxAggregateTailFrames = 25000
)

// Frame is the JSON-serialised envelope written to the WS connection.
type Frame struct {
	Type    string `json:"type"`
	Pod     string `json:"pod,omitempty"`
	Stream  string `json:"stream,omitempty"`
	Line    string `json:"line,omitempty"`
	Ts      string `json:"ts,omitempty"`
	Value   string `json:"value,omitempty"`
	Message string `json:"message,omitempty"`

	// backlog marks a line from the historical tail requested at stream
	// open (or a newly attached pod's tail), as opposed to a live line.
	// Only backlog counts toward maxAggregateTailFrames.
	backlog bool
}

type redactingSink struct {
	Sink
	redact func(string) string
}

func (r redactingSink) Write(f Frame) error {
	f.Line = r.redact(f.Line)
	return r.Sink.Write(f)
}

// Sink is the writer side of a streaming session. The handler implements
// it (writes frames to a WS connection); tests can supply a buffered
// channel.
type Sink interface {
	Write(f Frame) error
}

// Stream tails logs from every pod in the env, sending frames to sink
// until ctx is canceled or all pods finish. Returns the resolved env CR
// name (so handlers can echo it back) and an error if the env or pods
// aren't reachable.
//
// follow=true uses kube's Follow streaming; tailLines pre-loads the
// last N lines per pod from before the follow began (mirrors `kubectl
// logs -f --tail`).
//
// Caps:
//   - per-pod: 1000 lines (was 5000). 5000 × 50 pods × ~4 KB/line was
//     ~1 GB buffered before the first frame shipped — enough to OOM
//     a 768 MiB pod with one greedy client.
//   - aggregate: streamPods caps the historical backlog at
//     maxAggregateTailFrames across all pods combined so 100 pods × 1000
//     doesn't blow memory either; backlog past the cap drops with a
//     one-shot warning frame. Live lines are not capped.
func (s *Service) Stream(ctx context.Context, project, service, env string, tailLines int, sink Sink) (string, error) {
	if tailLines <= 0 {
		tailLines = 100
	}
	if tailLines > maxTailLinesPerPod {
		tailLines = maxTailLinesPerPod
	}
	if env == "" {
		env = "production"
	}
	fqn := kube.ServiceFQN(project, service)
	ns := s.nsFor(ctx, project)

	// Build-pod stream: env="build:<KusoBuild name>". The chart names
	// the Job + pods after the release (== the build CR name), so we
	// look up pods labelled with that instance name. We deliberately
	// don't try to resolve the env CR — there isn't one, this is the
	// kaniko Job pod that ran the build.
	if strings.HasPrefix(env, "build:") {
		buildName := strings.TrimPrefix(env, "build:")
		// Tenancy check — the build CR's spec is authoritative, exactly
		// like the env path below does with envCR.Spec.Project.
		//
		// SECURITY: buildName is caller-supplied and enumerable (it's
		// the predictable "<project>-<service>-<ref>" from
		// builds.BuildName). Without this check, a caller authorized on
		// project A could pass a build belonging to project B and read
		// its pod logs / archived tail — build output carries env vars
		// and build args. Namespace scoping is NOT sufficient on its
		// own: projects without a custom spec.namespace all resolve to
		// the shared home namespace (kube.ProjectNamespaceResolver),
		// which is the default install shape.
		//
		// Fail closed: a build CR we can't read or whose spec doesn't
		// name this project is ErrNotFound, never a fallthrough to the
		// pod/archive lookups below.
		if !s.buildBelongsToProject(ctx, ns, buildName, project) {
			return env, ErrNotFound
		}
		// First-look: if the build is already terminal, skip the
		// live-stream path entirely and ship the archived snapshot.
		// This avoids the "tail a Completed pod and close the WS
		// the moment it returns EOF" UX that surfaced as "connection
		// lost" in the deployments tab — kaniko's main container
		// exits on success, kubectl-logs follow returns immediately,
		// and the WS closes before the user sees the result.
		alreadyTerminal := false
		if s.Kube != nil && s.Kube.Clientset != nil {
			// Informer first — this is a plain "did the Job finish"
			// probe on every log-stream open. A miss falls through to
			// the live Get below via jb == nil.
			var jb *batchv1.Job
			if s.Kube.Cache != nil {
				if cached, ok := s.Kube.Cache.GetJob(ns, buildName); ok {
					jb = cached
				}
			}
			if jb == nil {
				jb, _ = s.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, buildName, metav1.GetOptions{})
			}
			if jb != nil {
				if jb.Status.Succeeded > 0 || jb.Status.Failed > 0 {
					alreadyTerminal = true
				}
			}
		}
		if alreadyTerminal && s.BuildLogs != nil {
			if archived, err := s.BuildLogs.GetBuildLog(ctx, project, buildName); err == nil && archived != "" {
				for _, line := range strings.Split(archived, "\n") {
					if line == "" {
						continue
					}
					if err := sink.Write(Frame{Type: "log", Pod: buildName, Line: line}); err != nil {
						return env, nil
					}
				}
				_ = sink.Write(Frame{Type: "phase", Value: "completed"})
				return env, nil
			}
		}
		// The archive paths above are redacted when the archive is written.
		if s.BuildRedactor != nil {
			sink = redactingSink{Sink: sink, redact: s.BuildRedactor(ctx, ns, buildName)}
		}
		pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
			LabelSelector: "app.kubernetes.io/instance=" + buildName,
		})
		if err != nil {
			return env, fmt.Errorf("list build pods: %w", err)
		}
		if len(pods.Items) == 0 {
			// Job pod's been GC'd by its TTL. Fall back to the archive
			// snapshot the build poller took at terminal-phase
			// transition (last 200 lines × init+main containers).
			if s.BuildLogs != nil {
				if archived, err := s.BuildLogs.GetBuildLog(ctx, project, buildName); err == nil && archived != "" {
					_ = sink.Write(Frame{Type: "log", Pod: buildName, Line: "── archived logs (pod GC'd) ──"})
					for _, line := range strings.Split(archived, "\n") {
						if line == "" {
							continue
						}
						if err := sink.Write(Frame{Type: "log", Pod: buildName, Line: line}); err != nil {
							return env, nil
						}
					}
					_ = sink.Write(Frame{Type: "phase", Value: "completed"})
					return env, nil
				}
			}
			// Distinguish "controller hasn't created the Job yet" from
			// "Job ran and was GC'd". The KusoBuild CR exists either
			// way, but a brand-new build with no Job means
			// buildcontroller's informer notification is still in
			// flight — usually a few hundred ms, occasionally a
			// second or two on a busy cluster. Poll briefly so the
			// deployments tab transitions cleanly into live tail
			// instead of flashing "build pod not found" on every
			// redeploy.
			waitDeadline := time.Now().Add(20 * time.Second)
			for time.Now().Before(waitDeadline) {
				select {
				case <-ctx.Done():
					return env, nil
				case <-time.After(2 * time.Second):
				}
				pods2, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
					LabelSelector: "app.kubernetes.io/instance=" + buildName,
				})
				if err == nil && len(pods2.Items) > 0 {
					_ = sink.Write(Frame{Type: "phase", Value: "starting"})
					err = s.streamPods(ctx, ns, pods2.Items, tailLines, sink, nil)
					writeCompleted(ctx, sink)
					return env, err
				}
			}
			_ = sink.Write(Frame{Type: "log", Pod: buildName, Line: "build pod hasn't started yet — controller is still creating the Job. Try again in a few seconds."})
			_ = sink.Write(Frame{Type: "phase", Value: "completed"})
			return env, nil
		}
		// Pod still alive. streamPods follows it; on EOF (pod
		// completes mid-stream), send a phase=completed frame so the
		// client closes the WS cleanly instead of showing
		// "connection lost".
		err = s.streamPods(ctx, ns, pods.Items, tailLines, sink, nil)
		writeCompleted(ctx, sink)
		return env, err
	}

	// Run-pod stream: env="run:<KusoRun name>". The kusorun helm chart
	// stamps kuso.sislelabs.com/run=<release-name> on the pod template;
	// we select on that. One-shot Jobs only ever produce one pod, so
	// the per-pod fan-out streamPods uses for env-replica counts works
	// equally well here (with N=1). With no pod left the archived output
	// is sent, then phase=completed so the client closes cleanly.
	if strings.HasPrefix(env, "run:") {
		runName := strings.TrimPrefix(env, "run:")
		// Tenancy gate — same rationale as the build: branch above.
		// Run output carries the service's full resolved env, so a
		// cross-project read is at least as damaging. Fail closed.
		if !s.runBelongsToProject(ctx, ns, runName, project) {
			return env, ErrNotFound
		}
		pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
			LabelSelector: "kuso.sislelabs.com/run=" + runName,
		})
		if err != nil {
			return env, fmt.Errorf("list run pods: %w", err)
		}
		if len(pods.Items) == 0 {
			archived := s.archivedRunLines(ctx, project, runName, 2000, time.Time{})
			for _, l := range archived {
				if err := sink.Write(Frame{Type: "log", Pod: runName, Line: l.Line, Ts: l.TS}); err != nil {
					return env, nil
				}
			}
			if len(archived) > 0 {
				_ = sink.Write(Frame{Type: "phase", Value: "completed"})
				return env, nil
			}
			_ = sink.Write(Frame{Type: "log", Pod: runName, Line: "── no output: the run hasn't started yet, or its output has expired ──"})
			_ = sink.Write(Frame{Type: "phase", Value: "completed"})
			return env, nil
		}
		err = s.streamPods(ctx, ns, pods.Items, tailLines, sink, nil)
		writeCompleted(ctx, sink)
		return env, err
	}

	// Tenancy is gated inside the resolver on the env CR's spec.
	envName, err := s.resolveEnvName(ctx, ns, project, fqn, env)
	if err != nil {
		return envName, err
	}

	pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/instance=" + envName,
	})
	if err != nil {
		return envName, fmt.Errorf("list pods: %w", err)
	}
	// Env tails outlive any one pod: with no pods yet, or after a
	// redeploy replaces them, re-listing attaches the new pods so the
	// socket doesn't sit open and silent.
	relist := func(ctx context.Context) ([]corev1.Pod, error) {
		return s.listEnvPods(ctx, ns, envName)
	}
	return envName, s.streamPods(ctx, ns, pods.Items, tailLines, sink, relist)
}

// writeCompleted ends a followed build or run. streamPods also returns when
// ctx is cancelled (the server is stopping), and that is not the end of the
// build: the client has to reconnect.
func writeCompleted(ctx context.Context, sink Sink) {
	if ctx.Err() == nil {
		_ = sink.Write(Frame{Type: "phase", Value: "completed"})
	}
}

// listEnvPods lists an env's pods, from the pod informer when it's synced.
func (s *Service) listEnvPods(ctx context.Context, ns, envName string) ([]corev1.Pod, error) {
	sel := labels.SelectorFromSet(labels.Set{"app.kubernetes.io/instance": envName})
	if s.Kube.Cache != nil {
		if cached, ok := s.Kube.Cache.ListPodsByLabel(sel); ok {
			out := make([]corev1.Pod, 0, len(cached))
			for _, p := range cached {
				if p.Namespace == ns {
					out = append(out, *p)
				}
			}
			return out, nil
		}
	}
	list, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}

// streamPodsRelistInterval is how often an env tail re-lists pods to
// attach ones created after the stream opened. A var so tests can shorten it.
var streamPodsRelistInterval = 3 * time.Second

// streamPods spawns one goroutine per pod and fans their frames into sink.
// With relist nil (build and run pods) it returns once every pod stream
// has ended, so the caller can send phase=completed. With relist set (env
// tails) it runs until ctx ends, attaching pods that appear later.
func (s *Service) streamPods(ctx context.Context, ns string, pods []corev1.Pod, tailLines int, sink Sink, relist func(context.Context) ([]corev1.Pod, error)) error {
	var wg sync.WaitGroup
	frames := make(chan Frame, 64)

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Aggregate cap on backlog lines, counted at sink-write time so a
	// misbehaving pod can't burn the whole budget by itself. Live lines
	// aren't capped: a long-lived tail legitimately streams far more.
	var backlogEmitted int

	// One tail per pod at a time, keyed by UID. A container restart ends the
	// tail but keeps the UID, so the new run is attached after the last line sent.
	type podTail struct {
		active bool
		// run is the primary container's restart count when the tail opened.
		run int32
		containerTail
	}
	type endedTail struct {
		pod string
		containerTail
	}
	tails := map[string]*podTail{}
	ended := make(chan endedTail)
	podKey := func(p corev1.Pod) string { return p.Namespace + "/" + p.Name + "/" + string(p.UID) }
	primaryRestarts := func(p corev1.Pod) int32 {
		if len(p.Spec.Containers) > 0 {
			if cs := containerStatus(&p, p.Spec.Containers[0].Name); cs != nil {
				return cs.RestartCount
			}
		}
		return 0
	}
	open := func(pod corev1.Pod, tail func(containerTail) containerTail) {
		key := podKey(pod)
		t := tails[key]
		if t == nil {
			t = &podTail{}
			tails[key] = t
		}
		t.active, t.run = true, primaryRestarts(pod)
		from := t.containerTail
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case ended <- endedTail{pod: key, containerTail: tail(from)}:
			case <-streamCtx.Done():
			}
		}()
	}
	start := func(pod corev1.Pod, lines int) {
		open(pod, func(containerTail) containerTail {
			return s.streamOnePod(streamCtx, ns, pod, lines, frames)
		})
	}
	// reattach follows only the primary container: init containers and
	// the phase watcher were already handled by the first attach.
	reattach := func(pod corev1.Pod) {
		open(pod, func(from containerTail) containerTail {
			return s.followContainer(streamCtx, ns, pod.Name, pod.Spec.Containers[0].Name, maxTailLinesPerPod, from, frames)
		})
	}
	for i := range pods {
		start(pods[i], tailLines)
	}

	// The heartbeat runs in this loop, not in the WaitGroup: counting it
	// there meant wg never drained, so build/run streams never returned
	// and never sent phase=completed.
	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()

	var done chan struct{}
	var relistC <-chan time.Time
	if relist == nil {
		done = make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
	} else {
		t := time.NewTicker(streamPodsRelistInterval)
		defer t.Stop()
		relistC = t.C
	}

	write := func(f Frame) error {
		if f.Type == "log" && f.backlog {
			if backlogEmitted >= maxAggregateTailFrames {
				if backlogEmitted == maxAggregateTailFrames {
					backlogEmitted++
					return sink.Write(Frame{
						Type:    "error",
						Message: fmt.Sprintf("log backlog cap reached (%d lines); reduce tail or filter pods", maxAggregateTailFrames),
					})
				}
				return nil
			}
			backlogEmitted++
		}
		return sink.Write(f)
	}

	for {
		select {
		case f := <-frames:
			if err := write(f); err != nil {
				cancel()
				return err
			}
		case <-heartbeat.C:
			if err := sink.Write(Frame{Type: "ping"}); err != nil {
				cancel()
				return err
			}
		case e := <-ended:
			t := tails[e.pod]
			t.active, t.containerTail = false, e.containerTail
		case <-relistC:
			current, err := relist(streamCtx)
			if err != nil {
				continue
			}
			for i := range current {
				p := current[i]
				t := tails[podKey(p)]
				if p.DeletionTimestamp != nil || (t != nil && t.active) {
					continue
				}
				if t != nil {
					if primaryRestarts(p) != t.run {
						reattach(p)
					}
					continue
				}
				// Everything a pod logged since it appeared is new to
				// this viewer, so take its full tail, not the opener's.
				start(p, maxTailLinesPerPod)
			}
		case <-done:
			// Drain frames buffered before the last pod stream ended.
			for {
				select {
				case f := <-frames:
					if err := write(f); err != nil {
						return err
					}
				default:
					return nil
				}
			}
		case <-ctx.Done():
			cancel()
			return nil
		}
	}
}

// streamOnePod opens kube's follow stream and pumps lines onto frames.
// For build pods (label app.kubernetes.io/instance=<KusoBuild name>)
// it streams init containers FIRST (clone), then the main kaniko
// container, so the deployments tab shows the full lifecycle. Without
// this, a stuck clone container looked like "waiting for logs…"
// forever because we never streamed the init containers' output.
//
// Pod-phase transitions are emitted as separate frames so the UI can
// render "PodInitializing", "Running", "Succeeded" above the log
// pane while logs are still flowing.
func (s *Service) streamOnePod(ctx context.Context, ns string, pod corev1.Pod, tailLines int, frames chan<- Frame) containerTail {
	// Phase watcher: emits a "phase" frame on start + on each
	// transition. Independent of the log stream so users see the pod's
	// state evolve even while the kaniko container is still init'ing.
	go s.watchPodPhase(ctx, ns, pod.Name, frames)

	// Stream init containers serially (clone first), then the main
	// container. Init container logs are bounded and short — we read
	// them to completion before falling through to the main one.
	for _, c := range pod.Spec.InitContainers {
		s.streamOneContainer(ctx, ns, pod.Name, c.Name, true, tailLines, containerTail{}, frames)
	}
	if len(pod.Spec.Containers) == 0 {
		return containerTail{}
	}
	primary := pod.Spec.Containers[0].Name
	return s.followContainer(ctx, ns, pod.Name, primary, tailLines, containerTail{}, frames)
}

// containerTail is where a tail of a container ended.
type containerTail struct {
	// last is the time of the last line sent; a reopened tail skips up to it.
	last time.Time
	// failure is the last open error shown, so a retry doesn't repeat it.
	failure string
}

// startupWait is how long a tail retries quietly before it says that its
// container hasn't started. A var so tests can shorten it.
var startupWait = 60 * time.Second

// livePod reads the pod, from the informer when it can. gone means it was
// deleted; a nil pod otherwise means it couldn't be read now.
func (s *Service) livePod(ctx context.Context, ns, name string) (pod *corev1.Pod, gone bool) {
	if s.Kube.Cache != nil {
		if cached, ok := s.Kube.Cache.GetPod(ns, name); ok {
			return cached, false
		}
	}
	live, err := s.Kube.Clientset.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, apierrors.IsNotFound(err)
	}
	return live, false
}

func containerStatus(p *corev1.Pod, name string) *corev1.ContainerStatus {
	for _, all := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses} {
		for i := range all {
			if all[i].Name == name {
				return &all[i]
			}
		}
	}
	return nil
}

// podPoll is how often a tail looks at its pod while there is nothing to read.
const podPoll = 2 * time.Second

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// awaitContainer blocks until the container has output to read. False when it
// never will: the pod is gone or ended without it, or ctx is over.
func (s *Service) awaitContainer(ctx context.Context, ns, podName, container string) bool {
	for {
		pod, gone := s.livePod(ctx, ns, podName)
		if gone {
			return false
		}
		if pod != nil {
			if cs := containerStatus(pod, container); cs != nil &&
				(cs.State.Running != nil || cs.State.Terminated != nil || cs.LastTerminationState.Terminated != nil) {
				return true
			}
			if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
				return false
			}
		}
		if !sleepCtx(ctx, podPoll) {
			return false
		}
	}
}

// followContainer tails a container until it stops. The follow stream alone
// doesn't say so: it also ends when the kubelet or the connection drops it.
func (s *Service) followContainer(ctx context.Context, ns, podName, container string, tailLines int, from containerTail, frames chan<- Frame) containerTail {
	for {
		from = s.streamOneContainer(ctx, ns, podName, container, false, tailLines, from, frames)
		pod, gone := s.livePod(ctx, ns, podName)
		if gone {
			return from
		}
		if pod != nil {
			if cs := containerStatus(pod, container); cs == nil || cs.State.Running == nil {
				return from
			}
		}
		if !sleepCtx(ctx, podPoll) {
			return from
		}
		tailLines = maxTailLinesPerPod
	}
}

// streamOneContainer opens a kube log follow stream for a single
// container in a pod. Init containers run to completion so we don't
// pass Follow=true; the main container we follow until ctx cancels
// or kaniko exits.
func (s *Service) streamOneContainer(ctx context.Context, ns, podName, container string, isInit bool, tailLines int, from containerTail, frames chan<- Frame) containerTail {
	tail := int64(tailLines)
	opts := &corev1.PodLogOptions{
		Container: container,
		Follow:    !isInit,
		TailLines: &tail,
		// Kubelet's own timestamps: the backlog replayed on (re)connect
		// keeps the time each line was written, not when we read it.
		Timestamps: true,
	}
	if !from.last.IsZero() {
		// Whole seconds on the wire; the rest is skipped while reading.
		since := metav1.NewTime(from.last)
		opts.SinceTime = &since
	}
	// Retry briefly for "container is waiting" / "container not found"
	// — those are the *normal* lifecycle states for an init container
	// that hasn't started yet or a main container we're racing into.
	// Pre-fix we surfaced these as red stderr lines, which made every
	// fresh build look like it was already failing. Now we silently
	// poll for up to startupWait, then say so once and wait on the pod's
	// status instead: a big image pull can take minutes.
	var stream io.ReadCloser
	var err error
	deadline := time.Now().Add(startupWait)
	waited := false
	for {
		req := s.Kube.Clientset.CoreV1().Pods(ns).GetLogs(podName, opts)
		stream, err = req.Stream(ctx)
		if err == nil {
			break
		}
		msg := err.Error()
		transient := strings.Contains(msg, "is waiting") ||
			strings.Contains(msg, "ContainerCreating") ||
			strings.Contains(msg, "PodInitializing") ||
			strings.Contains(msg, "not found")
		if !transient || time.Now().After(deadline) {
			// Genuine error (auth, network, container truly gone)
			// OR we've waited long enough that this is no longer a
			// transient-state error. Surface it but keep the styling
			// soft — most failures here are still recoverable.
			if msg != from.failure {
				from.failure = msg
				select {
				case frames <- Frame{Type: "log", Pod: podName, Stream: "stderr", Line: "── " + container + ": " + msg + " ──"}:
				case <-ctx.Done():
					return from
				}
			}
			if !transient || waited || !s.awaitContainer(ctx, ns, podName, container) {
				return from
			}
			waited = true
			deadline = time.Now().Add(startupWait)
			continue
		}
		select {
		case <-ctx.Done():
			return from
		case <-time.After(2 * time.Second):
		}
	}
	defer stream.Close()
	from.failure = ""

	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	scanner.Split(linescan.Lines(linescan.DefaultMaxLine))
	read := 0
	sent := from.last
	for scanner.Scan() {
		read++
		at, _ := splitTimestamp(scanner.Text())
		if !at.IsZero() {
			if !at.After(sent) {
				continue
			}
			if at.After(from.last) {
				from.last = at
			}
		}
		ts, text := frameTimestamp(scanner.Text(), time.Now())
		if text == "" {
			continue
		}
		// Tag init-container lines with the container name so the UI
		// can render a subtle prefix ("clone | ..."). Main container
		// logs stay un-prefixed.
		line := linescan.KubeletNotice(text)
		if isInit {
			line = container + " | " + text
		}
		select {
		case frames <- Frame{
			Type:    "log",
			Pod:     podName,
			Line:    line,
			Stream:  "stdout",
			Ts:      ts,
			backlog: isInit || read <= tailLines,
		}:
		case <-ctx.Done():
			return from
		}
	}
	return from
}

// watchPodPhase polls the pod's status and emits "phase" frames on
// transitions. We start by emitting the current phase so the UI has
// something to show before the first log line; then re-poll every 2s
// and emit on change. Stops when the pod reaches a terminal phase
// (Succeeded/Failed) or ctx cancels.
func (s *Service) watchPodPhase(ctx context.Context, ns, podName string, frames chan<- Frame) {
	last := ""
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		// Informer first. This ticker runs for as long as a viewer keeps
		// the log panel open, so a live Get here is one apiserver call
		// per pod per viewer every 2s — the worst read amplification in
		// the service. The Pod informer is already watching cluster-wide
		// for ListPodsByLabel, so the cached read is free and always
		// within one watch-event of current, which is well inside the 2s
		// cadence this loop already accepts.
		//
		// A cache miss is NOT an error: it means the informer hasn't
		// synced yet, or the pod genuinely isn't there. Fall through to
		// the live Get and let ITS error decide whether to stop, so a
		// cold cache can't silently kill the phase stream.
		var pod *corev1.Pod
		if s.Kube != nil && s.Kube.Cache != nil {
			if cached, ok := s.Kube.Cache.GetPod(ns, podName); ok {
				pod = cached
			}
		}
		if pod == nil {
			live, err := s.Kube.Clientset.CoreV1().Pods(ns).Get(ctx, podName, metav1.GetOptions{})
			if err != nil {
				return
			}
			pod = live
		}
		phase := derivePodPhase(pod)
		if phase != last {
			select {
			case frames <- Frame{Type: "phase", Pod: podName, Value: phase}:
			case <-ctx.Done():
				return
			}
			last = phase
		}
		if pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// derivePodPhase returns a more user-friendly status string than
// pod.Status.Phase. The raw phase ("Pending") doesn't tell the user
// whether they're waiting on the scheduler, image pull, or an init
// container; we surface the most-informative containerStatus reason
// when present.
func derivePodPhase(pod *corev1.Pod) string {
	// Init-container progress: the first one that's still running or
	// waiting wins (that's what's blocking the main container).
	for _, cs := range pod.Status.InitContainerStatuses {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			return "init: " + cs.Name + " (" + cs.State.Waiting.Reason + ")"
		}
		if cs.State.Running != nil {
			return "init: " + cs.Name + " (running)"
		}
	}
	// Main containers: same waiting-reason / running-or-terminated dance.
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			return cs.State.Waiting.Reason
		}
		if cs.State.Running != nil {
			return "Running"
		}
		if cs.State.Terminated != nil {
			if cs.State.Terminated.Reason != "" {
				return cs.State.Terminated.Reason
			}
			return string(pod.Status.Phase)
		}
	}
	if string(pod.Status.Phase) != "" {
		return string(pod.Status.Phase)
	}
	return "Pending"
}

// buildBelongsToProject reports whether a caller authorized on
// `project` may read logs for `buildName`. Fail-closed by construction:
// every path that can't positively prove ownership returns false.
//
// Two sources of truth, in order:
//
//  1. The KusoBuild CR's spec.project — authoritative while the CR
//     lives. Note the CR is fetched from `ns`, the namespace resolved
//     from the CALLER's project, so a foreign build isn't even
//     reachable when projects have distinct namespaces. That is not
//     enough on its own: projects without a custom spec.namespace all
//     share the home namespace on a default install, which is exactly
//     why we compare spec.project rather than trusting the lookup.
//
//  2. The BuildLog archive row's project column, for builds whose CR
//     the retention sweep already deleted. Without this fallback,
//     scoping the check to the CR alone would break the legitimate
//     "read yesterday's failed build" flow the archive exists to serve.
//
// A build with neither a readable CR nor an archive row is denied.
func (s *Service) buildBelongsToProject(ctx context.Context, ns, buildName, project string) bool {
	if project == "" || buildName == "" {
		return false
	}
	// Dynamic (not just Kube) must be non-nil: GetKusoBuild goes through
	// the dynamic client, so a Client with only a Clientset set — the
	// shape the archive-oracle path is documented to support — would nil
	// -deref here instead of falling through to the archive below.
	if s.Kube != nil && s.Kube.Dynamic != nil {
		if b, err := s.Kube.GetKusoBuild(ctx, ns, buildName); err == nil && b != nil {
			// Spec present and mismatched → definitively someone else's.
			// Spec empty (legacy CR / decode gap) falls through to the
			// archive rather than being treated as a match.
			if b.Spec.Project != "" {
				return b.Spec.Project == project
			}
		}
	}
	if s.BuildLogs != nil {
		if owner, err := s.BuildLogs.BuildLogProject(ctx, buildName); err == nil && owner != "" {
			return owner == project
		}
	}
	return false
}

// runBelongsToProject reports whether a caller authorized on `project`
// may read logs for `runName`. Same contract and rationale as
// buildBelongsToProject above: run pods execute migrations and one-off
// tasks with the service's full resolved env, so their output is at
// least as sensitive as a build's.
//
// Fail-closed by construction — a run whose CR can't be read, or whose
// spec.project doesn't name this project, is denied. Unlike builds
// there is no archive fallback (run pods are GC'd with their Job and
// nothing persists their logs), so the CR is the only source of truth.
func (s *Service) runBelongsToProject(ctx context.Context, ns, runName, project string) bool {
	// Dynamic must be non-nil — GetKusoRun goes through the dynamic
	// client. No archive fallback exists for runs, so an unusable client
	// means ownership is unprovable, which denies.
	if project == "" || runName == "" || s.Kube == nil || s.Kube.Dynamic == nil {
		return false
	}
	r, err := s.Kube.GetKusoRun(ctx, ns, runName)
	if err != nil || r == nil {
		return false
	}
	return r.Spec.Project == project
}

// frameTimestamp splits kubelet's RFC3339Nano prefix off a raw log line.
// A line without one (older kubelets, fake clients) is stamped `now`.
func frameTimestamp(raw string, now time.Time) (string, string) {
	t, text := splitTimestamp(raw)
	if t.IsZero() {
		return now.UTC().Format(time.RFC3339Nano), raw
	}
	return t.UTC().Format(time.RFC3339Nano), text
}
