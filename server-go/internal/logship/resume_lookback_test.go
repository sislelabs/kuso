package logship

import (
	"context"
	"io"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// SC-8: the resume point of a pod that never logged was searched through
// its service's whole history, on every leader change. Past the lookback
// the stream starts there instead of re-storing a tail of old lines.
func TestResumeLookbackIsBounded(t *testing.T) {
	t.Parallel()
	pod := testPod("web", corev1.PodRunning, false)
	pod.CreationTimestamp = metav1.NewTime(time.Now().Add(-5 * 24 * time.Hour))
	logs := &fakeLogs{lines: map[string][]fakeLine{}}
	s, _ := newTestShipper(logs, pod)
	var asked time.Time
	s.lastStoredTs = func(_ context.Context, _, _, _ string, since time.Time) (time.Time, error) {
		asked = since
		return time.Time{}, nil
	}
	var opts *corev1.PodLogOptions
	open := s.openLogs
	s.openLogs = func(ctx context.Context, ns, name string, o *corev1.PodLogOptions) (io.ReadCloser, error) {
		opts = o
		return open(ctx, ns, name, o)
	}
	tick(t, s)
	if d := time.Since(asked); d > resumeLookback+time.Minute {
		t.Fatalf("searched %s back, want at most %s", d, resumeLookback)
	}
	if opts == nil || opts.TailLines != nil || opts.SinceTime == nil {
		t.Fatalf("opts = %+v; want a stream from the lookback, not a tail of old lines", opts)
	}
}
