package activator

import (
	"context"
	"sync"
	"time"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/flowcontrol"

	"kuso/server/internal/kube"
)

// The activator's ClusterRole grants endpointslices list but not watch (and
// the updater can't change it), so readiness is read by LISTing. One LIST
// per env per check is the cheapest answer for a handful of envs, but with
// hundreds active or waking at once they queued behind each other, and
// behind the wakes themselves, on the client's rate limit: requests to
// awake apps took seconds (SC-5). Past endpointDirectQPS checks share one
// cluster-wide LIST instead, so the cost stops growing with the envs.
const (
	endpointDirectQPS = 20
	// podCheckQPS bounds the pod LISTs of startFailed. Over it a held
	// request just keeps holding.
	podCheckQPS = 20
	// endpointBatchGap is the least time between two shared LISTs; a slow
	// one is followed by endpointBatchIdle times its own duration.
	endpointBatchGap  = 100 * time.Millisecond
	endpointBatchIdle = 2
	// readClient limits: readiness reads have their own budget, so they
	// can't delay the calls that wake an app.
	readClientQPS   = 80
	readClientBurst = 160
)

// readClient is a clientset for the readiness LISTs: its own rate limit,
// and protobuf, which costs a fraction of JSON to decode.
func readClient(kc *kube.Client) kubernetes.Interface {
	if kc == nil {
		return nil
	}
	if kc.Config == nil {
		return kc.Clientset
	}
	cfg := rest.CopyConfig(kc.Config)
	cfg.RateLimiter = nil
	cfg.QPS, cfg.Burst = readClientQPS, readClientBurst
	cfg.ContentType = "application/vnd.kubernetes.protobuf"
	cfg.AcceptContentTypes = "application/vnd.kubernetes.protobuf,application/json"
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return kc.Clientset
	}
	return cs
}

type endpointAnswer struct {
	ready bool
	err   error
}

type endpointWaiter struct {
	ns, name string
	ch       chan endpointAnswer
}

// endpointLister answers "does this Service have a ready endpoint".
type endpointLister struct {
	cs     kubernetes.Interface
	direct flowcontrol.RateLimiter

	mu      sync.Mutex
	waiting []endpointWaiter
	running bool
}

func newEndpointLister(cs kubernetes.Interface) *endpointLister {
	return &endpointLister{cs: cs, direct: flowcontrol.NewTokenBucketRateLimiter(endpointDirectQPS, endpointDirectQPS)}
}

func (l *endpointLister) ready(ctx context.Context, ns, name string) (bool, error) {
	if l.direct.TryAccept() {
		slices, err := l.cs.DiscoveryV1().EndpointSlices(ns).List(ctx, metav1.ListOptions{
			LabelSelector: discoveryv1.LabelServiceName + "=" + name,
		})
		if err != nil {
			return false, err
		}
		for i := range slices.Items {
			if sliceReady(&slices.Items[i]) {
				return true, nil
			}
		}
		return false, nil
	}
	w := endpointWaiter{ns: ns, name: name, ch: make(chan endpointAnswer, 1)}
	l.mu.Lock()
	l.waiting = append(l.waiting, w)
	if !l.running {
		l.running = true
		go l.run()
	}
	l.mu.Unlock()
	select {
	case a := <-w.ch:
		return a.ready, a.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// run answers waiters in rounds until there are none. A waiter is only
// answered from a LIST that started after it asked.
func (l *endpointLister) run() {
	for {
		l.mu.Lock()
		round := l.waiting
		l.waiting = nil
		if len(round) == 0 {
			l.running = false
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()

		start := time.Now()
		ready, err := l.listAll()
		for _, w := range round {
			_, ok := ready[w.ns+"/"+w.name]
			w.ch <- endpointAnswer{ready: ok, err: err}
		}
		time.Sleep(max(endpointBatchGap, endpointBatchIdle*time.Since(start)))
	}
}

func (l *endpointLister) listAll() (map[string]struct{}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), readyCheckTimeout)
	defer cancel()
	slices, err := l.cs.DiscoveryV1().EndpointSlices("").List(ctx, metav1.ListOptions{LabelSelector: discoveryv1.LabelServiceName})
	if err != nil {
		return nil, err
	}
	ready := make(map[string]struct{}, len(slices.Items))
	for i := range slices.Items {
		sl := &slices.Items[i]
		if sliceReady(sl) {
			ready[sl.Namespace+"/"+sl.Labels[discoveryv1.LabelServiceName]] = struct{}{}
		}
	}
	return ready, nil
}

func sliceReady(sl *discoveryv1.EndpointSlice) bool {
	for _, ep := range sl.Endpoints {
		// A nil Ready condition means ready (EndpointSlice API contract).
		if len(ep.Addresses) > 0 && (ep.Conditions.Ready == nil || *ep.Conditions.Ready) {
			return true
		}
	}
	return false
}
