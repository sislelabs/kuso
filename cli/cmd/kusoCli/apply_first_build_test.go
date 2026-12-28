package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// apply --wait failed at once on a service it had just created, because
// nothing had started a build.
func TestApplyWaitFollowsTheFirstBuild(t *testing.T) {
	file := t.TempDir() + "/kuso.yml"
	if err := os.WriteFile(file, []byte("project: p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeClock(t)
	var applied string
	built := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/apply"):
			applied = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"plan":{"servicesToCreate":["web"]},"firstBuilds":{"web":{"triggered":true}}}`)
		case strings.HasSuffix(r.URL.Path, "/builds"):
			status := "running"
			if built++; built > 2 {
				status = "succeeded"
			}
			_, _ = io.WriteString(w, `[{"id":"b1","branch":"main","status":"`+status+`","liveEnvs":["production"]}]`)
		case strings.HasSuffix(r.URL.Path, "/envs"):
			status := `{"state":"not_deployed","stateDetail":"no image built yet"}`
			if built > 2 {
				status = `{"state":"running"}`
			}
			_, _ = io.WriteString(w, `[{"metadata":{"name":"p-web-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"p-web","kind":"production"},"status":`+status+`}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Cleanup(func() { api = nil; rolloutWant = nil })
	api = new(kusoApi.KusoClient)
	api.Init(srv.URL, "")
	var err error
	out := captureStdout(t, func() { _, err = runRoot(t, "apply", file, "--yes", "--wait") })
	if err != nil || applied != "firstBuild=1" || !strings.Contains(out, "web: first build started") {
		t.Fatalf("err = %v, query %q\n%s", err, applied, out)
	}
}

// A v0.60 server ignores firstBuild and leaves firstBuilds out: the created
// service needs a build, and waiting for it would only time out.
func TestApplyOnAServerWithoutFirstBuilds(t *testing.T) {
	file := t.TempDir() + "/kuso.yml"
	if err := os.WriteFile(file, []byte("project: p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeClock(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/apply"):
			_, _ = io.WriteString(w, `{"plan":{"servicesToCreate":["web","img"]}}`)
		case strings.HasSuffix(r.URL.Path, "/services/web"):
			_, _ = io.WriteString(w, `{"spec":{"runtime":"dockerfile","repo":{"url":"https://example.com/r"}}}`)
		case strings.HasSuffix(r.URL.Path, "/services/img"):
			_, _ = io.WriteString(w, `{"spec":{"runtime":"image"}}`)
		case strings.HasSuffix(r.URL.Path, "/envs"):
			env := func(svc, state string) string {
				return `{"metadata":{"name":"p-` + svc + `-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"p-` + svc + `","kind":"production"},"status":{"state":"` + state + `"}}`
			}
			_, _ = io.WriteString(w, `[`+env("web", "not_deployed")+`,`+env("img", "running")+`]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Cleanup(func() { api = nil; rolloutWant = nil })
	api = new(kusoApi.KusoClient)
	api.Init(srv.URL, "")
	var err error
	out := captureStdout(t, func() { _, err = runRoot(t, "apply", file, "--yes", "--wait") })
	if err != nil || !strings.Contains(out, "web: this server doesn't start first builds on apply. Start it with: kuso build trigger p web") ||
		!strings.Contains(out, "not waiting for web:") || strings.Contains(out, "img: ") {
		t.Fatalf("err = %v\n%s", err, out)
	}
}
