package projects

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kuso/server/internal/kube"
)

// The node is down, or the kubelet dropped the old container: its last
// message is on the pod, and an empty log would read as "it said nothing".
func TestCrashReportWithoutItsLog(t *testing.T) {
	status := lastExit(2, "Error", time.Now(), 4)
	status.LastTerminationState.Terminated.Message = "panic: no config\ngoroutine 1\n"
	pod := crashPod("p-web-production-1", "rs", status)
	logStatus, logBody := http.StatusBadGateway, "dial tcp: lookup node-b: no such host"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/log"):
			w.WriteHeader(logStatus)
			_, _ = w.Write([]byte(logBody))
		case strings.HasSuffix(r.URL.Path, "/pods"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(corev1.PodList{TypeMeta: metav1.TypeMeta{Kind: "PodList", APIVersion: "v1"}, Items: []corev1.Pod{pod}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := fakeService(t, seedProject("p", kube.KusoProjectSpec{}), seedService("p", "web", kube.KusoServiceSpec{}), seedEnv("p", "web", "production", "main", "p-web-production"))
	s.Kube.Clientset = cs

	rep, _, err := s.CrashReport(t.Context(), "p", "web", "production")
	if err != nil {
		t.Fatal(err)
	}
	if !rep.LogUnavailable || !slices.Equal(rep.Log, []string{"panic: no config", "goroutine 1"}) {
		t.Errorf("unreadable log: unavailable=%v log=%q", rep.LogUnavailable, rep.Log)
	}
	logStatus, logBody = http.StatusOK, ""
	if rep, _, err = s.CrashReport(t.Context(), "p", "web", "production"); err != nil {
		t.Fatal(err)
	}
	if rep.LogUnavailable || rep.Log == nil || len(rep.Log) != 0 {
		t.Errorf("empty log: unavailable=%v log=%q", rep.LogUnavailable, rep.Log)
	}
}
