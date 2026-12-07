package deps

import (
	"context"
	"errors"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"

	"kuso/server/internal/kube"
)

// AnnotationRunRequested on the Kuso CR asks the leader's worker for
// manual runs: a comma-separated set of runAllProjects, project names and
// "<project>/<service>" entries. Any replica can take the API call; only
// the leader runs the worker.
const AnnotationRunRequested = "kuso.sislelabs.com/deps-run-requested"

const runAllProjects = "*"

// ErrNoConfig means the Kuso config CR doesn't exist.
var ErrNoConfig = errors.New("no Kuso config CR")

// ErrNoSuchService means a service-scoped run named a service the
// project doesn't have.
var ErrNoSuchService = errors.New("no such service")

func encodeRunRequest(project, service string) string {
	switch {
	case project == "":
		return runAllProjects
	case service == "":
		return project
	}
	return project + "/" + service
}

func decodeRunRequest(v string) (project, service string) {
	if v == runAllProjects {
		return "", ""
	}
	project, service, _ = strings.Cut(v, "/")
	return project, service
}

// RequestRun records a manual run request for the worker's next tick:
// project "" = every project, service "" = the whole project. It adds to
// any requests still pending rather than replacing them.
func RequestRun(ctx context.Context, kc *kube.Client, namespace, project, service string) error {
	entry := encodeRunRequest(project, service)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cr, err := kusoCR(ctx, kc, namespace)
		if err != nil {
			return err
		}
		ann := cr.GetAnnotations()
		if ann == nil {
			ann = map[string]string{}
		}
		ann[AnnotationRunRequested] = joinRunRequests(append(splitRunRequests(ann[AnnotationRunRequested]), entry))
		cr.SetAnnotations(ann)
		_, err = kc.Dynamic.Resource(kube.GVRKuso).Namespace(namespace).Update(ctx, cr, metav1.UpdateOptions{})
		return err
	})
	if err != nil && !errors.Is(err, ErrNoConfig) {
		return fmt.Errorf("request deps run: %w", err)
	}
	return err
}

func splitRunRequests(v string) []string {
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}

// joinRunRequests dedupes entries: runAllProjects covers every other one,
// and a project covers its "<project>/<service>" entries.
func joinRunRequests(entries []string) string {
	whole := map[string]bool{}
	for _, e := range entries {
		if e == runAllProjects {
			return runAllProjects
		}
		if !strings.Contains(e, "/") {
			whole[e] = true
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		project, service := decodeRunRequest(e)
		if e == "" || seen[e] || (service != "" && whole[project]) {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return strings.Join(out, ",")
}

// kusoCR returns the config CR. It reads the apiserver, not the informer
// cache: a stale cache would replay a request the worker already cleared.
// The CR is a singleton, so one item is all there is to read.
func kusoCR(ctx context.Context, kc *kube.Client, namespace string) (*unstructured.Unstructured, error) {
	list, err := kc.Dynamic.Resource(kube.GVRKuso).Namespace(namespace).List(ctx, metav1.ListOptions{Limit: 1})
	if err != nil {
		return nil, fmt.Errorf("list kusoes: %w", err)
	}
	if len(list.Items) == 0 {
		return nil, ErrNoConfig
	}
	return &list.Items[0], nil
}

// consumeRunRequest runs the pending requests, then removes only those,
// so a request made during the run survives for the next tick. Requests
// found while the switch is off are dropped.
func (w *Worker) consumeRunRequest(ctx context.Context, enabled bool) {
	cr, err := kusoCR(ctx, w.Kube, w.Namespace)
	if err != nil {
		if !errors.Is(err, ErrNoConfig) {
			w.log().Warn("deps: read run request", "err", err)
		}
		return
	}
	reqs := splitRunRequests(cr.GetAnnotations()[AnnotationRunRequested])
	if len(reqs) == 0 {
		return
	}
	if enabled {
		for _, req := range reqs {
			project, service := decodeRunRequest(req)
			n, err := w.RunNow(ctx, project, service)
			if err != nil {
				w.log().Warn("deps: requested run", "project", req, "started", n, "err", err)
			} else {
				w.log().Info("deps: requested run", "project", req, "started", n)
			}
		}
	}
	done := map[string]bool{}
	for _, r := range reqs {
		done[r] = true
	}
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cr, err := kusoCR(ctx, w.Kube, w.Namespace)
		if err != nil {
			return err
		}
		ann := cr.GetAnnotations()
		var left []string
		for _, r := range splitRunRequests(ann[AnnotationRunRequested]) {
			if !done[r] {
				left = append(left, r)
			}
		}
		if rest := joinRunRequests(left); rest != "" {
			ann[AnnotationRunRequested] = rest
		} else {
			delete(ann, AnnotationRunRequested)
		}
		cr.SetAnnotations(ann)
		_, err = w.Kube.Dynamic.Resource(kube.GVRKuso).Namespace(w.Namespace).Update(ctx, cr, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		w.log().Warn("deps: clear run request", "err", err)
	}
}
