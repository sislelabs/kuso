package kusoCli

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

// buildWaitServer: build b1 of p/web succeeded and production serves it;
// the project also has api, and web's deploy check never reaches a verdict.
func buildWaitServer(t *testing.T) {
	t.Helper()
	env := func(svc string) string {
		return `{"metadata":{"name":"p-` + svc + `-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"p-` + svc + `","kind":"production"},"status":{"state":"running","rolloutCompletedAt":"2026-11-15T12:00:00Z"}}`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/projects/p/services/web/builds":
			_, _ = io.WriteString(w, `[{"id":"b1","status":"succeeded","liveEnvs":["production"]}]`)
		case "/api/projects/p/envs":
			_, _ = io.WriteString(w, "["+env("web")+","+env("api")+"]")
		case "/api/projects/p/services/web/deploy-checks":
			_, _ = io.WriteString(w, `[{"id":1,"service":"web","environment":"production","servingSince":"2026-11-15T12:00:00Z","windowEndsAt":"2099-01-01T00:00:00Z","state":"watching"}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api, lastRollout, jsonResult = nil, nil, nil })
}

// --timeout bounds the whole wait, the deploy check included.
func TestBuildWaitTimeoutBoundsTheDeployCheck(t *testing.T) {
	fakeClock(t)
	buildWaitServer(t)
	start := pollNow()
	var err error
	captureStdout(t, func() { err = waitBuild("p", "web", "b1", false, 30*time.Second) })
	var re *rolloutError
	if !errors.As(err, &re) || re.state != "timeout" {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if took := pollNow().Sub(start); took > 30*time.Second+verdictPoll {
		t.Errorf("the wait took %s with --timeout 30s", took)
	}
}

// --timeout bounds the wait for a --commit build to show up too: with the
// 3 min --appear-timeout default it waited 3 min on --timeout 20s.
func TestBuildWaitCommitHonoursTimeout(t *testing.T) {
	fakeClock(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })
	start := pollNow()
	var err error
	captureStdout(t, func() { _, err = runRoot(t, "build", "wait", "p", "web", "--commit", "abcdef1", "--timeout", "20s") })
	if err == nil || !strings.Contains(err.Error(), "no build of abcdef1") {
		t.Fatalf("err = %v, want no build", err)
	}
	if took := pollNow().Sub(start); took > 25*time.Second {
		t.Errorf("the wait took %s with --timeout 20s", took)
	}
}

// -o json names the environment it waited on, not every one of the project.
func TestBuildWaitJSONResult(t *testing.T) {
	fakeClock(t)
	buildWaitServer(t)
	noVerify = true
	t.Cleanup(func() { noVerify = false })
	captureStdout(t, func() {
		if err := waitBuild("p", "web", "b1", false, time.Minute); err != nil {
			t.Fatal(err)
		}
	})
	b, _ := json.Marshal(jsonResult)
	if got := string(b); got != `{"build":"b1","status":"succeeded","environments":[{"service":"web","environment":"production","state":"running"}]}` {
		t.Errorf("result = %s", got)
	}
	if strings.Contains(string(b), "p-api") {
		t.Errorf("result lists api: %s", b)
	}
}
