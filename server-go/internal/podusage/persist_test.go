package podusage

import (
	"testing"
	"time"
)

func TestBackfillKeepsOrderAndHistoryReadsIt(t *testing.T) {
	t.Parallel()
	st := newStore(100, 0, 24*time.Hour)
	k := Key{Project: "p", Service: "web", Env: "p-web-production"}
	now := time.Now()
	st.Record(now, map[Key]Sample{k: {MemBytes: 300, CPUMilli: 30, Pods: 1}})
	st.Backfill(map[Key][]Sample{k: {
		{T: now.Add(-2 * time.Hour).UnixMilli(), MemBytes: 100, CPUMilli: 10, Pods: 1},
		{T: now.Add(-time.Hour).UnixMilli(), MemBytes: 200, CPUMilli: 20, Pods: 1},
		// Not older than the live sample: dropped.
		{T: now.Add(time.Minute).UnixMilli(), MemBytes: 999, Pods: 1},
	}})
	h := st.History(k, now.Add(time.Second), 3*time.Hour, 0)
	if len(h.Samples) != 3 {
		t.Fatalf("got %d samples, want 3: %+v", len(h.Samples), h.Samples)
	}
	for i, want := range []int64{100, 200, 300} {
		if h.Samples[i].MemBytes != want {
			t.Errorf("sample %d mem = %d, want %d", i, h.Samples[i].MemBytes, want)
		}
	}
}

// SCL6-2: a day at full resolution was 68 KiB per env, over 100 MiB of heap
// on every replica at 1,500 envs. The last hour stays at full resolution;
// the rest is kept as five-minute buckets, which is what Persister stores.
func TestStore_DayOfSamplesIsSmallAndStillReadable(t *testing.T) {
	t.Parallel()
	st := NewStore()
	k := Key{Project: "p", Service: "web", Env: "p-web-production"}
	t0 := time.Unix(1_800_000_000, 0).Truncate(BucketInterval)
	n := int(Retention / SampleInterval)
	for i := range n {
		st.Record(t0.Add(time.Duration(i)*SampleInterval), map[Key]Sample{k: {CPUMilli: int32(i % 10), MemBytes: int64(i % 7), Pods: 1}})
	}
	now := t0.Add(time.Duration(n-1) * SampleInterval)
	s := st.series[k]
	if held := len(s.buf) + len(s.coarse) + 1; held > int(FineSpan/SampleInterval)+int(Retention/BucketInterval)+1 {
		t.Fatalf("holds %d samples for a day", held)
	}
	h := st.History(k, now, Retention, 0)
	if len(h.Samples) == 0 || h.Samples[0].T > now.Add(-23*time.Hour).UnixMilli() {
		t.Fatalf("the day's start is gone: since %v", h.Since)
	}
	old := h.Samples[0]
	if old.MemBytes != 6 || old.CPUMilli != 4 || old.Pods != 1 {
		t.Errorf("an old bucket = %+v, want peak memory 6 and average CPU 4", old)
	}
	if recent := st.History(k, now, 10*time.Minute, 0); recent.StepSeconds != 30 || len(recent.Samples) != 21 {
		t.Errorf("the last 10 minutes: step %d, %d samples, want full resolution", recent.StepSeconds, len(recent.Samples))
	}
}

func TestBucketsAverageCPUPeakMemory(t *testing.T) {
	t.Parallel()
	k := Key{Project: "p", Service: "web", Env: "e"}
	start := time.Unix(1_800_000_000, 0)
	rows := Buckets(map[Key][]Sample{k: {{CPUMilli: 10, MemBytes: 5, Pods: 1}, {CPUMilli: 30, MemBytes: 9, Pods: 2}}}, start)
	if len(rows) != 1 || rows[0].CPUMilli != 20 || rows[0].MemBytes != 9 || rows[0].Pods != 2 || !rows[0].Ts.Equal(start) {
		t.Fatalf("got %+v", rows)
	}
}
