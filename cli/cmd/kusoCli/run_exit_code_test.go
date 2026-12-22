package kusoCli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

// `kuso run --follow` exits with the command's own exit code and prints
// the output of a command that finished before the first poll.
func TestFollowedRunExitsWithTheCommandsCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/logs") {
			_, _ = io.WriteString(w, `{"lines":[{"pod":"p","line":"boom","ts":"2026-11-30T10:00:00Z"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"metadata":{"name":"r","annotations":{"kuso.sislelabs.com/run-phase":"failed","kuso.sislelabs.com/run-message":"the command exited with code 7","kuso.sislelabs.com/run-exit-code":"7"}}}`)
	}))
	defer srv.Close()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api = nil }()

	var err error
	out := captureStdout(t, func() { err = streamRunUntilDone("alpha", "web", &runResult{Name: "r"}) })
	if err == nil || exitCodeOf(err) != 7 {
		t.Errorf("err = %v, exit code %d, want 7", err, exitCodeOf(err))
	}
	if !strings.Contains(out, "boom") {
		t.Errorf("output not printed: %q", out)
	}
	var b strings.Builder
	writeJSONError(&b, "kuso run", err)
	var got commandError
	if json.Unmarshal([]byte(b.String()), &got) != nil || got.ExitCode != 7 || got.Code != "command_failed" {
		t.Errorf("json error = %s", b.String())
	}
	if got := exitCodeOf(fmt.Errorf("x")); got != 1 {
		t.Errorf("plain error exits %d, want 1", got)
	}
}

// One bad gateway while the server rolls doesn't end the wait: the command
// is still running, and a caller that retries would run it twice.
func TestFollowedRunSurvivesAFailedPoll(t *testing.T) {
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/logs") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"lines":[]}`)
			return
		}
		polls++
		phase := "running"
		switch {
		case polls == 2:
			w.WriteHeader(http.StatusBadGateway)
			return
		case polls > 3:
			phase = "succeeded"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"metadata":{"name":"r","annotations":{"kuso.sislelabs.com/run-phase":%q}}}`, phase)
	}))
	defer srv.Close()
	oldSleep := pollSleep
	pollSleep = func(time.Duration) {}
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	defer func() { api, pollSleep = nil, oldSleep }()
	res := runResult{Name: "r"}
	if err := streamRunUntilDone("alpha", "web", &res); err != nil || res.Phase != "succeeded" {
		t.Errorf("err = %v, phase %q", err, res.Phase)
	}
}
