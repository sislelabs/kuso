// Package podusage keeps a short in-memory CPU/memory history per
// service environment, sampled from the kubelets every SampleInterval.
//
// Every replica samples on its own, so whichever one serves the request
// has data. Persister saves five-minute buckets to Postgres and loads
// them back on boot, so a restart no longer empties the history.
package podusage

import (
	"strings"
	"sync"
	"time"
)

const (
	SampleInterval = 30 * time.Second
	Retention      = 24 * time.Hour
	// FineSpan is how far back samples are kept at SampleInterval; older
	// ones are folded into BucketInterval buckets, as Persister stores
	// them. Full resolution for a day cost 68 KiB per env.
	FineSpan = time.Hour
	// Capacity is the per-series cap of full-resolution samples.
	Capacity = int(FineSpan / SampleInterval)
)

// Key identifies one service environment. Service is the short name
// (without the "<project>-" prefix); Env is the KusoEnvironment name.
type Key struct {
	Project string
	Service string
	Env     string
}

// Sample is one tick's total across the env's replicas. 24 bytes, so a
// full series is ~68KiB.
type Sample struct {
	T        int64 // unix ms
	MemBytes int64
	CPUMilli int32
	Pods     int32
}

type series struct {
	buf  []Sample // grows to cap, then wraps at head
	head int
	last int64 // T of the newest sample
	// coarse holds BucketInterval buckets older than buf, oldest first;
	// acc is the one still filling.
	coarse []Sample
	acc    Sample
	accCPU int64
	accN   int64
}

func (s *series) add(v Sample, capacity, coarseCap int) {
	s.last = v.T
	if len(s.buf) < capacity {
		s.buf = append(s.buf, v)
		return
	}
	old := s.buf[s.head]
	s.buf[s.head] = v
	s.head = (s.head + 1) % capacity
	if coarseCap > 0 {
		s.fold(old, coarseCap)
	}
}

// fold adds a sample that left buf to its bucket: average CPU, peak memory
// and pods, as Buckets does.
func (s *series) fold(v Sample, coarseCap int) {
	step := BucketInterval.Milliseconds()
	b := v.T / step * step
	if s.accN > 0 && s.acc.T != b {
		s.coarse = append(s.coarse, s.bucket())
		if over := len(s.coarse) - coarseCap; over > 0 {
			s.coarse = append(s.coarse[:0], s.coarse[over:]...)
		}
		s.accN, s.accCPU = 0, 0
	}
	if s.accN == 0 {
		s.acc = Sample{T: b}
	}
	s.accN++
	s.accCPU += int64(v.CPUMilli)
	s.acc.MemBytes = max(s.acc.MemBytes, v.MemBytes)
	s.acc.Pods = max(s.acc.Pods, v.Pods)
}

func (s *series) bucket() Sample {
	b := s.acc
	b.CPUMilli = int32(s.accCPU / s.accN)
	return b
}

// ordered returns the samples oldest first.
func (s *series) ordered() []Sample {
	out := make([]Sample, 0, len(s.coarse)+1+len(s.buf))
	out = append(out, s.coarse...)
	if s.accN > 0 {
		out = append(out, s.bucket())
	}
	out = append(out, s.buf[s.head:]...)
	return append(out, s.buf[:s.head]...)
}

// Store is the set of ring buffers. Safe for concurrent use.
type Store struct {
	capacity  int
	coarseCap int
	retention time.Duration

	mu     sync.RWMutex
	series map[Key]*series
}

func NewStore() *Store { return newStore(Capacity, int(Retention/BucketInterval), Retention) }

// newStore: coarseCap 0 drops what leaves the full-resolution ring.
func newStore(capacity, coarseCap int, retention time.Duration) *Store {
	return &Store{capacity: capacity, coarseCap: coarseCap, retention: retention, series: map[Key]*series{}}
}

// Record appends one tick and drops series not seen within retention
// (deleted services, closed previews).
func (st *Store) Record(now time.Time, samples map[Key]Sample) {
	t := now.UnixMilli()
	cutoff := now.Add(-st.retention).UnixMilli()
	st.mu.Lock()
	defer st.mu.Unlock()
	for k, v := range samples {
		v.T = t
		s := st.series[k]
		if s == nil {
			s = &series{}
			st.series[k] = s
		}
		s.add(v, st.capacity, st.coarseCap)
	}
	for k, s := range st.series {
		if s.last < cutoff {
			delete(st.series, k)
		}
	}
}

// Point is one (possibly downsampled) history point on the wire.
type Point struct {
	T        int64   `json:"t"`
	CPUMilli float64 `json:"cpuMillicores"`
	MemBytes int64   `json:"memBytes"`
	Pods     int     `json:"pods"`
}

