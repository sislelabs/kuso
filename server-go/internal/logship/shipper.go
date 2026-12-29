// Package logship streams pod logs into the SQLite LogLine table for
// search + alerting. Watches every pod in the kuso namespace; opens
// a follow stream per pod; batches inserts every 1s or 500 lines.
//
// Retention: 7 days by default (KUSO_LOG_RETENTION_DAYS overrides),
// pruned on a slow ticker (every 30 min).
//
// Why not Loki / Vector / ClickHouse: kuso's deployment shape is one
// SQLite file on the control plane. Adding a stateful third party
// to the indie SaaS happy-path doubles the install complexity.
// SQLite FTS5 over 14d × ~1k lines/min × N pods is comfortably under
// 1GB; small clusters run at ~50MB. When the user outgrows it they
// can swap to a real log backend.
package logship

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"

	"kuso/server/internal/db"
	"kuso/server/internal/errorscan"
	"kuso/server/internal/kube"
	"kuso/server/internal/linescan"
	"kuso/server/internal/safego"
	"kuso/server/internal/serverstate"
)

const (
	// Retention is the default log-line retention window. Lowered from
	// 14d to 7d in v0.18.x: on a live cluster the LogLine table + its
	// pg_trgm GIN index reached ~2.7GB (index > data), and observed data
	// only ever spanned 7 days of active use. Halving the window halves
	// the table AND every index on it. Operators who need a longer
	// window override with KUSO_LOG_RETENTION_DAYS (see resolveRetention).
	Retention = 7 * 24 * time.Hour
	// How often we list pods to reconcile follow streams.
	pollInterval = 30 * time.Second
	// HeartbeatInterval is pollInterval, exported so main.go can register
	// the shipper in the serverstate liveness registry at the cadence its
	// main loop actually beats. Kept in lockstep with pollInterval.
	HeartbeatInterval = pollInterval
	// Flush batch buffer this often or when len ≥ flushBatchSize.
	flushInterval  = 1 * time.Second
	flushBatchSize = 500
	// What the buffer holds while the database is slow or away.
	bufMaxLines = 10 * flushBatchSize
	bufMaxBytes = 32 << 20

	// rateWindow / rateMaxLinesPerService bound how many lines a single
	// (project, service) can write to LogLine per window. A service that
	// exceeds the cap has its excess lines dropped for the rest of the
	// window with a single warn log — one runaway app can't crowd out
	// everyone else's logs or bloat the control-plane DB. 6000 lines/min
	// (~100/s sustained) is generous for any real service; genuine
	// high-volume needs a real log backend, which is the documented
	// escape hatch. Override the cap with KUSO_LOG_MAX_LINES_PER_MIN.
	rateWindow             = 1 * time.Minute
	rateMaxLinesPerService = 6000
	// rateMaxLinesTotal is the cluster-wide lines/window ceiling
	// (KUSO_LOG_MAX_LINES_PER_MIN_TOTAL). Past it only services above
	// their fair share are cut, so a quiet service's crash output still
	// lands while several chatty ones saturate the shipper. 30k/min stays
	// inside what the byte-budget pruner reclaims per hour.
	rateMaxLinesTotal = 30000

	// maxConcurrentOpens bounds stream (re)opens in flight. After a leader
	// failover every container is new to the shipper; opening them all at
	// once cost ~2 apiserver calls and 2 DB reads each in one burst.
	maxConcurrentOpens = 16

	// firstTailLines bounds the first stream of a container with no
	// resume point (new pod, or a restart with nothing stored for it).
	firstTailLines = 100
	// resumeOverlap rewinds a resume point seeded from the DB. Stored ts
	// is ingest time, and the previous leader may have died holding an
	// unflushed buffer: a few duplicate lines beat a gap.
	resumeOverlap = 2 * time.Second
	// resumeLookback bounds how far back a pod's resume point is searched.
	resumeLookback = 24 * time.Hour
	// resumeDedupeMax bounds the stored lines read to dedupe that rewind.
	resumeDedupeMax            = 2000
	defaultContainerAnnotation = "kubectl.kubernetes.io/default-container"

	// One scanner per followed container, all on the leader: at 2,000
	// pods a 64 KiB up-front buffer was ~128 MiB before a single long
	// line. Start small and grow on demand. streamMaxLine only has to
	// hold what LogLine stores (MaxLogLineChars runes of up to 4 bytes,
	// plus the kubelet timestamp), so a stream can never grow past
	// streamBufMax.
	streamBufInitial = 4 * 1024
	streamMaxLine    = 4*db.MaxLogLineChars + 64
	streamBufMax     = 2 * streamMaxLine
)

// resolveRateCap returns the per-service per-window line cap:
// KUSO_LOG_MAX_LINES_PER_MIN (must be > 0) if set, else the default.
// A value of 0 or negative, or an unparseable value, falls back to the
// default rather than disabling the cap (fail safe, not open).
func resolveRateCap() int {
	return positiveEnvInt("KUSO_LOG_MAX_LINES_PER_MIN", rateMaxLinesPerService)
}

// resolveTotalRateCap is the cluster-wide cap, with the same fail-safe
// parsing.
func resolveTotalRateCap() int {
	return positiveEnvInt("KUSO_LOG_MAX_LINES_PER_MIN_TOTAL", rateMaxLinesTotal)
}

func positiveEnvInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// resolveRetention returns the active retention window: KUSO_LOG_RETENTION_DAYS
// (clamped to 1..90) if set and parseable, else the Retention default.
// Kept out of a package var so tests and boot logging see the same value.
func resolveRetention() time.Duration {
	v := strings.TrimSpace(os.Getenv("KUSO_LOG_RETENTION_DAYS"))
	if v == "" {
		return Retention
	}
	days, err := strconv.Atoi(v)
	if err != nil || days < 1 {
		return Retention
	}
	if days > 90 {
		days = 90
	}
	return time.Duration(days) * 24 * time.Hour
}

// Shipper is the goroutine. Construct via New, call Run with a
// cancellable context.
//
// As of v0.7.17 the shipper writes to a dedicated *db.LogDB instead
// of the main *db.DB. Splitting the storage decouples the heaviest
// writer in the system (FTS5-amplified log batches every 1s) from
// the latency-sensitive control plane (auth, audit, notifications,
// node metrics) — they used to share the single SQLite write
// connection.
type Shipper struct {
	DB        *db.LogDB
	Kube      *kube.Client
	Namespace string
	Logger    *slog.Logger

	mu         sync.Mutex
	containers map[string]*containerState // ns/podUID/container
	buf        []db.LogLine
	bufMu      sync.Mutex

	// kick asks the pod loop for a reconcile before the next tick: a
	// one-shot run pod is deleted seconds after it exits, well inside
	// pollInterval, so waiting for the ticker never saw it.
	kick chan struct{}

	// Seams for tests; New wires them to the clientset and the DB.
	openLogs     func(ctx context.Context, ns, pod string, opts *corev1.PodLogOptions) (io.ReadCloser, error)
	lastStoredTs func(ctx context.Context, project, service, pod string, since time.Time) (time.Time, error)
	storedSince  func(ctx context.Context, project, service, pod string, since time.Time) ([]string, error)
	envGroup     func(ctx context.Context, ns, envCR string) string

	// flushing is a single-flight guard for the out-of-band flush that
	// append() kicks off when the buffer crosses flushBatchSize.
	//
	// Without it, EVERY append past the threshold spawned a new
	// goroutine. A burst of log lines (a crash-looping service, a
	// verbose worker) therefore spawned flushes far faster than they
	// complete: each one holds a Postgres connection for up to the 10s
	// InsertLogLines timeout, so a few hundred of them exhaust the
	// 25-connection pool (db.go:61) and starve every other query in
	// the server — API requests included. Only one out-of-band flush
	// may be in flight; the timed flusher still runs on its own
	// cadence, and a skipped burst-flush is picked up either by the
	// next append or by that ticker.
	flushing atomic.Bool

	// sideLoopsExited counts flusher/pruner/budget/rate-reset goroutines
	// that have returned. Run stops heartbeating once any has, so a
	// panicked flusher or budget loop fails liveness instead of hiding
	// behind the still-ticking pod reconcile.
	sideLoopsExited atomic.Int32
	// flushMu serialises every flush (timed, out-of-band, final). Two
	// concurrent inserts can commit out of id order, and the error
	// scanner's `id > watermark` cursor then skips the lower-id batch
	// that committed last.
	flushMu sync.Mutex
	// bufBytes is the text in buf, lost the lines trimBuf dropped since the
	// last report. Guarded by bufMu.
	bufBytes int
	lost     int64
	// OnLost, when set, is told how many lines were dropped unsaved.
	OnLost func(ctx context.Context, lines int64)
	// chunk is how many lines store writes at once. Guarded by flushMu.
	chunk int
	// insert replaces DB.InsertLogLines in tests, with insertTimeout.
	insert        func(context.Context, []db.LogLine) error
	insertTimeout time.Duration

	// rate caps per-service log ingestion so one chatty service can't
	// dominate the shared LogLine table (observed: a single worker
	// produced 42% of all lines cluster-wide). Keyed by "project/service",
	// counts lines accepted in the current window; reset every
	// rateWindow by resetRateCounters. Guarded by rateMu.
	rateMu      sync.Mutex
	rateCounts  map[string]int
	rateDropped map[string]int // lines dropped this window (for the warn log)
	rateTotal   int            // every accepted line this window, labelled or not
	// rateWindowEnd is when the counters next reset; a capped service's
	// streams stay closed until then.
	rateWindowEnd time.Time

	// envHints accumulates "missing env var" hits parsed out of pod
	// stdout. Keyed by "project/service/name" for natural dedupe
	// against a hot crash-loop. Drained by the same flusher that
	// writes log lines, so the persistence latency is bounded by
	// flushInterval.
	envHintsMu sync.Mutex
	envHints   map[string]envHint

	// Tap, when set, sees every line the DB buffer accepts (post rate
	// cap), so external drains ship exactly what LogLine stores. Must
	// not block: it runs on the per-container stream goroutine.
	Tap LineTap

	// PodKinds, when set, records each listed pod as runtime or not
	// (build, release hook, …) for the error scanner. Optional.
	PodKinds *errorscan.PodKinds

	// MaintDB runs the byte-budget prune (direct pool, no request-path
	// statement timeout). Falls back to DB when nil.
	MaintDB *db.LogDB
	// Notify receives the control-plane disk warnings. Optional.
	Notify Emitter
	// ingestPaused is set by the budget enforcer when the control-plane
	// volume is nearly full and LogLine has no free space left to reuse:
	// log lines are dropped rather than letting a full disk take auth and
	// the API down.
	ingestPaused atomic.Bool
	budget       budgetState
	// openSem bounds concurrent stream opens (maxConcurrentOpens).
	openSem chan struct{}

	// requests is the HTTP request log (requests.go).
	requests *requestLog

	// runCtx is the lifecycle context set by Run. Detached out-of-band
	// flushes (kicked from append() when the buffer exceeds the batch
	// threshold) use this so they get cancelled on shutdown — the
	// previous code passed context.Background() and those goroutines
	// kept running against a closed DB after Run returned, racing
	// the graceful flush in the Run select loop.
	runCtx context.Context
}

