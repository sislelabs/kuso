// Package logs reads recent log lines from the pods backing a service's
// environment. Read-only one-shot tail; streaming lands later behind a
// websocket route.
//
// Pod selector mirrors the helm chart's label:
// app.kubernetes.io/instance=<env-name>.
package logs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/linescan"
	"kuso/server/internal/runs"
)

// BuildLogReader is the read-side of the BuildLog archive (db.DB).
// Optional dependency: if non-nil, Stream will fall back to the
// archive when a "build:<id>" stream request finds no live pod.
// The project argument is REQUIRED and is what scopes the lookup to
// the tenant the caller was authorized against — see db.GetBuildLog.
type BuildLogReader interface {
	GetBuildLog(ctx context.Context, project, buildName string) (string, error)
	// BuildLogProject reports the owning project of an archived build,
	// or "" when unknown. Used as the tenancy oracle once the KusoBuild
	// CR has been GC'd by retention.
	BuildLogProject(ctx context.Context, buildName string) (string, error)
}

// Service handles log reads. Construct via New.
type Service struct {
	Kube       *kube.Client
	Namespace  string
	NSResolver *kube.ProjectNamespaceResolver
	// BuildLogs is the persisted-tail fallback for build:<id> streams
	// after the kaniko Job pod has been TTL'd. Nil = no fallback (the
	// stream returns the "pod not found" message as before).
	BuildLogs BuildLogReader
	// BuildHistory knows builds whose archived log may already be pruned,
	// so an expired log can be told apart from a build that never existed.
	BuildHistory          BuildHistoryReader
	BuildLogRetentionDays int
	// BuildRedactor returns the redaction the build log archive applies,
	// for a build pod's live lines. Nil = lines pass as they are.
	BuildRedactor func(ctx context.Context, ns, buildName string) func(string) string
}

// BuildHistoryReader is the build-record lookup; ok is false unless the
// build exists for that project.
type BuildHistoryReader interface {
	GetBuildImage(ctx context.Context, project, buildName string) (service, tag, phase string, ok bool, err error)
}

// New constructs a logs.Service.
func New(k *kube.Client, namespace string) *Service {
	if namespace == "" {
		namespace = "kuso"
	}
	return &Service{Kube: k, Namespace: namespace}
}

func (s *Service) nsFor(ctx context.Context, project string) string {
	if s.NSResolver == nil || project == "" {
		return s.Namespace
	}
	return s.NSResolver.NamespaceFor(ctx, project)
}

// Errors mirroring sibling packages.
var (
	ErrNotFound = errors.New("logs: env not found")
)

// Line is one decoded log line, tagged with the pod it came from.
type Line struct {
	Pod  string `json:"pod"`
	Line string `json:"line"`
	// TS is kubelet's RFC3339Nano timestamp, set on run:<name> lines so a
	// follower can page with sinceTime.
	TS string `json:"ts,omitempty"`

	// ts is kubelet's timestamp for the line, used to merge pods in time
	// order. Zero when it couldn't be parsed.
	ts time.Time
}

