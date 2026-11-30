package logship

import (
	"bufio"
	"context"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/hostroute"
	"kuso/server/internal/kube"
	"kuso/server/internal/linescan"
	"kuso/server/internal/reqlog"
	"kuso/server/internal/safego"
)

// The request log (G7): Traefik's own JSON access log, read off its pods'
// stdout like any other log, reduced by internal/reqlog and stored in
// HttpRequest. Nothing here touches Traefik: it only reads a log that the
// installer (or the operator) turned on.

const (
	// requestReadMax bounds the access-log lines read from one Traefik pod
	// per window. Past it the stream is closed until the window ends: a
	// flood must not make the shipper, the apiserver and the kubelet work
	// in proportion to it.
	requestReadMax = 60_000
	requestBufMax  = 5000
	// requestResumeMax is how far back a new leader looks for the last
	// stored request of a pod.
	requestResumeMax = 10 * time.Minute
	// requestBudgetShare is the part of the log byte budget requests may
	// take; what they use comes off the app logs' part.
	requestBudgetShare = 0.10
	requestPruneChunk  = 5000
)

type reqTarget struct{ project, service, env string }

// requestLog is the request-log half of the shipper.
type requestLog struct {
	cfg reqlog.Config
	// pods lists Traefik's pods and envs every environment; seams for tests.
	pods   func(ctx context.Context) ([]corev1.Pod, error)
	envs   func(ctx context.Context) ([]kube.KusoEnvironment, error)
	insert func(ctx context.Context, rows []db.HTTPRequest) error
	latest func(ctx context.Context, pod string, since time.Time) (time.Time, error)

	mu       sync.Mutex
	index    *hostroute.Index[reqTarget]
	streams  map[string]*requestStream // pod UID
	buf      []db.HTTPRequest
	counts   map[string]int // stored this window, by project/service
	countsAt time.Time
}

type requestStream struct {
	cancel      context.CancelFunc
	active      bool
	seeded      bool
	lastTs      time.Time
	pausedUntil time.Time
}

func newRequestLog(s *Shipper) *requestLog {
	return &requestLog{
		cfg:  reqlog.LoadConfig(),
		pods: func(ctx context.Context) ([]corev1.Pod, error) { return reqlog.Pods(ctx, s.Kube) },
		envs: func(ctx context.Context) ([]kube.KusoEnvironment, error) { return s.Kube.ListKusoEnvironments(ctx, "") },
		insert: func(ctx context.Context, rows []db.HTTPRequest) error {
			return s.DB.InsertHTTPRequests(ctx, rows)
		},
		latest: func(ctx context.Context, pod string, since time.Time) (time.Time, error) {
			return s.DB.LatestHTTPRequestTs(ctx, pod, since)
		},
		streams: map[string]*requestStream{},
		counts:  map[string]int{},
	}
}

// runRequests reconciles the Traefik streams and flushes what they read,
// until ctx ends.
func (s *Shipper) runRequests(ctx context.Context) {
	flush := time.NewTicker(flushInterval)
	defer flush.Stop()
	poll := time.NewTicker(pollInterval)
	defer poll.Stop()
	s.reconcileRequestStreams(ctx)
	for {
		select {
		case <-ctx.Done():
			s.flushRequests(context.WithoutCancel(ctx))
			return
		case <-flush.C:
			s.flushRequests(ctx)
		case <-poll.C:
			s.reconcileRequestStreams(ctx)
		}
	}
}