func New(d *db.LogDB, k *kube.Client, namespace string, logger *slog.Logger) *Shipper {
	if namespace == "" {
		namespace = "kuso"
	}
	if logger == nil {
		logger = slog.Default()
	}
	s := &Shipper{
		DB: d, Kube: k, Namespace: namespace, Logger: logger,
		containers: map[string]*containerState{},
		kick:       make(chan struct{}, 1),
		openSem:    make(chan struct{}, maxConcurrentOpens),
		// Pre-seed runCtx so append() called before Run() doesn't fall
		// back to context.Background() (which would spawn an
		// uncancellable flush goroutine). Run() overrides this with
		// the real lifecycle context; until then the bounded background
		// keeps the contract honest.
		runCtx: context.Background(),
	}
	s.requests = newRequestLog(s)
	s.openLogs = func(ctx context.Context, ns, pod string, opts *corev1.PodLogOptions) (io.ReadCloser, error) {
		return s.Kube.LogClient().CoreV1().Pods(ns).GetLogs(pod, opts).Stream(ctx)
	}
	s.lastStoredTs = func(ctx context.Context, project, service, pod string, since time.Time) (time.Time, error) {
		return s.DB.LatestPodLogTs(ctx, project, service, pod, since)
	}
	s.storedSince = func(ctx context.Context, project, service, pod string, since time.Time) ([]string, error) {
		return s.DB.PodLinesSince(ctx, project, service, pod, since, resumeDedupeMax)
	}
	s.envGroup = func(ctx context.Context, ns, envCR string) string {
		if s.Kube == nil || envCR == "" {
			return ""
		}
		if u, found, ok := s.Kube.Cache.GetCR(kube.GVREnvironments, ns, envCR); ok {
			if !found {
				return ""
			}
			return u.GetLabels()[kube.LabelEnv]
		}
		if s.Kube.Dynamic == nil {
			return ""
		}
		e, err := s.Kube.GetKusoEnvironment(ctx, ns, envCR)
		if err != nil || e == nil {
			return ""
		}
		return e.Labels[kube.LabelEnv]
	}
	return s
}

// TappedLine is a stored log line plus the metadata the LogLine row
// doesn't carry: the kubelet emit time (LogLine.Ts is ingest time) and
// the env identity. Pods carry no kuso.sislelabs.com/env label, so
// EnvName comes from app.kubernetes.io/instance (the env CR name).
type TappedLine struct {
	db.LogLine
	Emitted time.Time
	EnvName string
	EnvKind string
}

// LineTap receives lines as they are accepted for storage.
type LineTap interface {
	Tap(TappedLine)
}

// containerState is the shipping cursor for one container of one pod.
// A terminated container is streamed to EOF once and then never
// reopened; a running one resumes from lastTs instead of re-tailing.
type containerState struct {
	streaming bool
	cancel    context.CancelFunc
	// seeded: lastTs has been resolved (from a stream or the DB), so a
	// zero lastTs really means "nothing shipped yet".
	seeded  bool
	lastTs  time.Time // kubelet timestamp of the newest shipped line
	nAtLast int       // lines already shipped carrying exactly lastTs
	// doneRestart is the restart count whose terminated instance was
	// shipped to EOF; -1 when none.
	doneRestart int32
	// pausedUntil: the service hit its rate cap, so the stream was closed
	// and is not reopened before this time. Reading on only to discard
	// every line made the shipper (and the apiserver and kubelet serving
	// the stream) do work in proportion to the noisiest app.
	pausedUntil time.Time
}

// Run blocks until ctx done. After a restart or leader failover each
// container resumes from the newest line stored for its pod, or from a
// bounded tail when there is none.
func (s *Shipper) Run(ctx context.Context) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		s.Logger.Warn("logship: kube client unavailable, log shipping disabled")
		return
	}
	if s.DB == nil {
		s.Logger.Warn("logship: log DB unavailable, log shipping disabled")
		return
	}
	s.runCtx = ctx
	s.Logger.Info("logship starting", "namespace", s.Namespace, "retention", resolveRetention())

	// Periodic flusher — drain the buffer every flushInterval so
	// lines hit SQLite without us waiting for a 500-line batch from
	// a quiet service.
	safego.Go(s.Logger, "logship-flusher", s.sideLoop(func() { s.runFlusher(ctx) }))
	// Periodic pruner — drop rows past retention. 30 min ticker
	// keeps the table bounded without hammering DELETE.
	safego.Go(s.Logger, "logship-pruner", s.sideLoop(func() { s.runPruner(ctx) }))
	// Byte budget: oldest-first prune when LogLine outgrows its share of
	// the control-plane volume, and the ingest pause when the disk is
	// nearly full (budget.go).
	safego.Go(s.Logger, "logship-budget", s.sideLoop(func() { s.runBudget(ctx) }))
	// Per-service rate-cap counter reset — every rateWindow, zero the
	// counters and warn about any service that got throttled.
	safego.Go(s.Logger, "logship-rate-reset", s.sideLoop(func() { s.resetRateCounters(ctx) }))
	safego.Go(s.Logger, "logship-requests", s.sideLoop(func() { s.runRequests(ctx) }))

	// Pod watcher — list pods on a slow ticker, start follow
	// streams for new ones, drop streams for vanished pods.
	if stop, err := s.Kube.Cache.OnPodChange(s.notePod); err != nil {
		s.Logger.Warn("logship pod watch", "err", err)
	} else {
		defer stop()
	}
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	s.reconcilePods(ctx)
	for {
		select {
		case <-ctx.Done():
			s.Logger.Info("logship stopping")
			// ctx is already cancelled; flushing with it failed at once
			// and dropped the buffered lines.
			s.flush(context.WithoutCancel(ctx))
			return
		case <-s.kick:
			s.reconcilePods(ctx)
		case <-t.C:
			s.reconcilePods(ctx)
			// Heartbeat off the pod-reconcile ticker (pollInterval, ~30s).
			// Register logship at pollInterval to match.
			if s.sideLoopsAlive() {
				serverstate.LoopHeartbeat(serverstate.LoopLogship)
			}
		}
	}
}

