package addonop

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
)

// A kept lock is free once the server that renewed it is gone: restarted in
// its pod, or its pod deleted. A lock of a live server, and one taken for a
// fixed time (its work may outlive the server), are not.
func TestLock_FreedWhenItsServerIsGone(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("HOSTNAME", "server-a")
	t.Setenv("KUSO_NAMESPACE", "kuso")
	ctx := context.Background()
	cs := kubefake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "server-b", Namespace: "kuso"}})
	g := Guard{Clientset: cs}
	for _, tc := range []struct {
		proc string
		ttl  time.Duration
		free bool
	}{
		{"server-a/" + processID, KeepTTL, false},
		{"server-a/earlier", KeepTTL, true},
		{"server-b/x", KeepTTL, false},
		{"server-gone/x", KeepTTL, true},
		{"", StartTTL + time.Minute, false},
	} {
		l, err := g.Lock(ctx, "kuso", "e", Delete, tc.ttl)
		if err != nil {
			t.Fatal(err)
		}
		sec := l.secret().DeepCopy()
		if got := sec.Annotations[annProc] != ""; got != (tc.ttl == KeepTTL) {
			t.Errorf("%v: process recorded = %v", tc.ttl, got)
		}
		if tc.proc != "" {
			sec.Annotations[annProc] = tc.proc
		}
		if _, err := cs.CoreV1().Secrets("kuso").Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		_, err = g.Lock(ctx, "kuso", "e", Create, KeepTTL)
		if (err == nil) != tc.free || (!tc.free && !errors.Is(err, ErrBusy)) {
			t.Errorf("%q: %v, want free = %v", tc.proc, err, tc.free)
		}
		_ = cs.CoreV1().Secrets("kuso").Delete(ctx, "e"+LockSuffix, metav1.DeleteOptions{})
	}
}
