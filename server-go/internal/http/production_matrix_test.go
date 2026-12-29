package http

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
)

// productionState is everything production runs with, read as the cluster
// would: objects by name, and the environment its pods get. Left out is what
// deploying changes: the image, and whether a sleeping service is up.
func productionState(t *testing.T, g *envScopeRig) map[string]string {
	t.Helper()
	ctx := context.Background()
	out := map[string]string{}
	put := func(key string, v any) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out[key] = string(raw)
	}
	isProd := func(l string) bool { return l == "" || l == "production" }
	uses := map[string]bool{}
	for _, e := range crs[kube.KusoEnvironment](t, g, kube.GVREnvironments) {
		if isProd(e.Labels[kube.LabelEnv]) {
			for _, f := range e.Spec.EnvFromSecrets {
				uses[f] = true
			}
		}
	}
	for _, gvr := range []schema.GroupVersionResource{kube.GVRProjects, kube.GVRServices, kube.GVREnvironments, kube.GVRAddons, kube.GVRCrons} {
		l, err := g.dyn.Resource(gvr).Namespace("kuso").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range l.Items {
			label := o.GetLabels()[kube.LabelEnv]
			if gvr == kube.GVRCrons {
				label, _ = o.Object["spec"].(map[string]any)["envScope"].(string)
			}
			if !isProd(label) && !(gvr == kube.GVRAddons && uses[o.GetName()+"-conn"]) {
				continue
			}
			sp := maps.Clone(o.Object["spec"].(map[string]any))
			for _, f := range []string{"image", "pendingImage", "replicaCount", "envScope"} {
				delete(sp, f)
			}
			if sp["sharedEnvKeys"] == nil || gvr == kube.GVRServices {
				delete(sp, "sharedEnvKeys") // its default is spelled out on the first use
			}
			put(gvr.Resource+" "+o.GetName(), []any{sp, o.GetLabels()[kube.LabelEnv], o.GetLabels()[kube.LabelProject]})
		}
	}
	secs, err := g.cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secs.Items {
		if uses[s.Name] || s.Name == "alpha-shared" || s.Name == "alpha-web-secrets" || s.Name == "alpha-db-conn" || strings.HasPrefix(s.Name, "alpha-ext") {
			put("secret "+s.Name, s.Data)
		}
	}
	for _, e := range crs[kube.KusoEnvironment](t, g, kube.GVREnvironments) {
		if !isProd(e.Labels[kube.LabelEnv]) {
			continue
		}
		env := map[string]string{}
		for _, f := range e.Spec.EnvFromSecrets {
			for _, s := range secs.Items {
				if s.Name == f {
					for k, v := range s.Data {
						env[k] = string(v)
					}
				}
			}
		}
		for _, v := range e.Spec.EnvVars {
			env[v.Name] = v.Value
			if ref, _ := v.ValueFrom["secretKeyRef"].(map[string]any); ref != nil {
				name, _ := ref["name"].(string)
				key, _ := ref["key"].(string)
				for _, s := range secs.Items {
					if s.Name == name {
						env[v.Name] = string(s.Data[key])
					}
				}
			}
		}
		put("pod "+e.Name, env)
	}
	nps, err := g.cs.NetworkingV1().NetworkPolicies("kuso").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nps.Items {
		put("netpol "+n.Name, n.Spec)
	}
	pvcs, err := g.cs.CoreV1().PersistentVolumeClaims("kuso").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pvcs.Items {
		put("pvc "+p.Name, p.Spec)
	}
	jobs, err := g.cs.BatchV1().Jobs("kuso").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs.Items {
		raw, _ := json.Marshal(j.Spec.Template)
		if strings.Contains(string(raw), "alpha-db-conn") {
			put("job on production "+j.Name, j.Spec.Template)
		}
	}
	return out
}

// productionDiff says what of before differs in after.
func productionDiff(before, after map[string]string) []string {
	var out []string
	for k, v := range after {
		if was, ok := before[k]; !ok {
			out = append(out, "new "+k+": "+v)
		} else if was != v {
			out = append(out, k+": "+was+"\n    -> "+v)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			out = append(out, "gone "+k)
		}
	}
	slices.Sort(out)
	return out
}

// Every field an editor can't change on production is seen by the oracle.
func TestProductionOracleSeesChanges(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	before := productionState(t, g)
	if len(before) < 10 {
		t.Fatalf("the oracle sees only %d objects", len(before))
	}
	tok := g.session(t, "padmin", nil)
	for _, c := range [][3]string{
		{"PUT", "services/web/env-vars/FOO", `{"value":"x"}`},
		{"POST", "services/web/secrets", `{"key":"NEW","value":"x"}`},
		{"PUT", "shared-secrets", `{"key":"NEW2","value":"x"}`},
		{"PATCH", "services/api", `{"port":9999}`},
		{"POST", "addons", `{"name":"cache","kind":"redis"}`},
		{"PATCH", "", `{"description":"x","baseDomain":"new.example.com"}`},
	} {
		w := call(g.r, tok, c[0], strings.TrimSuffix("/api/projects/alpha/"+c[1], "/"), c[2])
		after := productionState(t, g)
		if w.Code >= 300 || reflect.DeepEqual(before, after) {
			t.Errorf("%v: %d %s, seen %v", c, w.Code, w.Body, productionDiff(before, after))
		}
		before = after
	}
}
