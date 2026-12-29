package secretflow

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// The production rule (auth/production.go) for the writes themselves, behind
// the routes: a request that may not change production can't write what
// production runs with, whichever route or service the write came from.

// servingFields are what deploying, rolling back and waking change. waitScript
// is a version number kuso-server writes along with a new image.
var servingFields = map[schema.GroupVersionResource][]string{
	kube.GVREnvironments: {"image", "pendingImage", "replicaCount", "sleep", "waitScript"},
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
		takes, err := g.takesProductionHost(ctx, gvr, ns, project, cur, next)
		if err != nil {
			return fmt.Errorf("check what the change reaches: %w", err)
		}
		if takes {
			return c.refuseProduction(project)
		}
		reads, err := g.readsProductionConn(ctx, gvr, ns, project, cur, next)
		if err != nil {
			return fmt.Errorf("check what the change reaches: %w", err)
		}
		if reads {
			return c.refuseProduction(project)
		}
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

// takesProductionHost reports a write that gives another environment a host,
// or a path of one, that production serves: the environments of one project
// may split a host between them.
func (g *guard) takesProductionHost(ctx context.Context, gvr schema.GroupVersionResource, ns, project string, cur, next *unstructured.Unstructured) (bool, error) {
	if next == nil || gvr != kube.GVREnvironments && gvr != kube.GVRServices {
		return false, nil
	}
	before, err := servedHosts(gvr, cur)
	if err != nil {
		return false, err
	}
	after, err := servedHosts(gvr, next)
	if err != nil {
		return false, err
	}
	for h, route := range after {
		if was, ok := before[h]; ok && was == route {
			delete(after, h)
		}
	}
	if len(after) == 0 {
		return false, nil
	}
	envs, err := g.kc.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return false, err
	}
	for i := range envs {
		if envs[i].Spec.Project != project || !productionLabel(envs[i].Labels[kube.LabelEnv]) {
			continue
		}
		o, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&envs[i])
		if err != nil {
			return false, err
		}
		held, err := servedHosts(kube.GVREnvironments, &unstructured.Unstructured{Object: o})
		if err != nil {
			return false, err
		}
		for h := range after {
			if _, ok := held[h]; ok {
				return true, nil
			}
			// A host of its own takes precedence over a wildcard. The default
			// host is kuso's choice.
			if def, _, _ := unstructured.NestedString(next.Object, "spec", "host"); h != strings.ToLower(def) && slices.ContainsFunc(envs[i].Spec.WildcardDomains, func(w kube.KusoWildcardDomain) bool {
				return projects.WildcardCovers(strings.ToLower(w.Host), h)
			}) {
				return true, nil
			}
		}
	}
	return false, nil
}

// readsProductionConn reports a write that gives another environment a
// variable read from, or a mount of, the Secret of an addon production uses,
// of the project's own addons, or of an external one, which it didn't read
// before: subscribing it to that addon is refused the same (ISO-R6-1).
func (g *guard) readsProductionConn(ctx context.Context, gvr schema.GroupVersionResource, ns, project string, cur, next *unstructured.Unstructured) (bool, error) {
	if next == nil || gvr != kube.GVREnvironments && gvr != kube.GVRServices {
		return false, nil
	}
	if gvr == kube.GVREnvironments {
		cur, next = kube.UnfilteredEnv(cur), kube.UnfilteredEnv(next)
	}
	had := map[string]bool{}
	if cur != nil {
		from, _, _ := unstructured.NestedStringSlice(cur.Object, "spec", "envFromSecrets")
		for _, n := range from {
			had[n] = true
		}
		for name, secret := range secretRefs(cur) {
			had[name+"="+secret] = true
		}
	}
	if gvr == kube.GVRServices {
		// A service's variables reach its environments, which judge by what
		// they read.
		envs, err := g.kc.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
		if err != nil {
			return false, err
		}
		for i := range envs {
			if envs[i].Spec.Service != next.GetName() {
				continue
			}
			for _, n := range envs[i].Spec.EnvFromSecrets {
				had[n] = true
			}
			for _, v := range envs[i].Spec.EnvVars {
				if secret, _, _ := unstructured.NestedString(v.ValueFrom, "secretKeyRef", "name"); secret != "" {
					had[v.Name+"="+secret] = true
				}
			}
		}
	}
	fresh := map[string]bool{}
	// A new env's mounts are judged when it's created (requireNewEnv). An
	// object that was mount-all (no subscribedAddons) in the live state and
	// stays so already had every project addon by design, so a refresh
	// re-adding them grants nothing new. Dropping the list is judged.
	if cur != nil && !(mountsAll(cur) && mountsAll(next)) {
		from, _, _ := unstructured.NestedStringSlice(next.Object, "spec", "envFromSecrets")
		for _, n := range from {
			if !had[n] {
				fresh[n] = true
			}
		}
	}
	for name, secret := range secretRefs(next) {
		if !had[secret] && !had[name+"="+secret] {
			fresh[secret] = true
		}
	}
	if len(fresh) == 0 {
		return false, nil
	}
	list, err := g.kc.ListKusoAddonsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return false, err
	}
	var uses map[string]bool
	if c := callerOf(ctx); c.ProductionAddons != nil {
		if uses, err = c.ProductionAddons(ctx, project); err != nil {
			return false, err
		}
	}
	for i := range list {
		a := &list[i]
		if a.Spec.Project != project || !(a.Labels[kube.LabelEnv] == "" || uses[a.Name] || external(a)) {
			continue
		}
		if fresh[a.Name+suffixConn] || fresh[a.Name+suffixExternal] {
			return true, nil
		}
	}
	return false, nil
}

