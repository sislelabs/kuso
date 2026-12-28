package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// An image service has no branch and no builds; a never-deployed env isn't
// "sleeping"; and the build an env serves is named even when a newer one
// exists (after a rollback).
func TestStatusImageServiceAndServingBuild(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/projects/shop":
			_, _ = w.Write([]byte(`{"project":{"metadata":{"name":"shop"}},
"services":[{"metadata":{"name":"shop-web"},"spec":{"runtime":"dockerfile","port":8080}},
            {"metadata":{"name":"shop-img"},"spec":{"runtime":"image","port":80}}],
"environments":[
 {"metadata":{"name":"shop-web-production"},"spec":{"service":"shop-web","kind":"production","branch":"main","image":{"tag":"aaa"}},"status":{"phase":"ready","state":"live"}},
 {"metadata":{"name":"shop-img-production"},"spec":{"service":"shop-img","kind":"production","branch":"main"},"status":{"phase":"sleeping","state":"no_image"}}]}`))
		case "/api/projects/shop/services/web/builds":
			_, _ = w.Write([]byte(`[{"id":"web-new","status":"succeeded","imageTag":"bbb","createdAt":"2026-12-02T00:00:00Z"},
{"id":"web-old","status":"succeeded","imageTag":"aaa","createdAt":"2026-12-01T00:00:00Z"}]`))
		case "/api/projects/shop/services/img/builds":
			t.Error("listed builds of an image service")
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()
	old := api
	defer func() { api = old }()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")

	out := captureStdout(t, func() {
		if _, err := runRoot(t, "status", "shop"); err != nil {
			t.Error(err)
		}
	})
	img := out[strings.Index(out, "service img"):strings.Index(out, "service web")]
	if strings.Contains(img, "branch") || strings.Contains(img, "last build") {
		t.Errorf("image service shows a branch or build:\n%s", img)
	}
	if !strings.Contains(img, "not-deployed") || strings.Contains(img, "sleeping") {
		t.Errorf("never-deployed env:\n%s", img)
	}
	if !strings.Contains(out, "serving build web-old") {
		t.Errorf("serving build not named:\n%s", out)
	}
}

// A build whose pods crash isn't the one serving.
func TestEnvBuildLines(t *testing.T) {
	builds := []statusBuild{{ID: "new", ImageTag: "bbb", ServingEnvs: []string{"staging"}}, {ID: "old", ImageTag: "aaa", ServingEnvs: []string{"production"}}}
	for state, want := range map[string]string{
		"running":         "serving build new",
		"sleeping":        "serving build new",
		"rollout_failing": "deployed build new (not serving); serving build old",
		"deploying":       "deploying build new; serving build old",
	} {
		if got := strings.Join(envBuildLines(builds, "production", "bbb", state), "; "); got != want {
			t.Errorf("%s: %q, want %q", state, got, want)
		}
	}
}
