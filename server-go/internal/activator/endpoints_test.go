package activator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func readySlice(ns, name string, ready bool) *discoveryv1.EndpointSlice {
	return &discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Name: name + "-abc", Namespace: ns, Labels: map[string]string{discoveryv1.LabelServiceName: name}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{"10.0.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}}},
	}
}

// SC-5: every env polled on its own, so 300 waking envs were 1,200 LISTs/s
// on a 100 QPS client, and requests to awake apps waited in the same queue.
func TestReadinessLISTsDoNotGrowWithEnvs(t *testing.T) {
	t.Parallel()
	const envs = 300
	var objs []runtime.Object
	for i := range envs {
		objs = append(objs, readySlice(fmt.Sprintf("ns%d", i%10), fmt.Sprintf("app%d", i), i%2 == 0))
	}
	cs := fake.NewSimpleClientset(objs...)
	var lists atomic.Int64
	cs.PrependReactor("list", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		lists.Add(1)
		return false, nil, nil
	})
	a := New(&kube.Client{Clientset: cs}, slog.Default())
	start := time.Now()
	var wg sync.WaitGroup
	var wrong atomic.Int64
	for i := range envs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 4 {
				got, err := a.checkReady(context.Background(), fmt.Sprintf("ns%d", i%10), fmt.Sprintf("app%d", i))
				if err != nil || got != (i%2 == 0) {
					wrong.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if wrong.Load() > 0 {
		t.Fatalf("%d of %d checks answered wrong", wrong.Load(), envs*4)
	}
	secs := time.Since(start).Seconds()
	if limit := int64(2*endpointDirectQPS + (endpointDirectQPS+10)*secs + 2); lists.Load() > limit {
		t.Fatalf("%d LISTs for %d checks in %.1fs, want at most %d", lists.Load(), envs*4, secs, limit)
	}
}

func TestSharedLISTErrorReachesEveryWaiter(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("list", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver unavailable")
	})
	l := newEndpointLister(cs)
	for l.direct.TryAccept() {
	}
	if _, err := l.ready(context.Background(), "ns", "web"); err == nil {
		t.Fatal("a failed shared LIST must read as unknown, not as asleep")
	}
}

// A busy env's requests must not wait for the re-check that follows its
// readiness entry running out.
func TestFastReady_ServesRecentEntryWhileRefreshing(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset()
	release := make(chan struct{})
	cs.PrependReactor("list", "endpointslices", func(k8stesting.Action) (bool, runtime.Object, error) {
		<-release
		return true, &discoveryv1.EndpointSliceList{}, nil
	})
	a := New(&kube.Client{Clientset: cs}, slog.Default())
	var skew atomic.Int64
	base := time.Now()
	a.nowFn = func() time.Time { return base.Add(time.Duration(skew.Load())) }
	a.markReady("ns", "web")
	skew.Store(int64(3 * time.Second))
	done := make(chan bool, 1)
	go func() { done <- a.fastReady(context.Background(), "ns", "web") }()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("an env seen ready 3s ago read as asleep")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fastReady waited for the LIST")
	}
	// The refresh found no endpoint: the next request must ask, not trust it.
	close(release)
	for range 100 {
		a.readyMu.Lock()
		_, seen := a.readyAt["ns/web"]
		a.readyMu.Unlock()
		if !seen {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the failed refresh left the entry in place")
}
