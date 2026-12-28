package updater

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"kuso/server/internal/notify"
)

// chainService is a server on current with v0.58.0 (breaking) and v0.58.1
// (not breaking, minServer v0.58.0) published, v0.58.1 being the latest.
func chainService(t *testing.T, current string) *Service {
	t.Helper()
	breaking := strings.TrimSuffix(releaseJSON("v0.58.0"), "}") + `,"breaking":true}`
	next := strings.Replace(releaseJSON("v0.58.1"), `"sha256":"ab"`, `"sha256":"ab","minServer":"v0.58.0"`, 1)
	s, _ := pinnedService(t, current, "v0.58.1", map[string]string{"v0.58.0": breaking, "v0.58.1": next})
	tags := s.client.Transport
	s.client = &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/releases/latest") {
			return jsonResp(200, `{"tag_name":"v0.58.1","assets":[{"name":"release.json","browser_download_url":"https://example.test/v0.58.1/release.json"}]}`), nil
		}
		return tags.RoundTrip(r)
	})}
	s.settings = memSettings{}
	s.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return s
}

func TestBreakingReleaseBehindANewerOne(t *testing.T) {
	ctx := context.Background()
	s := chainService(t, "v0.57.2")
	s.Refresh(ctx)
	if job, err := s.StartUpdateWith(ctx, "", UpdateOptions{}); err == nil {
		t.Fatalf("one-click past v0.58.0 started %s", job)
	} else if !strings.Contains(err.Error(), "v0.58.0") {
		t.Errorf("refusal doesn't name v0.58.0: %v", err)
	}
	if _, err := s.StartUpdateWith(ctx, "v0.58.1", UpdateOptions{}); err == nil {
		t.Error("--version v0.58.1 went past v0.58.0")
	}
	if _, err := s.StartUpdateWith(ctx, "v0.58.0", UpdateOptions{}); err != nil {
		t.Errorf("--version v0.58.0: %v", err)
	}

	s = chainService(t, "v0.58.0")
	s.Refresh(ctx)
	if st := s.State(); !st.NeedsUpdate || !st.CanAutoUpgrade {
		t.Fatalf("v0.58.0 to v0.58.1 is not one-click: %+v", st)
	}
	if _, err := s.StartUpdateWith(ctx, "", UpdateOptions{}); err != nil {
		t.Errorf("v0.58.0 to v0.58.1: %v", err)
	}
}

func TestBreakingReleaseIsNotOneClick(t *testing.T) {
	ctx := context.Background()
	s := chainService(t, "v0.58.0")
	breaking := strings.TrimSuffix(releaseJSON("v0.58.1"), "}") + `,"breaking":true}`
	tags := s.client.Transport
	s.client = &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v0.58.1/release.json" {
			return jsonResp(200, breaking), nil
		}
		return tags.RoundTrip(r)
	})}
	if st := s.Refresh(ctx); !st.NeedsUpdate || st.CanAutoUpgrade || !strings.Contains(st.BlockedReason, "breaking") {
		t.Errorf("state = %+v, want blocked as breaking", st)
	}
	if job, err := s.StartUpdateWith(ctx, "", UpdateOptions{}); err == nil {
		t.Errorf("one click started %s for a breaking release", job)
	}
}

func TestBlockedReasonNamesTheReleaseToInstallFirst(t *testing.T) {
	s := chainService(t, "v0.57.2")
	em := &recEmitter{}
	s.Notify = em
	st := s.Refresh(context.Background())
	for _, want := range []string{"kuso upgrade --version v0.58.0", "breaking changes"} {
		if st.CanAutoUpgrade || !strings.Contains(st.BlockedReason, want) {
			t.Errorf("canAutoUpgrade=%v reason=%q, want %q", st.CanAutoUpgrade, st.BlockedReason, want)
		}
		if len(em.events) != 1 || em.events[0].Type != notify.EventUpdateAvailable || !strings.Contains(em.events[0].Body, want) {
			t.Errorf("notification %+v doesn't say %q", em.events, want)
		}
	}
}
