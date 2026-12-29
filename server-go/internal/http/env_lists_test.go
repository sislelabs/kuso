package http

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// The token `kuso setup agent` makes (one project, non-production only)
// and a person limited to qa and staging read needs, cost and the bin with
// only their environments in them, and fix only those.
func TestEnvLimitedListsShowOnlyTheirEnvironments(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	admin := g.session(t, "padmin", nil)
	for _, cr := range []string{"alpha-web-production", "alpha-web-qa"} {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: cr + "-pod", Namespace: "kuso", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour)),
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", "app.kubernetes.io/instance": cr}}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}
		if _, err := g.cs.CoreV1().Pods("kuso").Create(t.Context(), p, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	binDelete(t, g, admin, "/api/projects/alpha/envs/alpha-worker-qa")
	binDelete(t, g, admin, "/api/projects/alpha/services/api")
	binDelete(t, g, admin, "/api/projects/alpha/addons/db?confirm=db")
	g.writes()

	agent := g.session(t, "padmin", &auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}, Environments: []string{auth.EnvNonProduction}})
	for name, tok := range map[string]string{"agent token": agent, "limited person": g.session(t, "member", nil)} {
		get := func(path string) string {
			t.Helper()
			w := call(g.r, tok, http.MethodGet, path, "")
			if w.Code != http.StatusOK {
				t.Fatalf("%s: GET %s: %d %s", name, path, w.Code, w.Body)
			}
			return w.Body.String()
		}

		var nv struct {
			Items []struct{ Project, Service, Env string }
		}
		if err := json.Unmarshal([]byte(get("/api/needs")), &nv); err != nil {
			t.Fatal(err)
		}
		var envs []string
		for _, it := range nv.Items {
			envs = append(envs, it.Env)
		}
		if strings.Join(envs, ",") != "qa" {
			t.Errorf("%s: needs about environments %v, want just qa", name, envs)
		}

		var pc struct {
			Services []struct {
				Service string
				Envs    []struct{ Env string }
			}
			Addons []struct{ Addon string }
		}
		if err := json.Unmarshal([]byte(get("/api/projects/alpha/cost")), &pc); err != nil {
			t.Fatal(err)
		}
		for _, s := range pc.Services {
			for _, e := range s.Envs {
				if e.Env != "qa" && e.Env != "staging" {
					t.Errorf("%s: cost shows %s/%s", name, s.Service, e.Env)
				}
			}
		}
		for _, a := range pc.Addons {
			if a.Addon == "db" || a.Addon == "db-dev" {
				t.Errorf("%s: cost shows production's addon %s", name, a.Addon)
			}
		}
		if body := get("/api/cost"); !strings.Contains(body, `"project":"alpha"`) {
			t.Errorf("%s: fleet cost %s", name, body)
		}

		for _, path := range []string{"/api/trash", "/api/projects/alpha/trash"} {
			body := get(path)
			if !strings.Contains(body, `"name":"alpha-worker-qa"`) || strings.Contains(body, `"name":"api"`) || strings.Contains(body, `"name":"db"`) {
				t.Errorf("%s: GET %s = %s, want only the qa environment", name, path, body)
			}
			// r9e:AC-2: the bin isn't called empty when it isn't.
			if h := call(g.r, tok, http.MethodGet, path, "").Header().Get("X-Kuso-Hidden"); h != "2" {
				t.Errorf("%s: GET %s hidden = %q, want 2 (api, db)", name, path, h)
			}
		}

		if w := call(g.r, tok, http.MethodPost, "/api/projects/alpha/fixes/restart", `{"target":"web","env":"qa","dryRun":true}`); w.Code != http.StatusOK {
			t.Errorf("%s: restart fix on qa: %d %s", name, w.Code, w.Body)
		}
		for _, body := range []string{`{"target":"web","env":"production","dryRun":true}`, `{"target":"web","dryRun":true}`} {
			if w := call(g.r, tok, http.MethodPost, "/api/projects/alpha/fixes/restart", body); w.Code != http.StatusForbidden {
				t.Errorf("%s: restart fix %s: %d %s", name, body, w.Code, w.Body)
			}
		}
		if w := call(g.r, tok, http.MethodPost, "/api/projects/alpha/fixes/grow-disk", `{"target":"db-qa","size":"50Gi","dryRun":true}`); w.Code != http.StatusForbidden {
			t.Errorf("%s: grow-disk fix: %d %s", name, w.Code, w.Body)
		}
	}
	if w := call(g.r, admin, http.MethodGet, "/api/trash", ""); !strings.Contains(w.Body.String(), `"name":"api"`) || !strings.Contains(w.Body.String(), `"name":"db"`) || w.Header().Get("X-Kuso-Hidden") != "" {
		t.Errorf("an unlimited admin's bin: %s %v", w.Body, w.Header())
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("dry runs and refusals changed the cluster: %v", wr)
	}
}
