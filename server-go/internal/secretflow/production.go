package secretflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// The production rule (auth/production.go) for the writes themselves, behind
// the routes: a request that may not change production can't write what
// production runs with, whichever route or service the write came from.

// servingFields are what deploying, rolling back and waking change.
var servingFields = map[schema.GroupVersionResource][]string{
	kube.GVREnvironments: {"image", "pendingImage", "replicaCount", "sleep"},
	kube.GVRServices:     {"image"},
}

// production judges the write of cur (nil when new) to next (nil when deleted).
func (g *guard) production(ctx context.Context, gvr schema.GroupVersionResource, ns string, cur, next *unstructured.Unstructured) error {
	if !limited(ctx) || kube.Recorded(ctx) {
		return nil
	}
	c := callerOf(ctx)
	o := next
	if o == nil {
		o = cur
	}
	project := o.GetName()
	if gvr != kube.GVRProjects {
		if project, _, _ = unstructured.NestedString(o.Object, "spec", "project"); project == "" {
			project = o.GetLabels()[kube.LabelProject]
		}
	}
	may := c.Production(ctx, project)
	if may == auth.ProductionAny || may == auth.ProductionRevert {
		return nil
	}
	reaches := false
	for _, u := range []*unstructured.Unstructured{cur, next} {
		if u != nil && !reaches {
			var err error
			if reaches, err = g.isProduction(ctx, gvr, ns, u); err != nil {
				return fmt.Errorf("check what the change reaches: %w", err)
			}
		}
	}
	if !reaches {
		return nil
	}
	if cur != nil && next != nil {
		fields := changedFields(cur, next)
		if len(fields) == 0 {
			return nil
		}
		if may == auth.ProductionServing && !slices.ContainsFunc(fields, func(f string) bool { return !slices.Contains(servingFields[gvr], f) }) {
			return nil
		}
	}
	return c.refuseProduction(project)
}

// changedFields are the spec fields that differ, and "labels" for a move to
// another environment or owner.
func changedFields(cur, next *unstructured.Unstructured) []string {
	before, _ := cur.Object["spec"].(map[string]any)
	after, _ := next.Object["spec"].(map[string]any)
	var out []string
	for k, v := range after {
		if k == "envScope" && v == next.GetLabels()[kube.LabelEnv] {
			continue // stamped from the label on every write
		}
		if !sameJSON(before[k], v) {
			out = append(out, k)
		}
	}
	for k, v := range before {
		if _, ok := after[k]; !ok && !sameJSON(v, nil) {
			out = append(out, k)
		}
	}
	for _, l := range []string{kube.LabelEnv, kube.LabelProject, kube.LabelService} {
		if cur.GetLabels()[l] != next.GetLabels()[l] {
			out = append(out, "labels")
		}
	}
	return out
}

// sameJSON treats a field written with its empty value like one left out.
func sameJSON(a, b any) bool {
	return reflect.DeepEqual(a, b) || isEmptyJSON(a) && isEmptyJSON(b)
}

func isEmptyJSON(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(t) == 0
	case []any:
		return len(t) == 0
	}
	return reflect.ValueOf(v).IsZero()
}

func productionLabel(l string) bool { return l == "" || l == "production" }

func (g *guard) isProduction(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) (bool, error) {
	label := o.GetLabels()[kube.LabelEnv]
	switch gvr {
	case kube.GVRProjects, kube.GVREnvironments, kube.GVRServices, kube.GVRAddons:
		return productionLabel(label), nil
	case kube.GVRCrons:
		if scope, _, _ := unstructured.NestedString(o.Object, "spec", "envScope"); scope != "" {
			return productionLabel(scope), nil
		}
		svc, _, _ := unstructured.NestedString(o.Object, "spec", "service")
		if svc == "" {
			return true, nil
		}
		s, err := g.kc.GetKusoService(ctx, ns, svc)
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return productionLabel(s.Labels[kube.LabelEnv]), nil
	}
	return false, nil
}

// productionSecret judges a write of a Secret workloads read, by what it is
// named after.
func (g *guard) productionSecret(ctx context.Context, ns string, sec *corev1.Secret) error {
	if !limited(ctx) || !mountable(sec.Name) {
		return nil
	}
	c := callerOf(ctx)
	owners, err := g.secretProjects(ctx, ns, sec)
	if err != nil {
		return fmt.Errorf("check what the change reaches: %w", err)
	}
	for _, project := range owners {
		if may := c.Production(ctx, project); may == auth.ProductionAny || may == auth.ProductionRevert {
			continue
		}
		if slices.Contains(kube.SharedSecretNames(project), sec.Name) {
			return c.refuseProduction(project)
		}
		for _, suffix := range []string{suffixConn, suffixExternal, suffixSecrets} {
			cr, ok := strings.CutSuffix(sec.Name, suffix)
			if !ok {
				continue
			}
			gvrs := []schema.GroupVersionResource{kube.GVRAddons}
			if suffix == suffixSecrets {
				gvrs = []schema.GroupVersionResource{kube.GVRServices, kube.GVREnvironments}
			}
			for _, gvr := range gvrs {
				o, err := g.dyn.Resource(gvr).Namespace(ns).Get(ctx, cr, metav1.GetOptions{})
				if apierrors.IsNotFound(err) {
					continue
				}
				if err != nil {
					return fmt.Errorf("check what the change reaches: %w", err)
				}
				if reaches, err := g.isProduction(ctx, gvr, ns, o); err != nil {
					return fmt.Errorf("check what the change reaches: %w", err)
				} else if reaches {
					return c.refuseProduction(project)
				}
			}
		}
	}
	return nil
}

func (c *Caller) refuseProduction(project string) error {
	r := &Refusal{Production: auth.ProductionRefusal(project, "kuso env-group create "+project+" staging")}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refusal == nil {
		c.refusal = r
	}
	return r
}