// TailSince returns the newest lines log lines across all pods, merged in
// time order. env="" defaults to "production". env may be either the short
// name ("production", "preview-pr-7") or the fully-qualified env CR name.
// For env=run:<name> a non-zero since returns the OLDEST lines lines at or
// after since instead of the newest ones. Other envs ignore since (the
// handler rejects it).
func (s *Service) TailSince(ctx context.Context, project, service, env string, lines int, since time.Time) ([]Line, string, error) {
	if lines <= 0 {
		lines = 200
	}
	if lines > 2000 {
		lines = 2000
	}
	if env == "" {
		env = "production"
	}
	fqn := kube.ServiceFQN(project, service)
	ns := s.nsFor(ctx, project)

	// build:<KusoBuild name> — same shape the streaming WS endpoint
	// accepts. Without this branch, the REST tail tried to look up
	// an env CR named "build:<id>" and 404'd, even though the
	// build's pods are right there + the persisted-tail fallback is
	// wired. CLI users hitting `kuso logs <p> <s> --env build:<id>`
	// without -f got "server returned 404: not found" with no
	// recourse short of switching to --follow.
	if strings.HasPrefix(env, "build:") {
		buildName := strings.TrimPrefix(env, "build:")
		// Tenancy gate — the SAME check the streaming WS path does
		// (stream.go). Without it a viewer authorized on project A
		// could pass build:<B's build> and read project B's build
		// output (clone lines, Dockerfile RUN output, build args).
		// Namespace scoping is NOT sufficient: projects without a
		// custom spec.namespace share the home namespace, which is
		// the default install shape. Fail closed to ErrNotFound so
		// we don't leak whether the build exists.
		if !s.buildBelongsToProject(ctx, ns, buildName, project) {
			return nil, env, ErrNotFound
		}
		out, err := s.tailBuildPods(ctx, ns, buildName, lines)
		if err == nil && len(out) > 0 {
			return out, env, nil
		}
		// Pods gone (helm uninstalled the build). Fall back to the
		// archived tail in postgres.
		if s.BuildLogs != nil {
			archived, err := s.BuildLogs.GetBuildLog(ctx, project, buildName)
			if err == nil && archived != "" {
				return archivedTextToLines(archived, lines), env, nil
			}
		}
		return []Line{}, env, nil
	}

	// run:<KusoRun name> — same shape as build:<...> but for one-shot
	// task pods. The run pod's label kuso.sislelabs.com/run=<name>
	// (set by the kusorun helm chart's _helpers.tpl) is the selector.
	// The pod goes away when the run ends; the poller archived its output
	// before that.
	if strings.HasPrefix(env, "run:") {
		runName := strings.TrimPrefix(env, "run:")
		// Tenancy gate — see the build: branch above. Run output
		// carries the service's full resolved env. Fail closed.
		if !s.runBelongsToProject(ctx, ns, runName, project) {
			return nil, env, ErrNotFound
		}
		out, err := s.tailRunPods(ctx, ns, runName, lines, since)
		if err == nil && len(out) > 0 {
			return out, env, nil
		}
		return s.archivedRunLines(ctx, project, runName, lines, since), env, nil
	}

	// Verify the env exists — saves the caller a confusing empty result
	// when they typo a name. The resolver also gates tenancy on the env
	// CR's spec, and resolves an env-group ("staging") of a base service
	// to the group's clone env.
	envName, err := s.resolveEnvName(ctx, ns, project, fqn, env)
	if err != nil {
		return nil, envName, err
	}

	pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{"app.kubernetes.io/instance": envName}),
	})
	if err != nil {
		return nil, envName, fmt.Errorf("list pods: %w", err)
	}
	if len(pods.Items) == 0 {
		return []Line{}, envName, nil
	}
	// Take the full count from every pod, then keep the newest N after
	// merging. Splitting N across pods returned fewer lines than asked
	// (--lines 3 on two replicas gave 2) and interleaved pods unordered.
	out := make([]Line, 0, lines)
	for i := range pods.Items {
		pod := &pods.Items[i]
		podLines, err := s.tailOnePod(ctx, ns, pod, int64(lines))
		if err != nil {
			// Skip the pod rather than failing the whole tail — partial
			// data beats no data when one container is restarting.
			continue
		}
		out = append(out, podLines...)
	}
	out = mergeByTime(out)
	if len(out) > lines {
		out = out[len(out)-lines:]
	}
	return out, envName, nil
}

// mergeByTime orders lines from several pods by timestamp. If any line
// lacks one, the per-pod order is kept as is: sorting a mix of dated and
// undated lines would scramble them.
func mergeByTime(lines []Line) []Line {
	for _, l := range lines {
		if l.ts.IsZero() {
			return lines
		}
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].ts.Before(lines[j].ts) })
	return lines
}

// splitTimestamp separates kubelet's "<RFC3339Nano> " prefix (requested
// with PodLogOptions.Timestamps) from the log line.
func splitTimestamp(raw string) (time.Time, string) {
	sp := strings.IndexByte(raw, ' ')
	if sp <= 0 {
		return time.Time{}, raw
	}
	t, err := time.Parse(time.RFC3339Nano, raw[:sp])
	if err != nil {
		return time.Time{}, raw
	}
	return t, raw[sp+1:]
}