func (s *Shipper) sideLoop(fn func()) func() {
	return func() {
		defer s.sideLoopsExited.Add(1)
		fn()
	}
}

func (s *Shipper) sideLoopsAlive() bool { return s.sideLoopsExited.Load() == 0 }

func (s *Shipper) reconcilePods(ctx context.Context) {
	nss := s.scanNamespaces(ctx)
	cached, ok := s.cachedPods(nss)
	for _, ns := range nss {
		if ok {
			s.reconcilePodList(ctx, ns, cached[ns])
			continue
		}
		s.reconcileNamespacePods(ctx, ns)
	}
}

// cachedPods serves the reconcile from the cluster-wide pod informer,
// grouped by namespace. A live LIST per project namespace every 30s was
// 200 LISTs/min at 100 projects for data already in memory. ok is false
// while the informer is cold; the caller then lists live.
func (s *Shipper) cachedPods(nss []string) (map[string][]*corev1.Pod, bool) {
	if s.Kube == nil || s.Kube.Cache == nil {
		return nil, false
	}
	req, err := labels.NewRequirement(kube.LabelProject, selection.Exists, nil)
	if err != nil {
		return nil, false
	}
	pods, ok := s.Kube.Cache.ListPodsByLabel(labels.NewSelector().Add(*req))
	if !ok {
		return nil, false
	}
	out := make(map[string][]*corev1.Pod, len(nss))
	for _, ns := range nss {
		out[ns] = nil
	}
	for _, p := range pods {
		if _, want := out[p.Namespace]; want {
			out[p.Namespace] = append(out[p.Namespace], p)
		}
	}
	return out, true
}

func (s *Shipper) scanNamespaces(ctx context.Context) []string {
	out := []string{s.Namespace}
	seen := map[string]struct{}{s.Namespace: {}}
	if s.Kube == nil || s.Kube.Dynamic == nil {
		return out
	}
	listCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Go through ListKusoProjects rather than the dynamic client
	// directly: that helper serves from the informer cache when it is
	// synced and falls back to a live LIST when it isn't. The raw
	// Dynamic call here bypassed the cache entirely and hand-decoded
	// the same objects, so this 30s loop paid a live apiserver LIST
	// forever for data already resident in memory.
	projects, err := s.Kube.ListKusoProjects(listCtx, s.Namespace)
	if err != nil {
		s.Logger.Warn("logship list projects for namespaces", "err", err)
		return out
	}
	for i := range projects {
		ns := projects[i].Spec.Namespace
		if ns == "" {
			ns = s.Namespace
		}
		if _, ok := seen[ns]; ok {
			continue
		}
		seen[ns] = struct{}{}
		out = append(out, ns)
	}
	return out
}

func (s *Shipper) reconcileNamespacePods(ctx context.Context, ns string) {
	listCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Only list kuso-owned pods (kuso.sislelabs.com/project=...).
	// Previously listed every pod in the namespace which dragged in
	// ingress controllers, cert-manager, monitoring, etc. — all of
	// whose logs we never stream — every 30s. The label-exists
	// selector keeps the response bounded to workloads we care about.
	pods, err := s.Kube.Clientset.CoreV1().Pods(ns).List(listCtx, metav1.ListOptions{
		LabelSelector: kube.LabelProject,
	})
	if err != nil {
		s.Logger.Warn("logship list pods", "namespace", ns, "err", err)
		return
	}
	list := make([]*corev1.Pod, len(pods.Items))
	for i := range pods.Items {
		list[i] = &pods.Items[i]
	}
	s.reconcilePodList(ctx, ns, list)
}

