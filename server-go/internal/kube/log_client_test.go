package kube

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube/kubetest"
)

// S4-04: log streams that fail and are retried used up the API's rate limit.
func TestLogStreamsDontUseTheAPIRateLimit(t *testing.T) {
	t.Parallel()
	_, cfg := kubetest.NewServer(t)
	cfg.QPS, cfg.Burst = 20, 20
	c, err := newClientFromConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for range 300 {
		go func() {
			if s, err := c.LogClient().CoreV1().Pods("kuso").GetLogs("gone", &corev1.PodLogOptions{}).Stream(ctx); err == nil {
				_ = s.Close()
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	for range 10 {
		_, _ = c.Clientset.CoreV1().Secrets("kuso").Get(ctx, "x", metav1.GetOptions{})
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("ten reads took %s beside log streams", took)
	}
}
