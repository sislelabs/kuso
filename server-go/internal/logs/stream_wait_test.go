package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kuso/server/internal/kube"
)

// stubPod serves one pod's status and log. state and log get how many log
// requests were answered before.
func stubPod(t *testing.T, state func(logs int32) corev1.ContainerState, log func(w http.ResponseWriter, logs int32)) *Service {
	t.Helper()
	var logs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") {
			log(w, logs.Load())
			logs.Add(1)
			return
		}
		pod := testPod("p-1")
		pod.APIVersion, pod.Kind = "v1", "Pod"
		pod.Status = corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: state(logs.Load())}}}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(pod)
	}))
	t.Cleanup(srv.Close)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return &Service{Kube: &kube.Client{Clientset: cs}}
}

func lines(s *recordingSink) []string {
	var out []string
	for _, f := range s.frames {
		if f.Type == "log" {
			out = append(out, f.Line)
		}
	}
	return out
}

// A tail outlives a container that takes longer than startupWait to start.
// With relist nil (a build) giving up also reported the build as completed.
func TestStreamPods_WaitsForASlowContainer(t *testing.T) {
	old := startupWait
	startupWait = 0
	defer func() { startupWait = old }()

	started := time.Now().Add(time.Second)
	s := stubPod(t, func(logs int32) corev1.ContainerState {
		if time.Now().Before(started) {
			return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}
		}
		if logs < 2 {
			return corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
		}
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
	}, func(w http.ResponseWriter, logs int32) {
		if logs == 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"container \"app\" in pod \"p-1\" is waiting to start: ContainerCreating","reason":"BadRequest","code":400}`))
			return
		}
		_, _ = w.Write([]byte("2026-12-28T10:00:00.1Z built\n"))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	sink := &recordingSink{}
	if err := s.streamPods(ctx, "kuso", []corev1.Pod{testPod("p-1")}, 10, sink, nil); err != nil {
		t.Fatal(err)
	}
	if got := lines(sink); !slices.Contains(got, "built") {
		t.Errorf("lines = %q, want the container's output", got)
	}
}

// A follow stream that drops is reopened, and nothing is sent twice.
func TestStreamPods_ReopensADroppedStream(t *testing.T) {
	t.Parallel()
	s := stubPod(t, func(logs int32) corev1.ContainerState {
		if logs < 2 {
			return corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
		}
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
	}, func(w http.ResponseWriter, logs int32) {
		body := "2026-12-28T10:00:00.1Z one\n2026-12-28T10:00:00.1Z two\n"
		if logs > 0 {
			body += "2026-12-28T10:00:00.2Z three\n"
		}
		_, _ = w.Write([]byte(body))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	sink := &recordingSink{}
	if err := s.streamPods(ctx, "kuso", []corev1.Pod{testPod("p-1")}, 10, sink, nil); err != nil {
		t.Fatal(err)
	}
	if got := lines(sink); !slices.Equal(got, []string{"one", "two", "three"}) {
		t.Errorf("lines = %q", got)
	}
}