// notePod kicks a reconcile for a kuso pod with output to ship that the
// shipper has never tracked.
func (s *Shipper) notePod(p *corev1.Pod) {
	if p.Labels[kube.LabelProject] == "" {
		return
	}
	switch p.Status.Phase {
	case corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed:
	default:
		return
	}
	container := logContainer(p)
	if container == "" {
		return
	}
	s.mu.Lock()
	_, known := s.containers[p.Namespace+"/"+string(p.UID)+"/"+container]
	s.mu.Unlock()
	if known {
		return
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// reconcilePodList starts streams for ns's pods and drops state for pods
// that are gone. pods may be shared informer objects: read only.
func (s *Shipper) reconcilePodList(ctx context.Context, ns string, pods []*corev1.Pod) {
	paused := s.ingestPaused.Load()
	seen := map[string]struct{}{}
	for _, p := range pods {
		podKey := ns + "/" + string(p.UID)
		seen[podKey] = struct{}{}
		s.PodKinds.Observe(p.Name, p.Labels)
		switch p.Status.Phase {
		case corev1.PodRunning, corev1.PodSucceeded, corev1.PodFailed:
		default:
			continue
		}
		container := logContainer(p)
		if container == "" {
			continue
		}
		terminated, restarts := containerTerminated(p, container)
		key := podKey + "/" + container
		s.mu.Lock()
		st := s.containers[key]
		if st == nil {
			st = &containerState{doneRestart: -1}
			s.containers[key] = st
		}
		if paused || st.streaming || (terminated && st.doneRestart == restarts) || time.Now().Before(st.pausedUntil) {
			s.mu.Unlock()
			continue
		}
		streamCtx, cancel := context.WithCancel(ctx)
		st.streaming, st.cancel = true, cancel
		s.mu.Unlock()
		pod := *p
		safego.Go(s.Logger, "logship-stream", func() {
			s.streamContainer(streamCtx, ns, pod, container, st, terminated, restarts)
		})
	}
	s.PodKinds.Sweep()
	// Drop state (and any stream) for vanished pods.
	s.mu.Lock()
	for key, st := range s.containers {
		if !strings.HasPrefix(key, ns+"/") {
			continue
		}
		if _, ok := seen[key[:strings.LastIndex(key, "/")]]; !ok {
			if st.cancel != nil {
				st.cancel()
			}
			delete(s.containers, key)
		}
	}
	s.mu.Unlock()
}

// podEnv is the env group (stored with each line) and env CR name (log
// drains tag lines with it) of a pod: an env pod's helm release, or the env
// a release hook ran for.
func (s *Shipper) podEnv(ctx context.Context, ns string, l map[string]string) (env, envName string) {
	env = l[kube.LabelEnv]
	envName = env
	// Env pods stamped with spec.envScope carry the env-group label too.
	if l["app.kubernetes.io/name"] == "kusoenvironment" && l["app.kubernetes.io/instance"] != "" {
		envName = l["app.kubernetes.io/instance"]
	}
	if env == "" {
		envName = l["app.kubernetes.io/instance"]
		if envName == "" {
			// A production release hook has no env-group label; without
			// its env its output matched no ?env= filter.
			envName = l[kube.LabelReleaseEnv]
		}
		// Env pods don't carry the env-group label (adding it to the
		// pod template would roll every tenant pod), so read it off
		// the env CR. Without this the stored env is empty and the
		// logs/errors ?env= filters match nothing.
		if s.envGroup != nil && envName != "" {
			env = s.envGroup(ctx, ns, envName)
		}
	}
	return env, envName
}

// logContainer picks the container the API server would pick for a
// GetLogs call without a container name; "" when it would refuse.
//
// Build pods have none: a build step can print a credential, and only the
// build log's own archive masks those.
func logContainer(p *corev1.Pod) string {
	if p.Labels["app.kubernetes.io/component"] == "kusobuild" {
		return ""
	}
	if len(p.Spec.Containers) == 1 {
		return p.Spec.Containers[0].Name
	}
	return p.Annotations[defaultContainerAnnotation]
}

// containerTerminated reports whether the container's current instance
// has exited (so its log is final) and that instance's restart count.
func containerTerminated(p *corev1.Pod, container string) (bool, int32) {
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name == container {
			return cs.State.Terminated != nil, cs.RestartCount
		}
	}
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed, 0
}

func (s *Shipper) streamContainer(ctx context.Context, ns string, pod corev1.Pod, container string, st *containerState, terminated bool, restarts int32) {
	defer func() {
		s.mu.Lock()
		// Release the child context, or every self-ended stream stays
		// registered under the long-lived Run context forever.
		if st.cancel != nil {
			st.cancel()
		}
		st.streaming, st.cancel = false, nil
		s.mu.Unlock()
	}()

	// Pull project / service / env labels off the pod for metadata.
	project := pod.Labels["kuso.sislelabs.com/project"]
	service := pod.Labels["kuso.sislelabs.com/service"]
	env, envName := s.podEnv(ctx, ns, pod.Labels)
	envKind := pod.Labels["kuso.sislelabs.com/env-kind"]

	// Held through the resume-point reads and the open, then released:
	// it bounds the open burst, not the number of live streams.
	release := func() {}
	if s.openSem != nil {
		select {
		case s.openSem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		var once sync.Once
		release = func() { once.Do(func() { <-s.openSem }) }
	}
	defer release()

	s.mu.Lock()
	seeded, lastTs, nAtLast := st.seeded, st.lastTs, st.nAtLast
	s.mu.Unlock()
	// replayed counts the lines already stored inside the resume overlap;
	// the rewind re-serves them, and storing them again doubled every
	// recent line (and its error count) on each leader change.
	var replayed map[string]int
	var storedAt time.Time
	if !seeded {
		// No in-memory cursor: first sight of this container, or a
		// fresh leader. Resume after what an earlier run stored.
		// The lookback is bounded: for a pod that never logged, the query
		// reads its whole service's history since then.
		from := pod.CreationTimestamp.Time
		if floor := time.Now().Add(-resumeLookback); from.Before(floor) {
			from = floor
		}
		stored, err := s.lastStoredTs(ctx, project, service, pod.Name, from)
		if err != nil {
			// Fall back to a bounded tail rather than skip the pod.
			s.Logger.Debug("logship resume point", "pod", pod.Name, "err", err)
		} else if !stored.IsZero() {
			lastTs, nAtLast = stored.Add(-resumeOverlap), 0
			storedAt = stored
			if s.storedSince != nil {
				if lines, err := s.storedSince(ctx, project, service, pod.Name, lastTs); err == nil && len(lines) > 0 {
					replayed = make(map[string]int, len(lines))
					for _, l := range lines {
						replayed[l]++
					}
				}
			}
		}
		if err == nil && stored.IsZero() && from.After(pod.CreationTimestamp.Time) && !pod.CreationTimestamp.IsZero() {
			// Nothing stored inside the lookback. A tail would store the
			// older lines again on every leader change.
			lastTs, nAtLast = from, 0
		}
		s.mu.Lock()
		st.seeded, st.lastTs, st.nAtLast = true, lastTs, nAtLast
		s.mu.Unlock()
	}

	opts := &corev1.PodLogOptions{Container: container, Follow: true, Timestamps: true}
	if lastTs.IsZero() {
		tail := int64(firstTailLines)
		opts.TailLines = &tail
	} else {
		// SinceTime travels at second precision, so the kubelet re-serves
		// the rest of lastTs's second; the loop below drops those lines.
		since := metav1.NewTime(lastTs)
		opts.SinceTime = &since
	}
	stream, err := s.openLogs(ctx, ns, pod.Name, opts)
	release()
	if err != nil {
		s.Logger.Debug("logship stream open", "pod", pod.Name, "err", err)
		return
	}
	defer stream.Close()

	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 0, streamBufInitial), streamBufMax)
	scanner.Split(linescan.Lines(streamMaxLine))
	skippedAtLast := 0
	for scanner.Scan() {
		ts, line, ok := splitTimestamp(scanner.Text())
		emitted := ts
		if ok {
			if ts.Before(lastTs) {
				continue
			}
			if ts.Equal(lastTs) && skippedAtLast < nAtLast {
				skippedAtLast++
				continue
			}
			if ts.Equal(lastTs) {
				nAtLast++
			} else {
				lastTs, nAtLast = ts, 1
			}
			s.mu.Lock()
			st.lastTs, st.nAtLast = lastTs, nAtLast
			s.mu.Unlock()
		}
		if line == "" {
			continue
		}
		line = linescan.KubeletNotice(db.SanitizeLogLine(line))
		// Emitted no later than the newest stored ingest time and stored
		// already: a replay of the overlap, not a new line.
		if ok && replayed[line] > 0 && !ts.After(storedAt) {
			replayed[line]--
			continue
		}
		if !s.append(db.LogLine{
			Ts: time.Now().UTC(), Pod: pod.Name,
			Project: project, Service: service, Env: env,
			Line: line,
		}, emitted, envName, envKind) {
			// Over the cap: stop reading instead of draining the stream
			// to throw it away. The cursor moves to now, so the resume
			// skips what was written in between; those lines would have
			// been dropped anyway.
			s.mu.Lock()
			st.pausedUntil = s.rateWindowEndsAt()
			st.lastTs, st.nAtLast = time.Now().UTC(), 0
			s.mu.Unlock()
			return
		}
		// Pattern-match for missing-env-var crashes. Cheap regex
		// per line; on hit we record the var name + log line so the
		// UI can surface "your last crash mentioned $X — set it?"
		// next to the EnvVarsEditor. Async via the shipper's existing
		// goroutine so we don't block the log path.
		if name := matchMissingEnv(line); name != "" && project != "" && service != "" {
			s.recordEnvHint(project, service, name, line)
		}
	}
	// A terminated container's log is final: once read to EOF it is
	// never reopened. A read error other than an over-long line means
	// we may have stopped early, so the next tick resumes instead.
	if err := scanner.Err(); ctx.Err() == nil && terminated && (err == nil || errors.Is(err, bufio.ErrTooLong)) {
		s.mu.Lock()
		st.doneRestart = restarts
		s.mu.Unlock()
	}
}

