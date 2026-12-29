package handlers

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

func TestRequestQuery(t *testing.T) {
	t.Parallel()
	q, err := requestQuery(url.Values{"status": {"5xx, 404,400-402"}, "method": {"GET"}, "minMs": {"250"}, "since": {"1h"}, "limit": {"50"}})
	if err != nil || !reflect.DeepEqual(q.Status, []db.StatusRange{{Min: 500, Max: 599}, {Min: 404, Max: 404}, {Min: 400, Max: 402}}) || q.MinMs != 250 || q.Limit != 50 || q.Since.IsZero() {
		t.Errorf("q = %+v, %v", q, err)
	}
	for k, v := range map[string]string{"status": "abc", "minMs": "x", "maxMs": "-1", "since": "yesterday", "limit": "0", "beforeId": "z"} {
		if _, err := requestQuery(url.Values{k: {v}}); err == nil {
			t.Errorf("%s=%s accepted", k, v)
		}
	}
	for _, s := range []string{"6xx", "0xx", "599-500", "99", "1000", "5xx-6xx"} {
		if _, err := parseStatusFilter(s); err == nil {
			t.Errorf("status %q accepted", s)
		}
	}
}

// A viewer of one project reads that project's requests and nobody else's,
// however the service is spelled.
func TestRequests_ProjectScoped(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	ldb := d.AsLogDB()
	if _, err := d.ExecContext(ctx, `TRUNCATE "HttpRequest"`); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"p1", "p2"} {
		if err := ldb.InsertHTTPRequests(ctx, []db.HTTPRequest{{Ts: time.Now(), Project: p, Service: p + "-web", Env: "production", Host: "h", Method: "GET", Path: "/" + p, Status: 500, Pod: "tr"}}); err != nil {
			t.Fatal(err)
		}
	}
	seedUserWithProjectRole(t, d, "u1", "p1", db.ProjectRoleViewer)
	cs := k8sfake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: "traefik", Labels: map[string]string{"app.kubernetes.io/name": "traefik"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Args: []string{"--accesslog=true", "--accesslog.format=json"}}}},
	})
	r := chi.NewRouter()
	(&RequestsHandler{DB: d, LogDB: ldb, Kube: &kube.Client{Clientset: cs}, Logger: slog.Default()}).Mount(r)
	get := func(path string) (int, struct {
		Requests   []db.HTTPRequest  `json:"requests"`
		Collection requestCollection `json:"collection"`
	}) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		r.ServeHTTP(rec, req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "u1"})))
		var out struct {
			Requests   []db.HTTPRequest  `json:"requests"`
			Collection requestCollection `json:"collection"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	for _, p := range []string{"/api/projects/p1/requests", "/api/projects/p1/services/web/requests", "/api/projects/p1/services/p1-web/requests"} {
		if code, out := get(p); code != 200 || len(out.Requests) != 1 || out.Requests[0].Path != "/p1" || !out.Collection.Enabled {
			t.Errorf("%s = %d %+v", p, code, out)
		}
	}
	if code, out := get("/api/projects/p1/services/p2-web/requests"); code != 200 || len(out.Requests) != 0 {
		t.Errorf("another project's service name through p1 = %d %+v", code, out)
	}
	for _, p := range []string{"/api/projects/p2/requests", "/api/projects/p2/services/web/requests"} {
		if code, out := get(p); code != http.StatusForbidden || len(out.Requests) != 0 {
			t.Errorf("%s = %d %+v, want 403", p, code, out)
		}
	}
	if code, _ := get("/api/projects/p1/requests?status=nope"); code != http.StatusBadRequest {
		t.Errorf("bad filter = %d, want 400", code)
	}
}