// tailOnePod issues a single GetLogs request against the pod's primary
// container and returns the parsed lines. Container selection is left
// implicit — the kuso operator only renders one container per pod, and
// the kube API will pick the only one.
//
// When the container has restarted (it crashed and kube relaunched it),
// kubelet only serves the CURRENT container's logs by default — the logs
// from the run that actually crashed are gone. "What did it log right
// before it OOM'd?" is then unanswerable. So if the pod shows restarts we
// also pull the PREVIOUS container's tail (PodLogOptions{Previous:true})
// and prepend it behind a separator line, best-effort.
func (s *Service) tailOnePod(ctx context.Context, ns string, pod *corev1.Pod, tailLines int64) ([]Line, error) {
	out := make([]Line, 0, tailLines)

	// Previous-container logs first (chronologically older), only when the
	// pod has restarted — skip the extra apiserver round-trip otherwise.
	if podRestartTotal(pod) > 0 {
		if prev := s.tailPodStream(ctx, ns, pod, tailLines, true); len(prev) > 0 {
			out = append(out, prev...)
			out = append(out, Line{Pod: pod.Name, Line: "── pod restarted; logs below are from the current container ──", ts: prev[len(prev)-1].ts})
		}
	}

	out = append(out, s.tailPodStream(ctx, ns, pod, tailLines, false)...)
	return out, nil
}

// podRestartTotal sums RestartCount across the pod's containers. >0 means
// at least one container crashed and was relaunched, so the previous
// container's logs are worth fetching.
func podRestartTotal(p *corev1.Pod) int32 {
	var total int32
	for _, cs := range p.Status.ContainerStatuses {
		total += cs.RestartCount
	}
	return total
}

// tailPodStream streams one GetLogs request (current or previous
// container) and returns its lines. Errors are swallowed to nil so the
// previous-container probe never fails the whole request (e.g. no prior
// container exists yet) — the caller decides what to do with an empty
// result.
func (s *Service) tailPodStream(ctx context.Context, ns string, pod *corev1.Pod, tailLines int64, previous bool) []Line {
	req := s.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pod.Name, &corev1.PodLogOptions{
		TailLines:  &tailLines,
		Previous:   previous,
		Timestamps: true,
	})
	stream, err := req.Stream(ctx)
	if err != nil {
		return nil
	}
	defer stream.Close()

	out := make([]Line, 0, tailLines)
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	scanner.Split(linescan.Lines(linescan.DefaultMaxLine))
	for scanner.Scan() {
		ts, line := splitTimestamp(scanner.Text())
		if line == "" {
			continue
		}
		out = append(out, Line{Pod: pod.Name, Line: linescan.KubeletNotice(line), ts: ts})
	}
	return out
}

// tailBuildPods returns lines from every pod owned by a KusoBuild,
// honoring init containers in order (clone → env-detect → optional
// nixpacks-plan → kaniko). Mirrors the WS streamer's pod selection.
// Returns ([], nil) when no pods exist (caller falls back to the
// persisted archive).
func (s *Service) tailBuildPods(ctx context.Context, ns, buildName string, lines int) ([]Line, error) {
	pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{"app.kubernetes.io/instance": buildName}),
	})
	if err != nil {
		return nil, fmt.Errorf("list build pods: %w", err)
	}
	if len(pods.Items) == 0 {
		return nil, nil
	}
	tail := int64(lines)
	if len(pods.Items) > 1 {
		tail = int64(lines / len(pods.Items))
		if tail < 1 {
			tail = 1
		}
	}
	redact := func(l string) string { return l }
	if s.BuildRedactor != nil {
		redact = s.BuildRedactor(ctx, ns, buildName)
	}
	out := make([]Line, 0, lines)
	for i := range pods.Items {
		pod := &pods.Items[i]
		// Pull each container individually — init failures (clone
		// fatal, missing token) live on the init pod's stdout and
		// would otherwise be lost if we only read the main one.
		for _, c := range append(append([]string{}, containerNames(pod.Spec.InitContainers)...), containerNames(pod.Spec.Containers)...) {
			req := s.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pod.Name, &corev1.PodLogOptions{
				Container: c,
				TailLines: &tail,
			})
			stream, err := req.Stream(ctx)
			if err != nil {
				continue
			}
			scanner := bufio.NewScanner(stream)
			scanner.Buffer(make([]byte, 64*1024), 1024*1024)
			scanner.Split(linescan.Lines(linescan.DefaultMaxLine))
			for scanner.Scan() {
				line := scanner.Text()
				if line == "" {
					continue
				}
				out = append(out, Line{Pod: pod.Name + "/" + c, Line: redact(line)})
			}
			stream.Close()
		}
	}
	if len(out) > lines {
		out = out[len(out)-lines:]
	}
	return out, nil
}

