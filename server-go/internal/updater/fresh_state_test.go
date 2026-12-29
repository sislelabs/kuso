package updater

import (
	"net/http"
	"strings"
	"testing"
)

// Only the leader polls. Another replica took "never checked" for "on
// latest".
func TestStartUpdate_OnAReplicaThatNeverPolled(t *testing.T) {
	s, cs := pinnedService(t, "v0.61.2", "v0.62.0")
	releases, polls := s.client.Transport, 0
	s.client.Transport = rtFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/releases/latest") {
			polls++
			r = r.Clone(r.Context())
			r.URL.Path = strings.TrimSuffix(r.URL.Path, "latest") + "tags/v0.62.0"
		}
		return releases.RoundTrip(r)
	})
	if st := s.FreshState(t.Context()); st.Latest != "v0.62.0" || !st.NeedsUpdate {
		t.Fatalf("state = %+v", st)
	}
	job, err := s.StartUpdateWith(t.Context(), "", UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := jobEnv(createdJob(t, cs, job))["KUSO_TARGET_VERSION"]; got != "v0.62.0" {
		t.Errorf("target = %q", got)
	}
	if polls != 1 {
		t.Errorf("%d polls, want 1", polls)
	}
}
