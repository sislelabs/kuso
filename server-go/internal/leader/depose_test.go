package leader

import (
	"context"
	"errors"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// A leader that finds the lease held by someone else (it was frozen past
// the lease and a peer took over) stops at once, not after RenewDeadline of
// failed renews next to the new leader.
func TestLeaderStopsWhenLeaseNamesAnotherHolder(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset()
	// The fake accepts a write made from a stale copy; the apiserver
	// answers 409, which is how a woken leader's renew fails.
	cs.PrependReactor("update", "leases", func(a k8stesting.Action) (bool, runtime.Object, error) {
		in := a.(k8stesting.UpdateAction).GetObject().(*coordinationv1.Lease)
		cur, err := cs.Tracker().Get(coordinationv1.SchemeGroupVersion.WithResource("leases"), in.Namespace, in.Name)
		if err != nil {
			return false, nil, nil
		}
		was, now := cur.(*coordinationv1.Lease).Spec.HolderIdentity, in.Spec.HolderIdentity
		if was != nil && now != nil && *was != *now {
			return true, nil, apierrors.NewConflict(coordinationv1.Resource("leases"), in.Name, errors.New("stale"))
		}
		return false, nil, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan context.Context, 1)
	go RunWhenLeader(ctx, Config{
		Client: cs, Namespace: "kuso", LockName: "depose-test", Identity: "rep-b",
		LeaseDuration: 60 * time.Second, RenewDeadline: 30 * time.Second, RetryPeriod: 50 * time.Millisecond,
		Run: func(leaderCtx context.Context) {
			select {
			case started <- leaderCtx:
			default:
			}
			<-leaderCtx.Done()
		},
	})
	var leaderCtx context.Context
	select {
	case leaderCtx = <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("never became leader")
	}
	leases := cs.CoordinationV1().Leases("kuso")
	lease, err := leases.Get(ctx, "depose-test", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	other := "rep-a"
	now := metav1.NewMicroTime(time.Now())
	lease.Spec.HolderIdentity, lease.Spec.AcquireTime, lease.Spec.RenewTime = &other, &now, &now
	if err := cs.Tracker().Update(coordinationv1.SchemeGroupVersion.WithResource("leases"), lease, "kuso"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-leaderCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("still leading 5s after the lease named another holder")
	}
	got, err := leases.Get(ctx, "depose-test", metav1.GetOptions{})
	if err != nil || got.Spec.HolderIdentity == nil || *got.Spec.HolderIdentity != other {
		t.Fatalf("the deposed leader touched the new holder's lease: %+v, err %v", got.Spec, err)
	}
}
