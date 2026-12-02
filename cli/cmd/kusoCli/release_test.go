package kusoCli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

// rehearse starts the rehearsal, follows it to its result and fails the
// command when the hook failed on the copy.
func TestReleaseRehearseWaitsAndFailsOnAFailedRehearsal(t *testing.T) {
	statuses := []string{"running", "failed"}
	var started kusoApi.RehearsalRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/projects/p/services/web/rehearsals":
			_ = json.NewDecoder(r.Body).Decode(&started)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(kusoApi.Rehearsal{ID: 7, Image: "reg/p/web:v2", Status: "pending"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/projects/p/services/web/rehearsals/7":
			if got := r.URL.Query().Get("env"); got != "staging" {
				t.Errorf("env = %q", got)
			}
			s := statuses[0]
			if len(statuses) > 1 {
				statuses = statuses[1:]
			}
			_ = json.NewEncoder(w).Encode(kusoApi.Rehearsal{ID: 7, Status: s, Step: "running the hook", Report: "Exit code 1 after 3s\n"})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	oldAPI, oldSleep := api, pollSleep
	defer func() {
		api, pollSleep = oldAPI, oldSleep
		releaseRehearseBuild, releaseRehearseFrom, releaseRehearseWait = "", "", 3*time.Hour
	}()
	api, pollSleep = &kusoApi.KusoClient{}, func(time.Duration) {}
	api.Init(srv.URL, "t")
	releaseRehearseBuild, releaseRehearseFrom, releaseRehearseWait = "b1", "staging", time.Minute

	err := releaseRehearseCmd.RunE(releaseRehearseCmd, []string{"p", "web"})
	if err == nil || !strings.Contains(err.Error(), "rehearsal 7 failed") {
		t.Fatalf("err = %v", err)
	}
	if started.Build != "b1" || started.Env != "staging" {
		t.Errorf("request = %+v", started)
	}
	if len(statuses) != 1 {
		t.Error("stopped waiting before the result")
	}
}
