package deps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// AnnotationRunRequested on the Kuso CR asks the leader's worker for a
// manual run: the value is runAllProjects, a project name, or
// "<project>/<service>". Any replica can take the API call; only the
// leader runs the worker.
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
// project "" = every project, service "" = the whole project.
func RequestRun(ctx context.Context, kc *kube.Client, namespace, project, service string) error {
	value := encodeRunRequest(project, service)
	name, _, err := kusoCR(ctx, kc, namespace)
	if err != nil {
		return err
	}
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"annotations": map[string]string{AnnotationRunRequested: value}},
	})
	if err != nil {
		return err
	}
	if _, err := kc.Dynamic.Resource(kube.GVRKuso).Namespace(namespace).
		Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("request deps run: %w", err)
	}
	return nil
}

// kusoCR returns the config CR's name and its run request ("" when none).
// It reads the apiserver, not the informer cache: a stale cache would
// replay a request the worker already cleared. The CR is a singleton, so
// one item is all there is to read.
func kusoCR(ctx context.Context, kc *kube.Client, namespace string) (name, request string, err error) {
	list, err := kc.Dynamic.Resource(kube.GVRKuso).Namespace(namespace).List(ctx, metav1.ListOptions{Limit: 1})
	if err != nil {
		return "", "", fmt.Errorf("list kusoes: %w", err)
	}
	if len(list.Items) == 0 {
		return "", "", ErrNoConfig
	}
	cr := list.Items[0]
	return cr.GetName(), cr.GetAnnotations()[AnnotationRunRequested], nil
}

// consumeRunRequest runs a pending request, then clears it only if it is
// unchanged, so a request made during the run survives for the next tick.
// A request found while the switch is off is dropped.
func (w *Worker) consumeRunRequest(ctx context.Context, enabled bool) {
	name, req, err := kusoCR(ctx, w.Kube, w.Namespace)
	if err != nil {
		if !errors.Is(err, ErrNoConfig) {
			w.log().Warn("deps: read run request", "err", err)
		}
		return
	}
	if req == "" {
		return
	}
	if enabled {
		project, service := decodeRunRequest(req)
		n, err := w.RunNow(ctx, project, service)
		if err != nil {
			w.log().Warn("deps: requested run", "project", req, "started", n, "err", err)
		} else {
			w.log().Info("deps: requested run", "project", req, "started", n)
		}
	}
	path := "/metadata/annotations/" + strings.ReplaceAll(AnnotationRunRequested, "/", "~1")
	patch, err := json.Marshal([]map[string]any{
		{"op": "test", "path": path, "value": req},
		{"op": "remove", "path": path},
	})
	if err != nil {
		return
	}
	if _, err := w.Kube.Dynamic.Resource(kube.GVRKuso).Namespace(w.Namespace).
		Patch(ctx, name, types.JSONPatchType, patch, metav1.PatchOptions{}); err != nil {
		// The test op fails when a newer request replaced this one.
		w.log().Info("deps: run request not cleared", "project", req, "err", err)
	}
}