// splitTimestamp splits a Timestamps:true kubelet line into its
// RFC3339Nano prefix and the message. ok is false when there is no
// parseable prefix; the whole input is then returned as the message.
func splitTimestamp(raw string) (time.Time, string, bool) {
	i := strings.IndexByte(raw, ' ')
	if i <= 0 {
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return ts, "", true
		}
		return time.Time{}, raw, false
	}
	ts, err := time.Parse(time.RFC3339Nano, raw[:i])
	if err != nil {
		return time.Time{}, raw, false
	}
	return ts, raw[i+1:], true
}

// missingEnvPatterns capture the most common framework messages for
// "this env var is unset". Each must yield the var name in capture
// group 1. Keep the list short — one bad regex burns a per-line CPU
// cost on every pod's stdout.
var missingEnvPatterns = []*regexp.Regexp{
	// Python: KeyError: 'FOO'  /  KeyError: "FOO"
	regexp.MustCompile(`KeyError: ['"]([A-Z][A-Z0-9_]+)['"]`),
	// Node: ReferenceError: FOO is not defined  (rare but real)
	regexp.MustCompile(`ReferenceError: ([A-Z][A-Z0-9_]+) is not defined`),
	// dotenv-style: Missing env var FOO / Missing env: FOO / Required env var FOO
	regexp.MustCompile(`(?:Missing|Required) env(?:\s*var)?[:\s]+([A-Z][A-Z0-9_]+)`),
	// Go: panic: missing FOO env var
	regexp.MustCompile(`(?:panic|fatal):.*missing\s+([A-Z][A-Z0-9_]+)\s+env`),
	// envconfig (Go): required key FOO missing value
	regexp.MustCompile(`required key ([A-Z][A-Z0-9_]+) missing value`),
	// generic: Environment variable FOO is not set / FOO is required but not set
	regexp.MustCompile(`(?:Environment variable\s+)?([A-Z][A-Z0-9_]+)\s+is (?:required|not set)`),
}

