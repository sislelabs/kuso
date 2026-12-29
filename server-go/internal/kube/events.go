package kube

import (
	"context"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	eventsTTL     = 10 * time.Second
	eventsPage    = 500
	eventsMaxScan = 10000
)

// eventReads holds each namespace's last read. An event LIST reads all the
// namespace's events from etcd whatever its selector, and every open service
// panel polls for them.
type eventReads struct {
	mu   sync.Mutex
	byNS map[string]*eventRead
}

type eventRead struct {
	mu     sync.Mutex
	at     time.Time
	events []corev1.Event
}

// Events returns the namespace's events, at most eventsTTL old, in no order.
// The slice is shared: copy it before sorting.
func (c *Client) Events(ctx context.Context, ns string) ([]corev1.Event, error) {
	c.events.mu.Lock()
	r := c.events.byNS[ns]
	if r == nil {
		for k, old := range c.events.byNS {
			if old.mu.TryLock() {
				if time.Since(old.at) > eventsTTL {
					delete(c.events.byNS, k)
				}
				old.mu.Unlock()
			}
		}
		if c.events.byNS == nil {
			c.events.byNS = map[string]*eventRead{}
		}
		r = &eventRead{}
		c.events.byNS[ns] = r
	}
	c.events.mu.Unlock()

	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.at.IsZero() && time.Since(r.at) < eventsTTL {
		return r.events, nil
	}
	// Pages come in key order, not time order, so all are read.
	var out []corev1.Event
	opts := metav1.ListOptions{Limit: eventsPage}
	for {
		page, err := c.Clientset.CoreV1().Events(ns).List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("list events: %w", err)
		}
		out = append(out, page.Items...)
		if page.Continue == "" || len(out) >= eventsMaxScan {
			break
		}
		opts.Continue = page.Continue
	}
	r.at, r.events = time.Now(), out
	return out, nil
}
