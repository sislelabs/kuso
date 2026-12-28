package kube

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// objectServer answers discovery for the kinds the kusoenvironment chart
// looks up and serves the objects in objs, keyed by URL path.
func objectServer(t *testing.T, objs map[string]any) (kubeconfig string) {
	t.Helper()
	type res = map[string]any
	kinds := map[string]res{
		"apps/v1":        {"name": "deployments", "kind": "Deployment"},
		"autoscaling/v2": {"name": "horizontalpodautoscalers", "kind": "HorizontalPodAutoscaler"},
		"application.kuso.sislelabs.com/v1alpha1": {"name": "kusoenvironments", "kind": "KusoEnvironment"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch p := r.URL.Path; p {
		case "/version":
			write(res{"major": "1", "minor": "33", "gitVersion": "v1.33.0"})
		case "/api":
			write(res{"kind": "APIVersions", "versions": []string{"v1"}})
		case "/api/v1":
			write(res{"kind": "APIResourceList", "groupVersion": "v1", "resources": []res{}})
		case "/apis":
			var groups []res
			for gv := range kinds {
				g, v, _ := strings.Cut(gv, "/")
				ver := map[string]string{"groupVersion": gv, "version": v}
				groups = append(groups, res{"name": g, "versions": []any{ver}, "preferredVersion": ver})
			}
			write(res{"kind": "APIGroupList", "groups": groups})
		default:
			if k, ok := kinds[strings.TrimPrefix(p, "/apis/")]; ok {
				write(res{"kind": "APIResourceList", "groupVersion": strings.TrimPrefix(p, "/apis/"), "resources": []res{
					{"name": k["name"], "kind": k["kind"], "namespaced": true, "verbs": []string{"get", "list"}}}})
				return
			}
			if o, ok := objs[p]; ok {
				write(o)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			write(res{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
		}
	}))
	t.Cleanup(srv.Close)
	kubeconfig = filepath.Join(t.TempDir(), "kubeconfig")
	cfg := "apiVersion: v1\nkind: Config\nclusters: [{name: f, cluster: {server: \"" + srv.URL + "\"}}]\n" +
		"contexts: [{name: f, context: {cluster: f, user: f}}]\ncurrent-context: f\nusers: [{name: f, user: {token: x}}]\n"
	if err := os.WriteFile(kubeconfig, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return kubeconfig
}

// Leaving spec.replicas out after a release that had it makes helm null the
// field and the apiserver default it to 1, so turning autoscaling on dropped
// a service at five pods to one.
func TestKusoEnvironmentChart_AutoscalingKeepsLiveReplicas(t *testing.T) {
	t.Parallel()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not found on PATH")
	}
	const name, follow = "alpha-web-production", "kuso.sislelabs.com/replicas-follow-live"
	cases := []struct {
		name          string
		live          int // -1: no Deployment yet
		hpa, followed bool
		asleep        bool
		sets          string
		want          string // "" = field left out
	}{
		{"switched on at a fixed scale", 5, false, false, false, "replicaCount=5,autoscaling.minReplicas=5", "5"},
		{"switched on with a lower floor", 5, false, false, false, "replicaCount=1,autoscaling.minReplicas=1", "5"},
		{"switched on with a higher floor", 2, false, false, false, "replicaCount=4,autoscaling.minReplicas=4", "4"},
		{"first image after the pre-build hold", 0, false, false, false, "replicaCount=3,autoscaling.minReplicas=3", "3"},
		{"the HPA scaled since", 8, true, true, false, "replicaCount=5,autoscaling.minReplicas=5", "8"},
		{"going to sleep, pods not gone yet", 8, true, true, true, "replicaCount=0,autoscaling.minReplicas=1", "0"},
		{"woken, Deployment not raised yet", 0, true, true, false, "replicaCount=8,autoscaling.minReplicas=1", "8"},
		{"autoscaled before this chart", 6, true, false, false, "replicaCount=2,autoscaling.minReplicas=2", ""},
		{"no Deployment", -1, false, false, false, "replicaCount=2,autoscaling.minReplicas=2", ""},
		{"stopped", 6, true, true, false, "stopped=true,replicaCount=2,autoscaling.minReplicas=2", "0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			objs := map[string]any{}
			meta := func(ann map[string]string) map[string]any {
				return map[string]any{"name": name, "namespace": "kuso", "annotations": ann}
			}
			if tc.live >= 0 {
				ann := map[string]string{}
				if tc.followed {
					ann[follow] = "true"
				}
				objs["/apis/apps/v1/namespaces/kuso/deployments/"+name] = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
					"metadata": meta(ann), "spec": map[string]any{"replicas": tc.live}}
			}
			if tc.hpa {
				objs["/apis/autoscaling/v2/namespaces/kuso/horizontalpodautoscalers/"+name] = map[string]any{
					"apiVersion": "autoscaling/v2", "kind": "HorizontalPodAutoscaler", "metadata": meta(nil)}
			}
			crAnn := map[string]string{}
			if tc.asleep {
				crAnn["kuso.sislelabs.com/pre-sleep-replicas"] = "8"
			}
			objs["/apis/application.kuso.sislelabs.com/v1alpha1/namespaces/kuso/kusoenvironments/"+name] = map[string]any{
				"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoEnvironment", "metadata": meta(crAnn)}

			out, err := exec.Command(helm, "template", name, chartDir(t), "--dry-run=server", "--kubeconfig", objectServer(t, objs), "-n", "kuso",
				"--show-only", "templates/deployment.yaml", "--set", "project=alpha,service=web,image.repository=r/web,image.tag=a",
				"--set", "autoscaling.enabled=true,autoscaling.maxReplicas=10,autoscaling.targetCPUUtilizationPercentage=70,"+tc.sets).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			got := ""
			if m := regexp.MustCompile(`(?m)^  replicas: (\S+)$`).FindSubmatch(out); m != nil {
				got = string(m[1])
			}
			if got != tc.want {
				t.Errorf("replicas = %q, want %q", got, tc.want)
			}
			// The next render has to know the manifest holds the field.
			stopped := strings.Contains(tc.sets, "stopped")
			if marked := strings.Contains(string(out), follow); marked != (tc.want != "" && !stopped) {
				t.Errorf("%s rendered = %v with replicas %q", follow, marked, got)
			}
		})
	}
}

// helm-operator upgrades a release whenever its dry run differs from what is
// deployed. A client dry run answers every lookup with nothing, so a chart
// that looks something up would be upgraded every period.
func TestWatches_ChartsWithLookupUseServerDryRun(t *testing.T) {
	charts := filepath.Dir(chartDir(t))
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(charts), "watches.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var watches []struct {
		Kind         string `json:"kind"`
		Chart        string `json:"chart"`
		DryRunOption string `json:"dryRunOption"`
	}
	if err := yaml.Unmarshal(raw, &watches); err != nil {
		t.Fatal(err)
	}
	lookup := regexp.MustCompile(`\{\{[^}]*\blookup "`)
	for _, w := range watches {
		files, _ := filepath.Glob(filepath.Join(charts, filepath.Base(w.Chart), "templates", "*"))
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if lookup.Match(b) && w.DryRunOption != "server" {
				t.Errorf("%s: %s uses lookup, so its watch needs dryRunOption: server", w.Kind, filepath.Base(f))
			}
		}
	}
}
