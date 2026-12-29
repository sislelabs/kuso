package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/builds"
)

type lookupAnswer struct{ err error }

func (l lookupAnswer) LookupRepo(context.Context, int64, string, string) (int64, string, error) {
	return 0, "", l.err
}
func (l lookupAnswer) CheckRepoAccess(context.Context, int64, string, string) error { return l.err }
func (lookupAnswer) ResolveInstallationForRepo(context.Context, string, string) (int64, error) {
	return 7, nil
}

func TestLookupRepo_TellsARefusalFromAnOutage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status  int
		headers map[string]string
		want    error
		refused bool
	}{
		"missing":              {status: 404, want: ErrRepoNotFound, refused: true},
		"no permission":        {status: 403, want: ErrRepoForbidden, refused: true},
		"primary rate limit":   {status: 403, headers: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Limit": "60", "X-RateLimit-Reset": "1"}, want: ErrRateLimited},
		"secondary rate limit": {status: 403, headers: map[string]string{"Retry-After": "60"}, want: ErrRateLimited},
		"too many requests":    {status: 429, want: ErrRateLimited},
		"outage":               {status: 502},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"message":"no"}`))
			}))
			defer srv.Close()
			_, _, err := (&Client{baseURL: srv.URL}).LookupRepo(context.Background(), 0, "acme", "shop")
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if got := errors.Is(err, builds.ErrNoRepoAccess); got != tc.refused {
				t.Errorf("definite refusal = %v, want %v (%v)", got, tc.refused, err)
			}
		})
	}
}

// A push whose build can't start is never lost in silence: GitHub not
// answering leaves the delivery open for another try, GitHub refusing does
// not, and both are told.
func TestDispatchAsync_RepoLookupFailureIsTold(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err     error
		handled bool
		title   string
	}{
		"outage":     {errors.New("GET https://api.github.com/repos/example/alpha: 502"), false, "GitHub webhook delivery failed"},
		"rate limit": {ErrRateLimited, false, "GitHub webhook delivery failed"},
		"no access":  {ErrRepoNotFound, true, "Not built: alpha/web"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", false, 7), seedSvc("alpha", "web"))
			d.Builds.RepoAccess, d.Builds.InstallResolver = lookupAnswer{tc.err}, lookupAnswer{tc.err}
			notes := make(chanEmitter, 4)
			d.Notifier = notes
			if got := dispatchHandled(d, "push", pushOf("main", strings.Repeat("a", 40))); got != tc.handled {
				t.Errorf("recorded as handled = %v, want %v", got, tc.handled)
			}
			if len(notes) != 1 {
				t.Fatalf("%d notifications, want 1", len(notes))
			}
			if n := <-notes; n.Title != tc.title {
				t.Errorf("told %q (%s), want %q", n.Title, n.Body, tc.title)
			}
		})
	}
}