// matchMissingEnv tries every pattern, returns the first var name
// captured or "" when nothing matches.
func matchMissingEnv(line string) string {
	if len(line) < 8 || !mayMatchMissingEnv(line) {
		return ""
	}
	for _, re := range missingEnvPatterns {
		m := re.FindStringSubmatch(line)
		if len(m) >= 2 {
			return m[1]
		}
	}
	return ""
}

// mayMatchMissingEnv reports whether line contains a literal that
// every missingEnvPatterns match requires, so the common line skips
// all the regexes. Keep it in sync with the patterns (all
// case-sensitive):
//
//	"Error: "      KeyError: / ReferenceError:
//	" env"         (Missing|Required) env
//	"missing"      (panic|fatal):.*missing\s+X\s+env
//	               required key X missing value
//	"is required"  X\s+is required
//	"is not set"   X\s+is not set
func mayMatchMissingEnv(line string) bool {
	return strings.Contains(line, "Error: ") ||
		strings.Contains(line, " env") ||
		strings.Contains(line, "missing") ||
		strings.Contains(line, "is required") ||
		strings.Contains(line, "is not set")
}

// recordEnvHint stamps the (project, service, var-name) tuple onto an
// in-memory map. The shipper's flusher persists it to the DB along
// with the other log lines. Dedupe by (proj/svc/name) so a hot crash-
// loop that emits the same line 1000×/sec doesn't pile up rows.
func (s *Shipper) recordEnvHint(project, service, name, line string) {
	s.envHintsMu.Lock()
	defer s.envHintsMu.Unlock()
	if s.envHints == nil {
		s.envHints = map[string]envHint{}
	}
	key := project + "/" + service + "/" + name
	s.envHints[key] = envHint{
		Project:  project,
		Service:  service,
		Name:     name,
		LastLine: line,
		LastSeen: time.Now().UTC(),
	}
}

// envHint is the in-memory shape of a missing-env detection. Persisted
// by the flusher (see runFlusher) into the EnvHint table.
type envHint struct {
	Project  string
	Service  string
	Name     string
	LastLine string
	LastSeen time.Time
}

// flushEnvHints drains the in-memory map into the EnvHint table.
// Cheap upsert (UNIQUE constraint on project/service/name); a hot
// crashloop emitting the same line repeatedly produces O(1) DB writes
// per flush window per (proj, svc, name) tuple.
func (s *Shipper) flushEnvHints(ctx context.Context) {
	s.envHintsMu.Lock()
	if len(s.envHints) == 0 {
		s.envHintsMu.Unlock()
		return
	}
	hints := make([]db.EnvHint, 0, len(s.envHints))
	for _, h := range s.envHints {
		hints = append(hints, db.EnvHint{
			Project:  h.Project,
			Service:  h.Service,
			Name:     h.Name,
			LastLine: h.LastLine,
			LastSeen: h.LastSeen,
		})
	}
	s.envHints = nil
	s.envHintsMu.Unlock()
	hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.DB.UpsertEnvHints(hctx, hints); err != nil {
		s.Logger.Warn("logship env hints upsert", "n", len(hints), "err", err)
	}
}

// allowLine enforces the per-service rate cap. Returns false when the
// (project, service) has already hit the cap this window, in which case
// the caller drops the line. Lines with no service label are never
// capped (system/unlabelled pods are low-volume and we don't want to
// silently lose their crash output).
//
// Past the cluster-wide cap a service is also cut once it has used its
// fair share (total cap / services seen this window); unlabelled lines
// count toward the total and are cut only when the total is spent.
func (s *Shipper) allowLine(project, service string) bool {
	total := resolveTotalRateCap()
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if service == "" {
		if s.rateTotal >= total {
			return false
		}
		s.rateTotal++
		return true
	}
	key := project + "/" + service
	if s.rateCounts == nil {
		s.rateCounts = map[string]int{}
	}
	n := s.rateCounts[key]
	over := n >= resolveRateCap()
	if !over && s.rateTotal >= total {
		over = n >= total/max(1, len(s.rateCounts))
	}
	if over {
		if s.rateDropped == nil {
			s.rateDropped = map[string]int{}
		}
		s.rateDropped[key]++
		return false
	}
	s.rateCounts[key]++
	s.rateTotal++
	return true
}

// resetRateCounters zeroes the per-service counters every rateWindow and
// emits one warn per service that hit the cap, so operators can see which
// app is being throttled without per-line spam.
func (s *Shipper) resetRateCounters(ctx context.Context) {
	t := time.NewTicker(rateWindow)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.rateMu.Lock()
			for key, n := range s.rateDropped {
				if n > 0 {
					s.Logger.Warn("logship: log rate cap hit; its log streams were paused until the window reset",
						"service", key, "cap", resolveRateCap(), "totalCap", resolveTotalRateCap(), "window", rateWindow)
				}
			}
			s.rateCounts = map[string]int{}
			s.rateDropped = map[string]int{}
			s.rateTotal = 0
			s.rateWindowEnd = time.Now().Add(rateWindow)
			s.rateMu.Unlock()
		}
	}
}

// rateWindowEndsAt returns when the rate counters next reset.
func (s *Shipper) rateWindowEndsAt() time.Time {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.rateWindowEnd.IsZero() {
		s.rateWindowEnd = time.Now().Add(rateWindow)
	}
	return s.rateWindowEnd
}

