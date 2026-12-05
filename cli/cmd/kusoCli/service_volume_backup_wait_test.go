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

// A server restart mid-wait (503s) must not end the wait; the job's own
// result decides.
func TestWaitVolumeJobSurvivesServerRestart(t *testing.T) {
	replies := []int{http.StatusOK, http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusOK}
	phases := []string{"Running", "", "", "Failed"}
	i := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := min(i, len(replies)-1)
		i++
		if replies[n] != http.StatusOK {
			http.Error(w, `{"error":"no replica is in service"}`, replies[n])
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(volumeJobView{Job: "j1", Phase: phases[n], Message: "disk full"})
	}))
	defer srv.Close()
	oldAPI, oldSleep := api, pollSleep
	defer func() { api, pollSleep = oldAPI, oldSleep }()
	api, pollSleep = &kusoApi.KusoClient{}, func(time.Duration) {}
	api.Init(srv.URL, "t")
	err := waitVolumeJob("p", "web", "data", "j1", "", time.Minute)
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("err = %v, want the job's failure", err)
	}
}
