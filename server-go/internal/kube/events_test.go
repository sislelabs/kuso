package kube

import (
	"sync"
	"testing"

	"k8s.io/client-go/kubernetes/fake"
)

func TestEvents_PanelsShareOneRead(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset()
	c := &Client{Clientset: cs}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := c.Events(t.Context(), "kuso"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err := c.Events(t.Context(), "other"); err != nil {
		t.Error(err)
	}
	if n := len(cs.Actions()); n != 2 {
		t.Errorf("%d LISTs, want one per namespace", n)
	}
}
