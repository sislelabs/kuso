package addons

import (
	"encoding/json"
	"kuso/server/internal/testsh"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeAPIServer answers just enough of the kube API for `helm template
// --dry-run=server`: discovery, empty lists, 404 for every named object
// except the StatefulSets given (name → postgres container image) and their
// conn Secrets.
func fakeAPIServer(t *testing.T, ns string, statefulSets map[string]string) string {
	t.Helper()
	res := func(name, kind string, namespaced bool) map[string]any {
		return map[string]any{"name": name, "kind": kind, "namespaced": namespaced,
			"verbs": []string{"get", "list", "create", "update", "patch", "delete"}}
	}
	groups := map[string][]map[string]any{
		"/api/v1": {res("secrets", "Secret", true), res("services", "Service", true),
			res("configmaps", "ConfigMap", true), res("persistentvolumeclaims", "PersistentVolumeClaim", true),
			res("namespaces", "Namespace", false)},
		"/apis/apps/v1":              {res("statefulsets", "StatefulSet", true), res("deployments", "Deployment", true)},
		"/apis/batch/v1":             {res("cronjobs", "CronJob", true), res("jobs", "Job", true)},
		"/apis/networking.k8s.io/v1": {res("networkpolicies", "NetworkPolicy", true)},
		"/apis/policy/v1":            {res("poddisruptionbudgets", "PodDisruptionBudget", true)},
	}
	plurals := map[string]bool{}
	for _, rs := range groups {
		for _, r := range rs {
			plurals[r["name"].(string)] = true
		}
	}
	write := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/version":
			write(w, 200, map[string]string{"major": "1", "minor": "33", "gitVersion": "v1.33.0"})
			return
		case p == "/api":
			write(w, 200, map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
			return
		case p == "/apis":
			var gs []map[string]any
			for gv := range groups {
				if gv == "/api/v1" {
					continue
				}
				v := strings.TrimPrefix(gv, "/apis/")
				g, ver, _ := strings.Cut(v, "/")
				gs = append(gs, map[string]any{"name": g, "versions": []map[string]string{{"groupVersion": v, "version": ver}},
					"preferredVersion": map[string]string{"groupVersion": v, "version": ver}})
			}
			write(w, 200, map[string]any{"kind": "APIGroupList", "groups": gs})
			return
		}
		if rs, ok := groups[p]; ok {
			write(w, 200, map[string]any{"kind": "APIResourceList", "groupVersion": strings.TrimPrefix(strings.TrimPrefix(p, "/apis/"), "/api/"), "resources": rs})
			return
		}
		prefix := "/apis/apps/v1/namespaces/" + ns + "/statefulsets/"
		if name, ok := strings.CutPrefix(p, prefix); ok {
			if image, ok := statefulSets[name]; ok {
				write(w, 200, map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet",
					"metadata": map[string]any{"name": name, "namespace": ns},
					"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
						"containers": []map[string]any{{"name": "postgres", "image": image}}}}}})
				return
			}
		}
		// An initialised StatefulSet needs its conn Secret, or the chart refuses to render.
		if name, ok := strings.CutPrefix(p, "/api/v1/namespaces/"+ns+"/secrets/"); ok {
			if _, ok := statefulSets[strings.TrimSuffix(name, "-conn")]; ok && strings.HasSuffix(name, "-conn") {
				write(w, 200, map[string]any{"apiVersion": "v1", "kind": "Secret",
					"metadata": map[string]any{"name": name, "namespace": ns},
					"data":     map[string]string{"POSTGRES_PASSWORD": "cHc="}})
				return
			}
		}
		if r.Method == http.MethodGet && plurals[p[strings.LastIndex(p, "/")+1:]] {
			write(w, 200, map[string]any{"kind": "List", "apiVersion": "v1", "metadata": map[string]any{}, "items": []any{}})
			return
		}
		write(w, 404, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
	}))
	t.Cleanup(srv.Close)
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	cfg := "apiVersion: v1\nkind: Config\nclusters:\n- name: fake\n  cluster:\n    server: " + srv.URL +
		"\ncontexts:\n- name: fake\n  context:\n    cluster: fake\n    user: fake\ncurrent-context: fake\nusers:\n- name: fake\n  user:\n    token: x\n"
	if err := os.WriteFile(kubeconfig, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return kubeconfig
}

// An upgrade must not move a postgis addon that v0.53.1 rendered as plain
// postgres onto the amd64-only postgis image: its PVC may live on arm64.
func TestPostgisLegacyKeepsImageAndArch(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not found on PATH")
	}
	const ns = "kuso"
	cases := []struct {
		name, values, existing string
		wantImage              string
		wantPin                bool
	}{
		{"new postgis addon", "variant=postgis", "", `image: "postgis/postgis:16-3.6"`, true},
		{"existing postgis addon on plain postgres", "variant=postgis", "postgres:16", `image: "postgres:16"`, false},
		{"existing postgis addon on postgis image", "variant=postgis", "postgis/postgis:16-3.6", `image: "postgis/postgis:16-3.6"`, true},
		{"plain postgres addon", "", "postgres:16", `image: "postgres:16"`, false},
		{"pgvector addon", "variant=pgvector", "", `image: "pgvector/pgvector:pg16"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sts := map[string]string{}
			if tc.existing != "" {
				sts["p-db"] = tc.existing
			}
			kubeconfig := fakeAPIServer(t, ns, sts)
			set := "project=p,kind=postgres,version=16"
			if tc.values != "" {
				set += "," + tc.values
			}
			out, err := exec.Command(helm, "template", "p-db", "../../../operator/helm-charts/kusoaddon",
				"--dry-run=server", "--kubeconfig", kubeconfig, "-n", ns,
				"--show-only", "templates/postgres.yaml", "--set", set).CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if !strings.Contains(string(out), tc.wantImage) {
				t.Errorf("want %s in\n%s", tc.wantImage, grepLines(string(out), "image:"))
			}
			if got := strings.Contains(string(out), "kubernetes.io/arch: amd64"); got != tc.wantPin {
				t.Errorf("amd64 node selector: got %v, want %v", got, tc.wantPin)
			}
		})
	}
}

func grepLines(s, sub string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
