package addons

import (
	"context"
	"errors"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Resyncs that all find the conn Secret missing each mint a password; the
// role must end on the one the Secret holds.
func TestResyncInstanceAddon_ConcurrentMintsAgree(t *testing.T) {
	t.Parallel()
	p := uniqueProject(t)
	s, adminDSN := instancePGService(t, p)
	dropTestIdent(t, adminDSN, pgIdentifier(p, "db"))
	ctx := context.Background()
	if err := instanceAdd(s, p, "db"); err != nil {
		t.Fatalf("add: %v", err)
	}
	for range 5 {
		if err := s.Kube.Clientset.CoreV1().Secrets("kuso-"+p).Delete(ctx, p+"-db-conn", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Go(func() { errs[i] = s.ResyncInstanceAddon(ctx, p, "db") })
		}
		wg.Wait()
		done := 0
		for _, err := range errs {
			if err == nil {
				done++
			} else if !errors.Is(err, ErrConflict) {
				t.Errorf("resync: %v", err)
			}
		}
		if done == 0 {
			t.Fatal("no resync got through")
		}
		if err := pingDSN(connDSN(t, s, p, "db")); err != nil {
			t.Fatalf("conn secret and role disagree: %v", err)
		}
	}
}