// reconcileRequestStreams follows every running Traefik pod whose access
// log is on, and refreshes the host index requests are attributed with.
func (s *Shipper) reconcileRequestStreams(ctx context.Context) {
	q := s.requests
	if !q.cfg.Enabled {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pods, err := q.pods(lctx)
	if err != nil {
		s.Logger.Warn("logship requests: list traefik pods", "err", err)
		return
	}
	on := make(map[string]*corev1.Pod, len(pods))
	for i := range pods {
		p := &pods[i]
		if p.Status.Phase == corev1.PodRunning && reqlog.PodState(p).Enabled {
			on[string(p.UID)] = p
		}
	}
	q.mu.Lock()
	for uid, st := range q.streams {
		if _, ok := on[uid]; !ok {
			if st.cancel != nil {
				st.cancel()
			}
			delete(q.streams, uid)
		}
	}
	q.mu.Unlock()
	if len(on) == 0 {
		return
	}
	envs, err := q.envs(lctx)
	if err != nil {
		s.Logger.Warn("logship requests: list envs", "err", err)
	} else {
		idx := requestIndex(envs)
		q.mu.Lock()
		q.index = idx
		q.mu.Unlock()
	}
	if s.ingestPaused.Load() {
		return
	}
	for uid, p := range on {
		q.mu.Lock()
		st := q.streams[uid]
		if st == nil {
			st = &requestStream{}
			q.streams[uid] = st
		}
		if st.active || q.index == nil || time.Now().Before(st.pausedUntil) {
			q.mu.Unlock()
			continue
		}
		sctx, cancel := context.WithCancel(ctx)
		st.active, st.cancel = true, cancel
		q.mu.Unlock()
		pod := *p
		safego.Go(s.Logger, "logship-requests", func() { s.streamRequests(sctx, pod, st) })
	}
}

func requestIndex(envs []kube.KusoEnvironment) *hostroute.Index[reqTarget] {
	idx := hostroute.New[reqTarget]()
	for i := range envs {
		e := &envs[i]
		if e.Spec.Internal || e.Spec.Runtime == "worker" || e.Spec.Project == "" || e.Spec.Service == "" {
			continue
		}
		idx.AddEnv(e, reqTarget{project: e.Spec.Project, service: e.Spec.Service, env: e.Labels[kube.LabelEnv]})
	}
	return idx
}

func (s *Shipper) streamRequests(ctx context.Context, pod corev1.Pod, st *requestStream) {
	q := s.requests
	defer func() {
		q.mu.Lock()
		if st.cancel != nil {
			st.cancel()
		}
		st.active, st.cancel = false, nil
		q.mu.Unlock()
	}()
	q.mu.Lock()
	seeded, lastTs := st.seeded, st.lastTs
	q.mu.Unlock()
	if !seeded {
		// Resume after what an earlier leader stored, else start now:
		// replaying a busy proxy's backlog is not worth its cost.
		stored, err := q.latest(ctx, pod.Name, time.Now().Add(-requestResumeMax))
		if err != nil {
			s.Logger.Debug("logship requests: resume point", "pod", pod.Name, "err", err)
		}
		if lastTs = stored; lastTs.IsZero() {
			lastTs = time.Now().UTC()
		}
		q.mu.Lock()
		st.seeded, st.lastTs = true, lastTs
		q.mu.Unlock()
	}
	since := metav1.NewTime(lastTs)
	opts := &corev1.PodLogOptions{Container: logContainer(&pod), Follow: true, Timestamps: true, SinceTime: &since}
	if opts.Container == "" {
		opts.Container = "traefik"
	}
	stream, err := s.openLogs(ctx, pod.Namespace, pod.Name, opts)
	if err != nil {
		s.Logger.Debug("logship requests: open stream", "pod", pod.Name, "err", err)
		return
	}
	defer stream.Close()
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 0, streamBufInitial), streamBufMax)
	scanner.Split(linescan.Lines(streamMaxLine))
	windowEnd, read := time.Now().Add(rateWindow), 0
	for scanner.Scan() {
		if now := time.Now(); now.After(windowEnd) {
			windowEnd, read = now.Add(rateWindow), 0
		}
		if read++; read > requestReadMax || s.ingestPaused.Load() {
			// Skip what is written meanwhile instead of catching up.
			q.mu.Lock()
			st.pausedUntil, st.lastTs = windowEnd, windowEnd.UTC()
			q.mu.Unlock()
			s.Logger.Warn("logship requests: access log paused until the window ends", "pod", pod.Name, "linesRead", read-1)
			return
		}
		ts, line, ok := splitTimestamp(scanner.Text())
		// SinceTime has second precision; the stored ts is the kubelet's, at
		// Postgres' microsecond precision.
		if !ok || !ts.Truncate(time.Microsecond).After(lastTs) {
			continue
		}
		if r, ok := reqlog.Parse(line); ok {
			s.recordRequest(pod.Name, ts, r)
		}
		q.mu.Lock()
		st.lastTs = ts.Truncate(time.Microsecond)
		q.mu.Unlock()
	}
}

