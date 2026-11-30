package projects

import (
	"context"
	"regexp"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/podreason"
)

// listenLineRE is a startup line that names the port an app opened:
// "Starting up on port 80", "Listening on http://0.0.0.0:3000",
// "ready - started server on [::]:3000", "Tomcat started on port(s): 8080".
var listenLineRE = regexp.MustCompile(`(?i)\b(?:listen\w*|started|starting|running|serving|ready|bound|available)\b[^\n]*?(?:\bport(?:\(s\))?[\s:=]+|[\w\])]:)(\d{2,5})\b`)

// listeningPort reads the port out of an app's log lines, the last one that
// names one; 0 when none does.
func listeningPort(log string) int32 {
	var port int32
	for _, m := range listenLineRE.FindAllStringSubmatch(log, -1) {
		if n, err := strconv.ParseInt(m[1], 10, 32); err == nil && n > 0 && n < 65536 {
			port = int32(n)
		}
	}
	return port
}

const (
	listenCacheTTL = 30 * time.Second
	listenLogBytes = 32 << 10
)

type listenCacheEntry struct {
	port int32
	at   time.Time
}

var listenCache sync.Map // ns/pod -> listenCacheEntry

// podListeningPort is the port the pod's own log says it listens on. Read
// only for a pod already known not to answer, at most once per TTL.
func (s *Service) podListeningPort(ctx context.Context, ns, pod string) int32 {
	if s.Kube == nil || s.Kube.Clientset == nil || pod == "" {
		return 0
	}
	key := ns + "/" + pod
	if v, ok := listenCache.Load(key); ok {
		if e := v.(listenCacheEntry); time.Since(e.at) < listenCacheTTL {
			return e.port
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	limit := int64(listenLogBytes)
	raw, err := s.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pod, &corev1.PodLogOptions{Container: "app", LimitBytes: &limit}).DoRaw(ctx)
	var port int32
	if err == nil {
		port = listeningPort(string(raw))
	}
	now := time.Now()
	listenCache.Range(func(k, v any) bool {
		if now.Sub(v.(listenCacheEntry).at) >= listenCacheTTL {
			listenCache.Delete(k)
		}
		return true
	})
	listenCache.Store(key, listenCacheEntry{port: port, at: now})
	return port
}

// portWait is the first of the pods that runs without answering on its port.
func portWait(pods []*corev1.Pod, now time.Time) (*podreason.PortWait, string) {
	for _, p := range pods {
		if w := podreason.NotListening(p, now); w != nil {
			return w, p.Name
		}
	}
	return nil, ""
}

// notListeningStatus is the wire shape of status.notListening (additive).
func notListeningStatus(w *podreason.PortWait, listening int32) map[string]any {
	out := map[string]any{"port": w.Port, "seconds": int(w.For.Seconds()), "summary": w.Summary(listening)}
	if listening > 0 && listening != w.Port {
		out["listeningPort"] = listening
	}
	return out
}
