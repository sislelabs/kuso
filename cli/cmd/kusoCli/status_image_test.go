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
