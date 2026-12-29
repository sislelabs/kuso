package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

func (g *envScopeRig) service(t *testing.T, name string) *kube.KusoService {
	t.Helper()
	u, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var s kube.KusoService
	if err := kube.Decode(u, &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

// The project builds from github.com/acme/a. An instance admin let web read
// acme/private on another host; no route may turn that into a repo of the
// same name on github.com, which kuso's own token would read.
func TestPrivateSubmoduleStaysOnItsHost(t *testing.T) {
	const (
		web       = "/api/projects/alpha/services/web"
		elsewhere = `{"repo":{"url":"https://gitlab.example/acme/web"},"privateSubmodules":["acme/private"]}`
		onGithub  = `{"repo":{"url":"https://github.com/acme/a"},"privateSubmodules":["acme/private"]}`
		move      = `{"repo":{"url":"https://github.com/acme/a"}}`
	)
	type rig struct {
		*envScopeRig
		db                   *db.DB
		owner, admin, editor string
	}
	ok := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		if w.Code >= 300 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	revision := func(t *testing.T, g rig) string {
		t.Helper()
		var revs []struct{ ID string }
		if err := json.Unmarshal(call(g.r, g.owner, http.MethodGet, "/api/projects/alpha/revisions/service/web", "").Body.Bytes(), &revs); err != nil || len(revs) == 0 {
			t.Fatalf("no revision: %v", err)
		}
		return revs[0].ID
	}
	for name, write := range map[string]func(*testing.T, rig) *httptest.ResponseRecorder{
		"patch": func(t *testing.T, g rig) *httptest.ResponseRecorder {
			return call(g.r, g.admin, http.MethodPatch, web, onGithub)
		},
		"patch, the list first": func(t *testing.T, g rig) *httptest.ResponseRecorder {
			ok(t, call(g.r, g.admin, http.MethodPatch, web, `{"privateSubmodules":["/acme/private.git"]}`))
			ok(t, call(g.r, g.admin, http.MethodPatch, web, move))
			return call(g.r, g.admin, http.MethodPatch, web, `{"privateSubmodules":["acme/private"]}`)
		},
		"changes": func(t *testing.T, g rig) *httptest.ResponseRecorder {
			return call(g.r, g.admin, http.MethodPost, web+"/changes", `{"patch":`+onGithub+`}`)
		},
		"changes, the list alone": func(t *testing.T, g rig) *httptest.ResponseRecorder {
			return call(g.r, g.admin, http.MethodPost, web+"/changes", `{"patch":{"privateSubmodules":["acme/other"]}}`)
		},
		"revision undo": func(t *testing.T, g rig) *httptest.ResponseRecorder {
			ok(t, call(g.r, g.owner, http.MethodPatch, web, onGithub))
			ok(t, call(g.r, g.owner, http.MethodPatch, web, elsewhere))
			return call(g.r, g.admin, http.MethodPost, "/api/projects/alpha/revisions/"+revision(t, g)+"/revert?mode=undo", "")
		},
		"revision revert": func(t *testing.T, g rig) *httptest.ResponseRecorder {
			ok(t, call(g.r, g.owner, http.MethodPatch, web, onGithub))
			id := revision(t, g)
			ok(t, call(g.r, g.owner, http.MethodPatch, web, elsewhere))
			return call(g.r, g.admin, http.MethodPost, "/api/projects/alpha/revisions/"+id+"/revert", "")
		},
		"change request": func(t *testing.T, g rig) *httptest.ResponseRecorder {
			g.writes()
			cr := propose(t, g.envScopeRig, g.editor, http.MethodPatch, web+"?propose=1", onGithub)
			return call(g.r, g.admin, http.MethodPost, "/api/change-requests/"+cr.ID+"/approve", "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, d, _ := binRig(t)
			if _, err := d.ExecContext(t.Context(), `TRUNCATE "Revision"`); err != nil {
				t.Fatal(err)
			}
			g := rig{e, d, e.session(t, "owner", nil), e.session(t, "padmin", nil), e.session(t, "editor", nil)}
			ok(t, call(g.r, g.owner, http.MethodPatch, web, elsewhere))
			w := write(t, g)
			if w.Code < 300 || !strings.Contains(w.Body.String(), "isn't used by project alpha yet") {
				t.Errorf("answered %d %s", w.Code, w.Body)
			}
			got := g.service(t, "alpha-web").Spec.Repo
			for _, r := range got.PrivateSubmodules {
				if strings.HasSuffix(r, "acme/other") || strings.HasSuffix(r, "acme/private") && strings.Contains(got.URL, "github.com") {
					t.Errorf("builds of %s may read %s", got.URL, r)
				}
			}
		})
	}
}

// What was allowed stays through writes that keep the host and owner, and
// goes when the repo moves elsewhere, whichever route moves it.
func TestPrivateSubmodulesFollowTheRepo(t *testing.T) {
	const web = "/api/projects/alpha/services/web"
	for name, c := range map[string]struct {
		method, path, body string
		keeps              bool
	}{
		"same owner":  {http.MethodPatch, web, `{"repo":{"url":"https://github.com/acme/a","branch":"next"},"privateSubmodules":["acme/private"]}`, true},
		"another key": {http.MethodPatch, web, `{"port":9090}`, true},
		"other host":  {http.MethodPatch, web, `{"repo":{"url":"https://gitlab.example/acme/api"}}`, false},
		"kuso.yml":    {http.MethodPost, "/api/projects/alpha/apply", "project: alpha\nservices:\n  - name: web\n    repo: https://gitlab.example/acme/api\n    port: 8080\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			g, _ := personRig(t)
			owner, admin := g.session(t, "owner", nil), g.session(t, "padmin", nil)
			g.patchCR(t, "service", "alpha-api", func(sp map[string]any) {
				sp["repo"] = map[string]any{"url": "https://gitlab.example/acme/api"}
			})
			if w := call(g.r, owner, http.MethodPatch, web, `{"repo":{"url":"https://github.com/acme/a"},"privateSubmodules":["acme/private"]}`); w.Code >= 300 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if w := call(g.r, admin, c.method, c.path, c.body); w.Code >= 300 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if got := g.service(t, "alpha-web").Spec.Repo; (len(got.PrivateSubmodules) == 1) != c.keeps {
				t.Errorf("%s with %v", got.URL, got.PrivateSubmodules)
			}
		})
	}
}
