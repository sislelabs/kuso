package addonop

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// C-3: a restore of the shared server has dropped its lock by the time its
// Job runs. What is done to a tenant then would be overwritten, or overwrite.
func TestRunning_TenantSeesTheServersJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "kuso-instance-pg", Namespace: "kuso"}, Spec: kube.KusoAddonSpec{Project: "kuso-instance", Kind: "postgres"}}
	tenant := addon("shop-db", nil)
	tenant.Spec.UseInstanceAddon = "pg"
	j := job("r", map[string]string{labelRole: "restore", labelDest: "kuso-instance-pg"})
	j.Namespace, j.Labels[kube.LabelProject] = "kuso", "kuso-instance"
	g, cs := guard([]kube.KusoAddon{server, tenant}, j)
	for _, op := range []Op{Restore, Migrate, Backup, Rotate, Delete} {
		if _, err := g.Begin(ctx, ns, "shop-db", op, StartTTL); !errors.Is(err, ErrBusy) {
			t.Errorf("%s of a tenant during the server's restore: %v", op, err)
		}
	}
	if err := cs.BatchV1().Jobs("kuso").Delete(ctx, "r", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Begin(ctx, ns, "shop-db", Restore, StartTTL); err != nil {
		t.Error(err)
	}
}

// C-4: run with -race.
func TestLock_NestedWhileKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, _ := guard(nil)
	l, err := g.Lock(ctx, ns, "shop-db", Restore, KeepTTL)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 200 {
			if err := l.setUntil(ctx, time.Now().Add(KeepTTL)); err != nil {
				t.Error(err)
			}
		}
	}()
	for range 200 {
		in, err := g.Lock(l.Holding(ctx), ns, "shop-db", Restore, KeepTTL)
		if err != nil {
			t.Fatal(err)
		}
		in.Release(ctx)
	}
	wg.Wait()
}

// C-5: a renewal that was written but whose answer was lost is not somebody
// else's lock; one that somebody took over is.
func TestLock_RenewalAnswerLost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, cs := guard(nil)
	lose := false
	cs.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if !lose {
			return false, nil, nil
		}
		lose = false
		obj := a.(k8stesting.UpdateAction).GetObject().DeepCopyObject()
		m, _ := obj.(metav1.Object)
		m.SetResourceVersion("written-without-an-answer")
		if err := cs.Tracker().Update(a.GetResource(), obj, a.GetNamespace()); err != nil {
			t.Error(err)
		}
		return true, nil, apierrors.NewTimeoutError("lost", 1)
	})
	l, err := g.Lock(ctx, ns, "shop-db", Restore, KeepTTL)
	if err != nil {
		t.Fatal(err)
	}
	lose = true
	if err := l.setUntil(ctx, time.Now().Add(KeepTTL)); err == nil {
		t.Fatal("the answer was not lost")
	}
	if err := l.setUntil(ctx, time.Now().Add(KeepTTL)); err != nil {
		t.Fatalf("next renewal: %v", err)
	}
	lose = true
	_ = l.setUntil(ctx, time.Now().Add(KeepTTL))
	l.Release(ctx)
	next, err := g.Lock(ctx, ns, "shop-db", Backup, KeepTTL)
	if err != nil {
		t.Fatalf("after the release: %v", err)
	}

	// Taken over after it ran out.
	if err := next.setUntil(ctx, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	third, err := g.Lock(ctx, ns, "shop-db", Copy, KeepTTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := next.setUntil(ctx, time.Now().Add(KeepTTL)); !apierrors.IsConflict(err) {
		t.Errorf("renewing a lock that was taken over: %v", err)
	}
	next.Release(ctx)
	if _, err := g.Lock(ctx, ns, "shop-db", Copy, KeepTTL); !errors.Is(err, ErrBusy) {
		t.Errorf("the old holder released it: %v", err)
	}
	third.Release(ctx)
}

func TestBlocked_CountsTheHolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	g, _ := guard(nil)
	l, err := g.Lock(ctx, ns, "shop-db", Rotate, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Blocked(ctx, ns, "shop-db", Backup); !errors.Is(err, ErrBusy) {
		t.Errorf("a dump during a password change: %v", err)
	}
	if err := g.Blocked(ctx, ns, "shop-db", Create); !errors.Is(err, ErrBusy) {
		t.Errorf("%v", err)
	}
	l.Release(ctx)
	if err := g.Blocked(ctx, ns, "shop-db", Backup); err != nil {
		t.Error(err)
	}
}
