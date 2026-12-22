package deps

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	"kuso/server/internal/kube"
)

// annotationQueued on the Kuso CR mirrors repoQueued, oldest first, so a
// new leader picks the queue up instead of leaving it to the daily run.
const annotationQueued = "kuso.sislelabs.com/deps-queued"

// queueRepo queues key, keeping its place if it is already queued.
func (w *Worker) queueRepo(key string) {
	if _, ok := w.repoQueued[key]; ok {
		return
	}
	if w.repoQueued == nil {
		w.repoQueued = map[string]time.Time{}
	}
	w.repoQueued[key] = w.now()
}

func (w *Worker) dequeueRepo(key string) {
	delete(w.repoQueued, key)
	delete(w.repoRetryAt, key)
}

func (w *Worker) queuedOldestFirst() []string {
	keys := slices.Collect(maps.Keys(w.repoQueued))
	slices.SortFunc(keys, func(a, b string) int {
		if c := w.repoQueued[a].Compare(w.repoQueued[b]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return keys
}

// loadQueueLocked merges the persisted queue in once per tenure, ahead of
// anything this tenure queued already. Holds w.mu.
func (w *Worker) loadQueueLocked(ctx context.Context) {
	if w.queueLoaded {
		return
	}
	cr, err := kusoCR(ctx, w.Kube, w.Namespace)
	if err != nil {
		if errors.Is(err, ErrNoConfig) {
			w.queueLoaded = true
		} else {
			w.log().Warn("deps: load queue", "err", err)
		}
		return
	}
	w.queueLoaded = true
	saved := splitRunRequests(cr.GetAnnotations()[annotationQueued])
	oldest := w.now().Add(-time.Duration(len(saved)+1) * time.Nanosecond)
	for _, key := range w.queuedOldestFirst() {
		if t := w.repoQueued[key]; t.Before(oldest) {
			oldest = t.Add(-time.Duration(len(saved)+1) * time.Nanosecond)
		}
	}
	for i, key := range saved {
		if _, ok := w.repoQueued[key]; !ok {
			if w.repoQueued == nil {
				w.repoQueued = map[string]time.Time{}
			}
			w.repoQueued[key] = oldest.Add(time.Duration(i) * time.Nanosecond)
		}
	}
	w.savedQueue = strings.Join(saved, ",")
}

// saveQueueLocked writes the queue back when it changed. Holds w.mu.
func (w *Worker) saveQueueLocked(ctx context.Context) {
	if !w.queueLoaded {
		return
	}
	v := strings.Join(w.queuedOldestFirst(), ",")
	if v == w.savedQueue {
		return
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cr, err := kusoCR(ctx, w.Kube, w.Namespace)
		if err != nil {
			return err
		}
		ann := cr.GetAnnotations()
		if ann == nil {
			ann = map[string]string{}
		}
		if v == "" {
			delete(ann, annotationQueued)
		} else {
			ann[annotationQueued] = v
		}
		cr.SetAnnotations(ann)
		_, err = w.Kube.Dynamic.Resource(kube.GVRKuso).Namespace(w.Namespace).Update(ctx, cr, metav1.UpdateOptions{})
		return err
	})
	switch {
	case err == nil:
		w.savedQueue = v
	case !errors.Is(err, ErrNoConfig):
		w.log().Warn("deps: save queue", "err", err)
	}
}
