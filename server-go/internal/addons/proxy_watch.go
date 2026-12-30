package addons

import (
	"context"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
)

const (
	proxyWatchEvery  = 2 * time.Second
	proxyDialTimeout = time.Second
	// proxyMisses in a row take a proxy out: about six seconds.
	proxyMisses = 3
	// proxyReplaceEvery is the least time between two replacements for one
	// addon. A lost node costs each addon one proxy. More than that means
	// the path from this server to healthy proxies comes and goes, and
	// each replacement would only drop their connections.
	proxyReplaceEvery = 5 * time.Minute

	haProxyPods = addonWorkloads + ",kuso.sislelabs.com/component=primary"
	haProxyPort = 6379
)

// RunProxyWatch replaces an HA Redis proxy that stopped answering while its
// twin still does. When a node dies, Kubernetes keeps sending about half the
// new connections to the proxy on it until it marks the node NotReady, some
// 45 seconds later. Deleting the pod takes it out of the Service at once.
// Leader only.
func (s *Service) RunProxyWatch(ctx context.Context, logger *slog.Logger) {
	sel, err := labels.Parse(haProxyPods)
	if err != nil {
		logger.Error("proxy watch: selector", "err", err)
		return
	}
	w := proxyWatch{answers: dialsTCP, now: time.Now, seen: map[types.UID]*proxyState{}}
	t := time.NewTicker(proxyWatchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pods, ok := s.Kube.Cache.ListPodsByLabel(sel)
		if !ok {
			continue
		}
		for _, p := range w.lost(ctx, pods) {
			logger.Warn("HA Redis proxy stopped answering, replacing it", "namespace", p.Namespace, "pod", p.Name, "node", p.Spec.NodeName)
			if err := s.deleteExactPod(ctx, p); err != nil {
				logger.Warn("replace the HA Redis proxy", "pod", p.Name, "err", err)
			}
		}
	}
}

func dialsTCP(ctx context.Context, ip string) bool {
	d := net.Dialer{Timeout: proxyDialTimeout}
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip, strconv.Itoa(haProxyPort)))
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

type proxyState struct {
	answered bool
	misses   int
}

type proxyAddon struct{ namespace, name string }

type proxyWatch struct {
	answers  func(ctx context.Context, ip string) bool
	now      func() time.Time
	seen     map[types.UID]*proxyState
	replaced map[proxyAddon]time.Time
}

// lost dials every serving proxy once and returns those to replace: they
// answered before, missed proxyMisses times in a row, and a proxy of the same
// addon answered just now. A server cut off from a whole node or namespace
// therefore replaces nothing it never reached, and never an addon's last proxy.
// One addon gets one replacement per proxyReplaceEvery.
func (w *proxyWatch) lost(ctx context.Context, pods []*corev1.Pod) []*corev1.Pod {
	var serving []*corev1.Pod
	for _, p := range pods {
		if p.DeletionTimestamp == nil && p.Status.PodIP != "" && podReady(p) {
			serving = append(serving, p)
		}
	}
	up := make([]bool, len(serving))
	var wg sync.WaitGroup
	for i, p := range serving {
		wg.Go(func() { up[i] = w.answers(ctx, p.Status.PodIP) })
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}

	owner := func(p *corev1.Pod) proxyAddon {
		return proxyAddon{p.Namespace, p.Labels["app.kubernetes.io/instance"]}
	}
	next := make(map[types.UID]*proxyState, len(serving))
	twinUp := map[proxyAddon]bool{}
	for i, p := range serving {
		st := w.seen[p.UID]
		if st == nil {
			st = &proxyState{}
		}
		next[p.UID] = st
		if up[i] {
			st.answered, st.misses = true, 0
			twinUp[owner(p)] = true
		} else {
			st.misses++
		}
	}
	w.seen = next

	now := w.now()
	for a, at := range w.replaced {
		if now.Sub(at) >= proxyReplaceEvery {
			delete(w.replaced, a)
		}
	}
	var out []*corev1.Pod
	for _, p := range serving {
		a := owner(p)
		if _, recent := w.replaced[a]; recent {
			continue
		}
		if st := next[p.UID]; st.answered && st.misses >= proxyMisses && twinUp[a] {
			if w.replaced == nil {
				w.replaced = map[proxyAddon]time.Time{}
			}
			w.replaced[a] = now
			out = append(out, p)
		}
	}
	return out
}
