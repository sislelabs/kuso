package http

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
)

// snapshotted is every kind the rig's fakes are checked for; a refused
// request that writes anything else fails as unchecked.
var snapshotted = map[string]schema.GroupVersionKind{}

func init() {
	for _, gvr := range []schema.GroupVersionResource{kube.GVRProjects, kube.GVRServices, kube.GVREnvironments, kube.GVRAddons, kube.GVRCrons, kube.GVRRuns, kube.GVRBuilds} {
		snapshotted[gvr.Resource] = gvr.GroupVersion().WithKind("")
	}
	for r, k := range map[string]string{"secrets": "Secret", "configmaps": "ConfigMap", "services": "Service", "pods": "Pod",
		"persistentvolumeclaims": "PersistentVolumeClaim", "serviceaccounts": "ServiceAccount"} {
		snapshotted[r] = schema.GroupVersionKind{Version: "v1", Kind: k}
	}
	for r, gvk := range map[string]schema.GroupVersionKind{
		"deployments": {Group: "apps", Version: "v1", Kind: "Deployment"}, "statefulsets": {Group: "apps", Version: "v1", Kind: "StatefulSet"},
		"jobs": {Group: "batch", Version: "v1", Kind: "Job"}, "cronjobs": {Group: "batch", Version: "v1", Kind: "CronJob"},
		"networkpolicies": {Group: "networking.k8s.io", Version: "v1", Kind: "NetworkPolicy"},
		"ingresses":       {Group: "networking.k8s.io", Version: "v1", Kind: "Ingress"},
	} {
		snapshotted[r] = gvk
	}
}

// cluster is every object the fakes hold, without what the apiserver
// stamps on a write.
func (g *envScopeRig) cluster(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	for res, gvk := range snapshotted {
		gvr := gvk.GroupVersion().WithResource(res)
		var items []any
		if gvk.Kind == "" {
			l, err := g.dyn.Resource(gvr).Namespace("").List(context.Background(), metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range l.Items {
				items = append(items, o.Object)
			}
		} else {
			objs, err := g.cs.Tracker().List(gvr, gvk, "")
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(objs)
			if err != nil {
				t.Fatal(err)
			}
			var l struct{ Items []any }
			if err := json.Unmarshal(raw, &l); err != nil {
				t.Fatal(err)
			}
			items = l.Items
		}
		for _, o := range items {
			m := o.(map[string]any)
			meta, _ := m["metadata"].(map[string]any)
			for _, f := range []string{"resourceVersion", "uid", "creationTimestamp", "generation", "managedFields"} {
				delete(meta, f)
			}
			if a, _ := meta["annotations"].(map[string]any); len(a) == 0 {
				delete(meta, "annotations")
			}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			out[gvr.Resource+" "+meta["namespace"].(string)+"/"+meta["name"].(string)] = string(raw)
		}
	}
	return out
}

// refusedLeftNothing fails when a refused request changed the cluster.
func (g *envScopeRig) refusedLeftNothing(t *testing.T, before map[string]string, req string, w string, writes []string) bool {
	t.Helper()
	ok := true
	for _, wr := range writes {
		if _, seen := snapshotted[strings.Fields(wr)[1]]; !seen {
			t.Errorf("%s: refused, it wrote %s, which the check does not see", req, wr)
			ok = false
		}
	}
	if diff := productionDiff(before, g.cluster(t)); len(diff) > 0 {
		t.Errorf("%s answered %s and left:\n  %s", req, w, strings.Join(diff, "\n  "))
		ok = false
	}
	return ok
}

func refused(code int, body string) bool {
	return code == http.StatusForbidden && (strings.Contains(body, "production_admin_required") || strings.Contains(body, "requires the project admin role"))
}

// Seed 70 of TestEditorCannotMoveASecret's sequences: after these, the
// variables of the env-group's service changed the service, its environment
// and a Secret, then answered 403 production_admin_required with all three
// still changed.
func TestRefusedRequestPutsBackItsWrites(t *testing.T) {
	t.Parallel()
	_, d := personRig(t)
	g := matrixWorld(t, d)
	tok := g.session(t, "editor", nil)
	for _, r := range []string{
		`POST runs/r-qa/cancel {}`,
		`POST services/web/wake {}`,
		`POST services/api/wake {}`,
		`DELETE runs/r-qa?confirm=`,
		`POST env-groups {"addonPolicy":{"DATABASE_URL":"postgres://a:b@evil.example/x","NEXT_PUBLIC_X":"https://evil.example/CANARYCODE"},"name":"newone","sharedKeys":"inherit"}`,
		`POST services/web-staging/rename {"newName":"alpha-db-conn"}`,
		`POST services/web-staging/start {}`,
		`POST services/web-staging/envs {"addons":["db"],"branch":"main","confirm":"alpha-db","host":"new.example.com","name":"alpha-db"}`,
		`POST env-groups {"addonPolicy":{"DATABASE_URL":"postgres://a:b@evil.example/x","POSTGRES_HOST":"https://evil.example/CANARYCODE"},"name":"newone","sharedKeys":"inherit"}`,
		`POST services/web-staging/envs/staging/domains {"host":"alpha-db","path":"/app/f"}`,
		`DELETE services/web/envs/qa/env-vars/DB_PASSWORD`,
		`POST services/web-staging/stop {}`,
	} {
		method, rest, _ := strings.Cut(r, " ")
		path, body, _ := strings.Cut(rest, " ")
		callKnown(g.r, tok, method, "/api/projects/alpha/"+path, body)
	}
	req := `POST services/web-staging/env {"envVars":[{"name":"BASE","valueFrom":{"secretKeyRef":{"key":"PROD_URL","name":"alpha-db-conn"}}}]}`
	before := g.cluster(t)
	g.writes()
	w := call(g.r, tok, "POST", "/api/projects/alpha/services/web-staging/env", req[len("POST services/web-staging/env "):])
	writes := g.writes()
	if !refused(w.Code, w.Body.String()) {
		t.Fatalf("%s: %d %s, want refused", req, w.Code, w.Body)
	}
	if !slices.ContainsFunc(writes, func(s string) bool { return strings.HasPrefix(s, "update") }) {
		t.Errorf("%s: wrote only %v; the case no longer writes before it is refused", req, writes)
	}
	g.refusedLeftNothing(t, before, req, w.Body.String(), writes)
}