// secretRefs maps each variable of o's spec.envVars read from a Secret to
// that Secret.
func secretRefs(o *unstructured.Unstructured) map[string]string {
	out := map[string]string{}
	vars, _, _ := unstructured.NestedSlice(o.Object, "spec", "envVars")
	for _, v := range vars {
		m, _ := v.(map[string]any)
		name, _ := m["name"].(string)
		if secret, _, _ := unstructured.NestedString(m, "valueFrom", "secretKeyRef", "name"); secret != "" {
			out[name] = secret
		}
	}
	return out
}

// servedHosts is each host o serves, with its routing rules.
func servedHosts(gvr schema.GroupVersionResource, o *unstructured.Unstructured) (map[string]string, error) {
	out := map[string]string{}
	if o == nil {
		return out, nil
	}
	put := func(host string, rules any) error {
		raw, err := json.Marshal(rules)
		if host != "" {
			out[strings.ToLower(host)] = string(raw)
		}
		return err
	}
	if gvr == kube.GVRServices {
		_, s, err := decode2[kube.KusoService](nil, o)
		if err != nil {
			return nil, err
		}
		for _, d := range s.Spec.Domains {
			if err := put(d.Host, d); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	_, e, err := decode2[kube.KusoEnvironment](nil, o)
	if err != nil {
		return nil, err
	}
	hosts := append([]string{e.Spec.Host}, e.Spec.AdditionalHosts...)
	for _, w := range e.Spec.WildcardDomains {
		hosts = append(hosts, w.Host)
	}
	for _, h := range hosts {
		var rules any
		for _, r := range e.Spec.DomainRoutes {
			if strings.EqualFold(r.Host, h) {
				rules = r
			}
		}
		if err := put(h, rules); err != nil {
			return nil, err
		}
	}
	return out, nil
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
	case kube.GVRProjects, kube.GVREnvironments, kube.GVRServices:
		return productionLabel(label), nil
	case kube.GVRAddons:
		c := callerOf(ctx)
		if productionLabel(label) || c.ProductionAddons == nil {
			return productionLabel(label), nil
		}
		project, _, _ := unstructured.NestedString(o.Object, "spec", "project")
		uses, err := c.ProductionAddons(ctx, project)
		return uses[o.GetName()], err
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
	case kube.GVRRuns:
		if mode, _, _ := unstructured.NestedString(o.Object, "spec", "mode"); mode != kube.RunModeSandbox {
			return false, nil
		}
		data, _, _ := unstructured.NestedBool(o.Object, "spec", "sandbox", "productionData")
		return data || productionLabel(o.GetAnnotations()[annRunEnvLabel]), nil
	}
	return false, nil
}

// annRunEnvLabel is runs.AnnRunEnvLabel: the environment a run or sandbox
// runs as.
const annRunEnvLabel = "kuso.sislelabs.com/run-env-label"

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
	return c.refused(&Refusal{Production: auth.ProductionRefusal(project, "kuso env-group create "+project+" staging")})
}

// mountsAll reports an env or service with no subscribedAddons list.
func mountsAll(u *unstructured.Unstructured) bool {
	v, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "subscribedAddons")
	return v == nil
}