// tailRunPods is the run-pod analog of tailBuildPods. Selects on
// kuso.sislelabs.com/run=<name> (the label the kusorun helm chart
// stamps via _helpers.tpl). One-shot Jobs only ever produce one
// pod, so the per-pod balancing the build version does for
// init-container chains isn't needed; we tail the single container
// the run-pod has.
//
// Returns ([], nil) when no pod is found — typically because the
// Job's TTL has elapsed and kube garbage-collected the pod. The
// caller's UI shows "log output no longer available" rather than a
// confusing error.
func (s *Service) tailRunPods(ctx context.Context, ns, runName string, lines int, since time.Time) ([]Line, error) {
	pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{"kuso.sislelabs.com/run": runName}),
	})
	if err != nil {
		return nil, fmt.Errorf("list run pods: %w", err)
	}
	if len(pods.Items) == 0 {
		return []Line{}, nil
	}
	tail := int64(lines)
	out := make([]Line, 0, lines)
	for i := range pods.Items {
		pod := &pods.Items[i]
		// Single container per run pod (the kusorun chart renders
		// `containers: [{name: run, …}]`), so we just GetLogs without
		// a Container override. If the user's command wrote to stderr
		// only, kubelet aggregates both streams into the same pipe.
		opts := &corev1.PodLogOptions{Timestamps: true}
		max := 0
		if since.IsZero() {
			opts.TailLines = &tail
		} else {
			// SinceTime is second-granular on the wire; scanRunLines
			// drops the earlier part of that second.
			st := metav1.NewTime(since.Truncate(time.Second))
			opts.SinceTime = &st
			max = lines
		}
		stream, err := s.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pod.Name, opts).Stream(ctx)
		if err != nil {
			continue
		}
		out = append(out, scanRunLines(stream, pod.Name, since, max)...)
		stream.Close()
	}
	if !since.IsZero() {
		out = mergeByTime(out)
		if len(out) > lines {
			out = out[:lines]
		}
		return out, nil
	}
	if len(out) > lines {
		out = out[len(out)-lines:]
	}
	return out, nil
}

// archivedRunLines is tailRunPods for a run whose pod is gone.
func (s *Service) archivedRunLines(ctx context.Context, project, runName string, lines int, since time.Time) []Line {
	if s.BuildLogs == nil {
		return []Line{}
	}
	text, err := s.BuildLogs.GetBuildLog(ctx, project, runs.ArchiveKey(runName))
	if err != nil || text == "" {
		return []Line{}
	}
	max := 0
	if !since.IsZero() {
		max = lines
	}
	out := scanRunLines(strings.NewReader(text), runName, since, max)
	if since.IsZero() && len(out) > lines {
		out = out[len(out)-lines:]
	}
	if out == nil {
		out = []Line{}
	}
	return out
}