// History is the response body of the usage history endpoint. Since is
// the oldest sample held for the series (nil when there is none), so a
// client can tell "no data before X" from "idle".
type History struct {
	StepSeconds int     `json:"stepSeconds"`
	Samples     []Point `json:"samples"`
	Since       *int64  `json:"since"`
}

// History returns the samples from now-rng on, downsampled to at most
// maxPoints. A bucket averages CPU and takes the max memory and pod
// count: averaging memory would hide the short peaks that OOM a pod.
// Buckets are aligned to the epoch so points don't shift between polls.
func (st *Store) History(k Key, now time.Time, rng time.Duration, maxPoints int) History {
	st.mu.RLock()
	s := st.series[k]
	var raw []Sample
	if s != nil {
		raw = s.ordered()
	}
	st.mu.RUnlock()
	return Downsample(raw, SampleInterval, now, rng, maxPoints)
}

// Downsample is History over samples (oldest first) recorded every base:
// steps are whole multiples of base, so no point mixes more buckets than
// its neighbours.
func Downsample(raw []Sample, base time.Duration, now time.Time, rng time.Duration, maxPoints int) History {
	baseMs := base.Milliseconds()
	stepMs := baseMs
	if maxPoints > 0 {
		if per := rng.Milliseconds() / int64(maxPoints); per > stepMs {
			stepMs = (per + stepMs - 1) / stepMs * stepMs
		}
	}
	out := History{StepSeconds: int(stepMs / 1000), Samples: []Point{}}
	if len(raw) == 0 {
		return out
	}
	oldest := raw[0].T
	out.Since = &oldest

	from := now.Add(-rng).UnixMilli()
	raw = raw[firstAtOrAfter(raw, from):]
	if stepMs == baseMs {
		for _, v := range raw {
			out.Samples = append(out.Samples, Point{T: v.T, CPUMilli: float64(v.CPUMilli), MemBytes: v.MemBytes, Pods: int(v.Pods)})
		}
		return out
	}
	var (
		cur    Point
		cpuSum float64
		n      int
	)
	flush := func() {
		if n > 0 {
			cur.CPUMilli = cpuSum / float64(n)
			out.Samples = append(out.Samples, cur)
		}
	}
	for _, v := range raw {
		b := v.T / stepMs * stepMs
		if n == 0 || b != cur.T {
			flush()
			cur, cpuSum, n = Point{T: b}, 0, 0
		}
		cpuSum += float64(v.CPUMilli)
		n++
		cur.MemBytes = max(cur.MemBytes, v.MemBytes)
		cur.Pods = max(cur.Pods, int(v.Pods))
	}
	flush()
	return out
}

func firstAtOrAfter(s []Sample, t int64) int {
	lo, hi := 0, len(s)
	for lo < hi {
		mid := (lo + hi) / 2
		if s[mid].T < t {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// Backfill seeds series with older samples (oldest first), ahead of any
// already recorded. Samples at or after a series' first live sample are
// dropped so the ring buffer stays in time order.
func (st *Store) Backfill(samples map[Key][]Sample) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for k, old := range samples {
		s := st.series[k]
		var live []Sample
		if s != nil {
			live = s.ordered()
		}
		if len(live) > 0 {
			cut := 0
			for cut < len(old) && old[cut].T < live[0].T {
				cut++
			}
			old = old[:cut]
		}
		if len(old) == 0 {
			continue
		}
		ns := &series{}
		for _, v := range old {
			ns.add(v, st.capacity, st.coarseCap)
		}
		for _, v := range live {
			ns.add(v, st.capacity, st.coarseCap)
		}
		st.series[k] = ns
	}
}

// Window returns every series' samples in [from, to) as unix ms.
func (st *Store) Window(from, to int64) map[Key][]Sample {
	st.mu.RLock()
	defer st.mu.RUnlock()
	out := map[Key][]Sample{}
	for k, s := range st.series {
		for _, v := range s.ordered() {
			if v.T >= from && v.T < to {
				out[k] = append(out[k], v)
			}
		}
	}
	return out
}

// Rename puts from's samples taken before until under to, as the server that
// did the rename did for the stored buckets.
func (st *Store) Rename(project, from, to string, until time.Time) {
	cut := until.UnixMilli()
	moved := map[Key][]Sample{}
	st.mu.Lock()
	for k, s := range st.series {
		if k.Project != project || k.Service != from {
			continue
		}
		all := s.ordered()
		n := firstAtOrAfter(all, cut)
		if n == 0 {
			continue
		}
		env := strings.TrimPrefix(k.Env, project+"-"+from)
		moved[Key{Project: project, Service: to, Env: project + "-" + to + env}] = all[:n]
		delete(st.series, k)
		if n < len(all) {
			rest := &series{}
			for _, v := range all[n:] {
				rest.add(v, st.capacity, st.coarseCap)
			}
			st.series[k] = rest
		}
	}
	st.mu.Unlock()
	st.Backfill(moved)
}