// recordRequest queues a request if it belongs to an environment and there
// is room for it.
func (s *Shipper) recordRequest(pod string, ts time.Time, r reqlog.Request) {
	q := s.requests
	q.mu.Lock()
	idx := q.index
	q.mu.Unlock()
	if idx == nil {
		return
	}
	m, ok := idx.Lookup(r.Host, r.RoutePath)
	if !ok {
		return
	}
	t := m.Target
	class := q.cfg.Classify(r)
	sampled := class == reqlog.ClassSuccess
	if sampled && q.cfg.SampleEvery > 1 && rand.IntN(q.cfg.SampleEvery) != 0 {
		return
	}
	key := t.project + "/" + t.service
	q.mu.Lock()
	if now := time.Now(); now.Sub(q.countsAt) >= rateWindow {
		q.counts, q.countsAt = map[string]int{}, now
	}
	full := q.counts[key] >= q.cfg.Room(class)
	if !full {
		q.counts[key]++
	}
	q.mu.Unlock()
	// Stored requests count against the service's log lines too, so the two
	// together stay inside one cap.
	if full || s.ingestPaused.Load() || !s.allowLine(t.project, t.service) {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.buf) >= requestBufMax {
		return
	}
	q.buf = append(q.buf, db.HTTPRequest{
		Ts: ts, Project: t.project, Service: t.service, Env: t.env, Pod: pod,
		Host: r.Host, Method: r.Method, Path: r.Path, Status: r.Status,
		DurationMs: r.Duration.Milliseconds(), Bytes: r.Bytes, Sampled: sampled,
	})
}

func (s *Shipper) flushRequests(ctx context.Context) {
	q := s.requests
	q.mu.Lock()
	batch := q.buf
	q.buf = nil
	q.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := q.insert(fctx, batch); err != nil {
		s.Logger.Warn("logship requests: flush", "requests", len(batch), "err", err)
		q.mu.Lock()
		if len(q.buf)+len(batch) <= requestBufMax {
			q.buf = append(batch, q.buf...)
		}
		q.mu.Unlock()
	}
}

// sharePrune is how many of a table's oldest rows must go for it to fit
// its share of the log budget, and how many bytes of it the rest hold.
func sharePrune(share float64, maxBytes, live int64, perRow float64) (rows, held int64) {
	if maxBytes <= 0 || perRow <= 0 {
		return 0, 0
	}
	limit := share * float64(maxBytes)
	if float64(live) <= limit {
		return 0, live
	}
	return int64(math.Ceil((float64(live) - pruneTargetShare*limit) / perRow)), int64(limit)
}

// enforceRequestBudget prunes HttpRequest to its share of the log budget
// and returns the bytes it keeps.
func (s *Shipper) enforceRequestBudget(ctx context.Context, ldb *db.LogDB, maxBytes int64) int64 {
	if maxBytes <= 0 {
		return 0
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	live, perRow, err := ldb.HTTPRequestStorage(sctx)
	cancel()
	if err != nil {
		s.Logger.Warn("logship budget: read request storage", "err", err)
		return 0
	}
	rows, held := sharePrune(requestBudgetShare, maxBytes, live, perRow)
	if rows > 0 {
		deleted, err := pruneOldestBounded(ctx, ldb.PruneOldestHTTPRequests, rows, requestPruneChunk, budgetMaxRowsTick, budgetTickTime, budgetChunkGap)
		s.Logger.Info("logship budget: pruned oldest requests", "deleted", deleted, "wanted", rows, "liveBytes", live, "err", err)
	}
	return held
}

// pruneRequests drops requests past the log retention.
func (s *Shipper) pruneRequests(ctx context.Context) {
	before := time.Now().Add(-resolveRetention())
	for ctx.Err() == nil {
		n, err := s.DB.PruneHTTPRequestsOlderThan(ctx, before, requestPruneChunk)
		if err != nil {
			s.Logger.Warn("logship prune requests", "err", err)
			return
		}
		if n < requestPruneChunk {
			return
		}
	}
}
