package previewdb

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// C-8: a PR reopened while its clones are being dropped keeps the rest.
func TestDeletePRAddons_StopsWhenReopened(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, reopen := range []bool{false, true} {
		clones := make([]*kube.KusoAddon, 0, 2)
		for _, n := range []string{"db-pr-7", "cache-pr-7"} {
			a := addonCR("alpha", n, "redis")
			a.Labels[kube.LabelEnv], a.Labels[previewPRLabel] = "preview-pr-7", "7"
			clones = append(clones, a)
		}
		c, _ := newTestCloner(t, "alpha", clones...)
		asked := 0
		if err := c.DeletePRAddons(ctx, "alpha", 7, func(context.Context) bool {
			asked++
			return !reopen || asked == 1
		}); err != nil {
			t.Fatal(err)
		}
		left, err := c.Addons.List(ctx, "alpha")
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{false: 0, true: 1}[reopen]; len(left) != want || asked != 2 {
			t.Errorf("reopen=%v: %d clones left (want %d), asked %d times", reopen, len(left), want, asked)
		}
	}
}

// A PR closed while its database copy is still being filled dropped the clone
// but left the seed waiting for it with the clone's lock held, so reopening the
// PR failed as "a restore is under way" and the preview never came back.
func TestEnsurePRAddons_ReopenedWhileTheSeedOfTheClosedOneWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clone := addonCR("alpha", "pg-pr-7", "postgres")
	clone.UID = "old"
	clone.Labels[kube.LabelEnv], clone.Labels[previewPRLabel] = "preview-pr-7", "7"
	c, _ := newTestCloner(t, "alpha", addonCR("alpha", "pg", "postgres"), clone)
	c.Namespace = "kuso"
	c.Kube.Clientset = kubefake.NewSimpleClientset()

	held, release, ok := c.holdClone(ctx, "kuso", clone.Name)
	if !ok {
		t.Fatal("holdClone refused")
	}
	seen := make(chan struct{})
	go func() {
		defer release()
		close(seen)
		<-held.Done() // the seed waiting for a Job that went with its clone
	}()
	<-seen
	time.Sleep(100 * time.Millisecond)

	if err := c.DeletePRAddons(ctx, "alpha", 7, nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, _, err := c.EnsurePRAddons(ctx, "alpha", 7, ""); err != nil {
		t.Fatalf("reopened PR: %v", err)
	}
	if _, err := c.Kube.GetKusoAddon(ctx, "kuso", clone.Name); err != nil {
		t.Errorf("no new clone: %v", err)
	}
}

// Helm's uninstall finalizer keeps the CR for a while: it is not a clone to reuse.
func TestEnsurePRAddons_DoesNotAdoptACloneBeingDeleted(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	clone := addonCR("alpha", "cache-pr-7", "redis")
	clone.UID = "old"
	clone.Labels[kube.LabelEnv], clone.Labels[previewPRLabel] = "preview-pr-7", "7"
	now := metav1.Now()
	clone.DeletionTimestamp = &now
	c, dyn := newTestCloner(t, "alpha", addonCR("alpha", "cache", "redis"), clone)
	c.Namespace = "kuso"
	c.Kube.Clientset = kubefake.NewSimpleClientset()
	time.AfterFunc(time.Second, func() { _ = dyn.Tracker().Delete(kube.GVRAddons, "kuso", clone.Name) })

	if _, _, err := c.EnsurePRAddons(ctx, "alpha", 7, ""); err != nil {
		t.Fatal(err)
	}
	got, err := c.Kube.GetKusoAddon(ctx, "kuso", clone.Name)
	if err != nil || got.UID == "old" {
		t.Errorf("clone after the reopen: %+v, %v", got, err)
	}
}

// The same for a named env deleted and added again.
func TestEnsureEnvAddons_DoesNotAdoptACloneBeingDeleted(t *testing.T) {
	t.Parallel()
	clone := addonCR("alpha", "cache-staging", "redis")
	clone.Labels[kube.LabelEnv] = "staging"
	now := metav1.Now()
	clone.DeletionTimestamp = &now
	c, _ := newTestCloner(t, "alpha", addonCR("alpha", "cache", "redis"), clone)
	c.Namespace = "kuso"
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if conns, err := c.EnsureEnvAddons(ctx, "alpha", "staging", EnvAddonOpts{Kinds: []string{"redis"}}); !errors.Is(err, addons.ErrConflict) {
		t.Errorf("conns %v, err %v; want ErrConflict", conns, err)
	}
}