// scanRunLines reads timestamped kubelet log lines, keeping those at or
// after since (zero = all) and stopping after max kept lines (<=0 = no cap).
func scanRunLines(r io.Reader, pod string, since time.Time, max int) []Line {
	var out []Line
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	scanner.Split(linescan.Lines(linescan.DefaultMaxLine))
	for scanner.Scan() {
		ts, line := splitTimestamp(scanner.Text())
		if line == "" {
			continue
		}
		if !since.IsZero() && !ts.IsZero() && ts.Before(since) {
			continue
		}
		l := Line{Pod: pod, Line: line, ts: ts}
		if !ts.IsZero() {
			l.TS = ts.UTC().Format(time.RFC3339Nano)
		}
		out = append(out, l)
		if max > 0 && len(out) >= max {
			break
		}
	}
	return out
}

// archivedTextToLines converts a saved build-log blob (one big string,
// container-prefix headers + line-feeds) into the same Line shape the
// pod-tail path emits. The persisted archive is best-effort — we
// don't have per-line pod attribution, so all lines carry an
// "<archive>" pod tag so users see the source.
func archivedTextToLines(text string, max int) []Line {
	lines := strings.Split(text, "\n")
	if len(lines) > max {
		lines = lines[len(lines)-max:]
	}
	out := make([]Line, 0, len(lines))
	for _, l := range lines {
		if l == "" {
			continue
		}
		out = append(out, Line{Pod: "<archive>", Line: l})
	}
	return out
}

// containerNames returns the .Name field of a container slice. Local
// helper so callers don't grow their own one-liner.
func containerNames(in []corev1.Container) []string {
	out := make([]string, len(in))
	for i := range in {
		out[i] = in[i].Name
	}
	return out
}

// BuildLogExpired reports whether a build:<name> stream failed because its
// archived log was pruned while the build itself is still in this
// project's history, and returns the notice to show instead of an error.
func (s *Service) BuildLogExpired(ctx context.Context, project, env string) (string, bool) {
	name, isBuild := strings.CutPrefix(env, "build:")
	if !isBuild || s.BuildHistory == nil {
		return "", false
	}
	if _, _, _, ok, err := s.BuildHistory.GetBuildImage(ctx, project, name); err != nil || !ok {
		return "", false
	}
	if s.BuildLogRetentionDays > 0 {
		return fmt.Sprintf("Log expired. Build logs are kept for %d days.", s.BuildLogRetentionDays), true
	}
	return "Log expired.", true
}

// MissingTarget turns a Tail ErrNotFound into a message naming what is
// actually missing: the project, the service, or the environment. Kube
// errors other than NotFound fall through to the environment message.
func (s *Service) MissingTarget(ctx context.Context, project, service, env string) string {
	if strings.HasPrefix(env, "build:") || strings.HasPrefix(env, "run:") {
		return fmt.Sprintf("%s not found in project %s", env, project)
	}
	if s.Kube != nil {
		if _, err := s.Kube.GetKusoProject(ctx, s.Namespace, project); apierrors.IsNotFound(err) {
			return fmt.Sprintf("project %s not found", project)
		}
		fqn := kube.ServiceFQN(project, service)
		if _, err := s.Kube.GetKusoService(ctx, s.nsFor(ctx, project), fqn); apierrors.IsNotFound(err) {
			return fmt.Sprintf("service %s/%s not found", project, strings.TrimPrefix(fqn, project+"-"))
		}
	}
	if env == "" {
		env = "production"
	}
	return fmt.Sprintf("environment %s not found for service %s/%s", env, project, kube.ServiceShort(project, service))
}

// resolveEnvName maps env to the env CR whose pods to read. On a miss it
// returns the conventional "<fqn>-<env>" name alongside ErrNotFound so
// error messages keep naming what was looked for.
func (s *Service) resolveEnvName(ctx context.Context, ns, project, fqn, env string) (string, error) {
	envCR, err := s.Kube.ResolveServiceEnv(ctx, ns, project, fqn, env)
	if err == nil {
		return envCR.Name, nil
	}
	guess := env
	if !strings.Contains(env, "-") {
		guess = fqn + "-" + env
	}
	if errors.Is(err, kube.ErrEnvNotFound) {
		return guess, ErrNotFound
	}
	return guess, fmt.Errorf("get env: %w", err)
}
