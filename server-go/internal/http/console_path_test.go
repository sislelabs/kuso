package http

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
)

type recordedURLs struct{ urls []string }

func (c *recordedURLs) RoundTrip(r *http.Request) (*http.Response, error) {
	c.urls = append(c.urls, r.URL.String())
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
}

// RabbitMQ names its default vhost %2F in the URL.
func TestConsoleKeepsEncodedSlash(t *testing.T) {
	g, _, _ := binRig(t)
	u, err := g.dyn.Resource(kube.GVRAddons).Namespace("kuso").Get(t.Context(), "alpha-db", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(u.Object, "rabbitmq", "spec", "kind")
	_ = unstructured.SetNestedField(u.Object, true, "spec", "webUI", "enabled")
	if _, err := g.dyn.Resource(kube.GVRAddons).Namespace("kuso").Update(t.Context(), u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	rt := &recordedURLs{}
	old := http.DefaultTransport
	http.DefaultTransport = rt
	defer func() { http.DefaultTransport = old }()
	for _, path := range []string{"/api/queues/%2F/orders", "/api/queues/a/b", "/"} {
		rt.urls = nil
		w := call(g.r, g.session(t, "viewer", nil), http.MethodGet, "/api/projects/alpha/addons/db/webui"+path, "")
		if len(rt.urls) != 1 {
			t.Fatalf("%s: %d %s, upstream got %v", path, w.Code, w.Body, rt.urls)
		}
		if got, _ := url.Parse(rt.urls[0]); got.EscapedPath() != path {
			t.Errorf("upstream got %s, want %s", got.EscapedPath(), path)
		}
	}
}

// A service whose name reads like a console is refused as any other.
func TestRefusalReachesServiceNamedLikeAConsole(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	for _, c := range []struct {
		gvr      schema.GroupVersionResource
		from, to string
	}{
		{kube.GVRServices, "alpha-web-staging", "alpha-webui"},
		{kube.GVREnvironments, "alpha-web-staging-production", "alpha-webui-production"},
	} {
		u, err := g.dyn.Resource(c.gvr).Namespace("kuso").Get(t.Context(), c.from, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		u.SetName(c.to)
		u.SetResourceVersion("")
		if c.gvr == kube.GVREnvironments {
			l := u.GetLabels()
			l[kube.LabelService] = "webui"
			u.SetLabels(l)
			_ = unstructured.SetNestedField(u.Object, "alpha-webui", "spec", "service")
		}
		if err := g.dyn.Tracker().Create(c.gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	w := call(g.r, g.session(t, "editor", nil), http.MethodPost, "/api/projects/alpha/services/webui/changes", `{"envSet":[{"name":"BASE","value":"${{ db.PROD_URL }}"}]}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "production_admin_required") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// A draft changes nothing that runs, so an editor may keep one of a
// production service.
func TestEditorStagesEdits(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	editor := g.session(t, "editor", nil)
	g.writes()
	const body = `{"env":{"set":[{"name":"A","value":"b","before":null,"sensitive":false}],"unset":[]}}`
	for _, c := range [][3]string{
		{"PUT", "/api/projects/alpha/staged/web", body},
		{"DELETE", "/api/projects/alpha/staged/web", ""},
		{"DELETE", "/api/projects/alpha/staged", ""},
	} {
		if w := call(g.r, editor, c[0], c[1], c[2]); w.Code >= 300 {
			t.Errorf("%s %s: %d %s", c[0], c[1], w.Code, w.Body)
		}
	}
	if w := call(g.r, g.session(t, "viewer", nil), "PUT", "/api/projects/alpha/staged/web", body); w.Code != http.StatusForbidden {
		t.Errorf("viewer: %d %s", w.Code, w.Body)
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("staging changed the cluster: %v", wr)
	}
}
