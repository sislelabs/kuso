package http

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// seedCrons adds three crons of web: qajob runs as qa, qaprod runs as qa
// but mounts production's database, prodjob is production's.
func seedCrons(t *testing.T, g *envScopeRig) {
	t.Helper()
	seedCron(t, g, "alpha-web-qajob", "alpha-web", "qa", "alpha-db-qa-conn")
	seedCron(t, g, "alpha-web-qaprod", "alpha-web", "qa", "alpha-db-conn")
	seedCron(t, g, "alpha-web-prodjob", "alpha-web", "production", "alpha-db-conn")
}

// seedCron makes a cron of service, or of the project for "".
func seedCron(t *testing.T, g *envScopeRig, name, service, env, secret string) {
	t.Helper()
	spec := kube.KusoCronSpec{Project: "alpha", Service: service, Schedule: "@daily", Command: []string{"true"}, EnvScope: env, EnvFromSecrets: []string{secret}}
	if service == "" {
		spec.Kind, spec.Image = "command", &kube.KusoImage{Repository: "busybox", Tag: "1"}
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoCron{Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRCrons.GroupVersion().WithKind("KusoCron"))
	u.SetName(name)
	u.SetNamespace("kuso")
	u.SetLabels(map[string]string{kube.LabelProject: "alpha"})
	if err := g.dyn.Tracker().Create(kube.GVRCrons, u, "kuso"); err != nil {
		t.Fatal(err)
	}
}

// A token limited to qa reaches qa's crons, and no cron of production or
// that mounts what production does.
func TestEnvLimitedTokenOnCrons(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	seedCrons(t, g)
	tok := g.session(t, "padmin", &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}})
	for _, path := range []string{"/api/projects/alpha/crons", "/api/projects/alpha/services/web/crons"} {
		w := call(g.r, tok, http.MethodGet, path, "")
		var got []kube.KusoCron
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
		}
		var names []string
		for _, c := range got {
			names = append(names, c.Name)
		}
		slices.Sort(names)
		if want := []string{"alpha-web-qajob", "alpha-web-qaprod"}; !slices.Equal(names, want) {
			t.Errorf("GET %s lists %v, want %v", path, names, want)
		}
	}
	if w := call(g.r, tok, http.MethodGet, "/api/projects/alpha/services/web/crons/qajob", ""); w.Code != http.StatusOK {
		t.Errorf("GET qa's cron: %d %s", w.Code, w.Body)
	}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPatch, "/api/projects/alpha/services/web/crons/qajob", `{"schedule":"@hourly"}`},
		{http.MethodGet, "/api/projects/alpha/services/web/crons/qajob/runs", ""},
		{http.MethodGet, "/api/projects/alpha/crons/web-qajob/runs", ""},
	} {
		if w := call(g.r, tok, c.method, c.path, c.body); w.Code != http.StatusOK {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/projects/alpha/services/web/crons/prodjob", ""},
		{http.MethodPatch, "/api/projects/alpha/services/web/crons/prodjob", `{"schedule":"@hourly"}`},
		{http.MethodPatch, "/api/projects/alpha/services/web/crons/qaprod", `{"schedule":"@hourly"}`},
		{http.MethodDelete, "/api/projects/alpha/services/web/crons/qaprod", ""},
		{http.MethodPost, "/api/projects/alpha/services/web/crons/prodjob/run", ""},
		{http.MethodGet, "/api/projects/alpha/crons/nightly/runs", ""},
		{http.MethodDelete, "/api/projects/alpha/crons/nightly", ""},
		{http.MethodPost, "/api/projects/alpha/services/web/crons", `{"name":"x","schedule":"@daily","command":["true"]}`},
	} {
		if w := call(g.r, tok, c.method, c.path, c.body); w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d %s, want 403", c.method, c.path, w.Code, w.Body)
		}
	}
	// Past the scope: the project route refuses a service cron itself.
	if w := call(g.r, tok, http.MethodPatch, "/api/projects/alpha/crons/web-qajob", `{"schedule":"@daily"}`); w.Code != http.StatusBadRequest {
		t.Errorf("PATCH qa's cron by the project route: %d %s", w.Code, w.Body)
	}
	if got := g.cr(t, kube.GVRCrons, "alpha-web-qaprod"); !got.exists {
		t.Error("a refused delete removed the cron")
	}
	if w := call(g.r, tok, http.MethodDelete, "/api/projects/alpha/services/web/crons/qajob", ""); w.Code != http.StatusNoContent {
		t.Errorf("DELETE qa's cron: %d %s", w.Code, w.Body)
	}
}