// append queues a line for storage. It returns false when the line was
// refused because its service is over the rate cap.
func (s *Shipper) append(l db.LogLine, emitted time.Time, envName, envKind string) bool {
	if s.ingestPaused.Load() || !s.allowLine(l.Project, l.Service) {
		return false
	}
	if s.Tap != nil {
		if emitted.IsZero() {
			emitted = l.Ts
		}
		s.Tap.Tap(TappedLine{LogLine: l, Emitted: emitted, EnvName: envName, EnvKind: envKind})
	}
	s.bufMu.Lock()
	s.buf = append(s.buf, l)
	s.bufBytes += len(l.Line)
	s.trimBuf()
	shouldFlush := len(s.buf) >= flushBatchSize
	s.bufMu.Unlock()
	if shouldFlush {
		// Out-of-band flush so a single noisy pod doesn't gate the
		// rest of the system on the timed flush. runCtx is seeded in
		// New() and replaced by Run(), so it's never nil here.
		//
		// Single-flight: see the `flushing` field. Losing the CAS means
		// a flush is already draining the buffer, so this batch is
		// already covered — spawning another would only add a second
		// goroutine contending for the same connection pool.
		if s.flushing.CompareAndSwap(false, true) {
			safego.Go(s.Logger, "logship-flush", func() {
				defer s.flushing.Store(false)
				s.flush(s.runCtx)
			})
		}
	}
	return true
}

func (s *Shipper) runFlusher(ctx context.Context) {
	t := time.NewTicker(flushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.flush(ctx)
		}
	}
}

func (s *Shipper) flush(ctx context.Context) {
	s.flushMu.Lock()
	defer s.flushMu.Unlock()
	// Drain env hints first; the path is fast and lets the UI surface
	// a crash hint before the bulk log batch lands.
	s.flushEnvHints(ctx)
	s.bufMu.Lock()
	if len(s.buf) == 0 {
		s.bufMu.Unlock()
		return
	}
	batch := s.buf
	s.buf, s.bufBytes = nil, 0
	s.bufMu.Unlock()
	rest, err := s.store(ctx, batch)
	s.bufMu.Lock()
	if len(rest) > 0 {
		s.buf = append(rest, s.buf...)
		s.bufBytes = 0
		for _, l := range s.buf {
			s.bufBytes += len(l.Line)
		}
		s.trimBuf()
	}
	lost := s.lost
	s.lost = 0
	s.bufMu.Unlock()
	if err != nil {
		s.Logger.Warn("logship flush", "unsaved", len(rest), "err", err)
	}
	if lost > 0 {
		s.Logger.Error("logship: log lines lost, the database didn't take them in time", "lines", lost)
		if s.OnLost != nil {
			s.OnLost(ctx, lost)
		}
	}
}

// trimBuf drops the oldest lines past the buffer's limits. Called with bufMu
// held on every change, so a slow store can't let the buffer grow meanwhile.
func (s *Shipper) trimBuf() {
	n := 0
	for n < len(s.buf) && (len(s.buf)-n > bufMaxLines || s.bufBytes > bufMaxBytes) {
		s.bufBytes -= len(s.buf[n].Line)
		n++
	}
	s.buf = s.buf[n:]
	s.lost += int64(n)
}

// errStoreSlow: lines were written, but not all within a flush's time.
var errStoreSlow = errors.New("the database is slow to store log lines")

// store writes lines in order, a chunk at a time, and returns what it could
// not write. Long lines of random text cost the search index thousands of
// entries each, so a chunk that runs out of time is retried at half the size
// instead of whole, which would time out for ever. The size recovers with
// every chunk that is quick. Runs under flushMu.
func (s *Shipper) store(ctx context.Context, lines []db.LogLine) ([]db.LogLine, error) {
	insert, timeout := s.insert, s.insertTimeout
	if insert == nil {
		insert, timeout = s.DB.InsertLogLines, 10*time.Second
	}
	if s.chunk == 0 {
		s.chunk = flushBatchSize
	}
	giveUp := time.Now().Add(3 * timeout)
	for len(lines) > 0 {
		start := time.Now()
		if start.After(giveUp) {
			return lines, errStoreSlow
		}
		n := min(s.chunk, len(lines))
		chunkCtx, cancel := context.WithTimeout(ctx, timeout)
		err := insert(chunkCtx, lines[:n])
		timedOut := chunkCtx.Err() != nil && ctx.Err() == nil
		cancel()
		if err != nil {
			if timedOut && n > 1 {
				s.chunk = n / 2
				continue
			}
			return lines, err
		}
		lines = lines[n:]
		if time.Since(start) < timeout/4 {
			s.chunk = min(s.chunk*2, flushBatchSize)
		}
	}
	return nil, nil
}

func (s *Shipper) runPruner(ctx context.Context) {
	// Run once shortly after start so a freshly-restarted server
	// trims any backlog accumulated while it was off.
	pruneAfter := time.NewTimer(2 * time.Minute)
	defer pruneAfter.Stop()
	t := time.NewTicker(30 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-pruneAfter.C:
			s.prune(ctx)
		case <-t.C:
			s.prune(ctx)
		}
	}
}

func (s *Shipper) prune(ctx context.Context) {
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	n, err := s.DB.PruneLogsOlderThan(pctx, time.Now().Add(-resolveRetention()))
	if err != nil {
		s.Logger.Warn("logship prune", "err", err)
		return
	}
	if n > 0 {
		s.Logger.Debug("logship pruned", "rows", n)
	}
	s.pruneRequests(pctx)
}
