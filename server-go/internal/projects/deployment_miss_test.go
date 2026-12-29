package projects

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// SCL6-4: an env whose Deployment doesn't exist yet cost one live GET per
// env per page load once the informer already knew there was none.
func TestLiveStatus_SyncedCacheMissMakesNoLiveGet(t *testing.T) {
	t.Parallel()
	s := fakeService(t)
	cs := k8sfake.NewSimpleClientset()
	var gets atomic.Int32
	cs.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		gets.Add(1)
		return false, nil, nil
	})
	s.Kube.Clientset = cs
	s.Kube.Cache = kube.NewCache(s.Kube)
	s.Kube.Cache.Start()
	t.Cleanup(s.Kube.Cache.Stop)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !s.Kube.Cache.WaitForSync(ctx) {
		t.Fatal("informers did not sync")
	}
	e := &kube.KusoEnvironment{}
	e.Name = "alpha-web-production"
	s.populateLiveStatus(ctx, "kuso", e, nil)
	if _, err := s.driftGetDeployment(ctx, "kuso", e.Name); err == nil {
		t.Error("a Deployment that doesn't exist was found")
	}
	s.currentReplicaSet(ctx, "kuso", e.Name)
	if n := gets.Load(); n != 0 {
		t.Errorf("%d live Deployment GETs after the cache synced", n)
	}
}
