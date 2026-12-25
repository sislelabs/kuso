package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/github"
)

type memGithubCache struct {
	insts []db.GithubInstallation
	repos map[int64][]db.GithubRepo
}

func (m *memGithubCache) Upsert(context.Context, db.GithubInstallation) error    { return nil }
func (m *memGithubCache) SetRepos(context.Context, int64, []db.GithubRepo) error { return nil }
func (m *memGithubCache) List(context.Context) ([]db.GithubInstallation, error)  { return m.insts, nil }
func (m *memGithubCache) Repos(_ context.Context, id int64) ([]db.GithubRepo, error) {
	return m.repos[id], nil
}
func (m *memGithubCache) Delete(context.Context, int64) error { return nil }

func withPerms(req *http.Request, perms ...auth.Permission) *http.Request {
	ps := make([]string, 0, len(perms))
	for _, p := range perms {
		ps = append(ps, string(p))
	}
	return req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "u1", Permissions: ps}))
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestGithubRepos_EditorWithProjectsCreateGetsFlatList(t *testing.T) {
	t.Parallel()
	h := &GithubHandler{Logger: discardLogger(), Cache: &memGithubCache{
		insts: []db.GithubInstallation{
			{ID: 7, AccountLogin: "acme", RepositoriesJSON: `[{"fullName":"acme/web","defaultBranch":"main"}]`},
		},
		repos: map[int64][]db.GithubRepo{7: {{FullName: "acme/web", DefaultBranch: "main"}}},
	}}
	req := withPerms(httptest.NewRequest(http.MethodGet, "/api/github/repos", nil), auth.PermProjectsCreate)
	rr := httptest.NewRecorder()
	h.ListRepos(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var got []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	want := map[string]any{"fullName": "acme/web", "defaultBranch": "main", "installationId": float64(7)}
	if len(got[0]) != len(want) {
		t.Fatalf("unexpected fields in %+v", got[0])
	}
	for k, v := range want {
		if got[0][k] != v {
			t.Fatalf("%s=%v want %v", k, got[0][k], v)
		}
	}
}

func TestGithubRepos_RejectsViewer(t *testing.T) {
	t.Parallel()
	h := &GithubHandler{Cache: &memGithubCache{}}
	req := withPerms(httptest.NewRequest(http.MethodGet, "/api/github/repos", nil))
	rr := httptest.NewRecorder()
	h.ListRepos(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status=%d want 403", rr.Code)
	}
}

func TestGithubRefreshInstallations_RejectsNonAdmin(t *testing.T) {
	t.Parallel()
	calls := 0
	h := &GithubHandler{refreshFn: func(context.Context) error { calls++; return nil }}
	req := withPerms(httptest.NewRequest(http.MethodPost, "/api/github/installations/refresh", nil), auth.PermProjectsCreate)
	rr := httptest.NewRecorder()
	h.RefreshInstallations(rr, req)
	if rr.Code != http.StatusForbidden || calls != 0 {
		t.Fatalf("status=%d calls=%d want 403/0", rr.Code, calls)
	}
}

func TestGithubRefreshInstallations_AdminRefreshes(t *testing.T) {
	t.Parallel()
	calls := 0
	h := &GithubHandler{Logger: discardLogger(), refreshFn: func(context.Context) error { calls++; return nil }}
	req := withPerms(httptest.NewRequest(http.MethodPost, "/api/github/installations/refresh", nil), auth.PermSettingsAdmin)
	rr := httptest.NewRecorder()
	h.RefreshInstallations(rr, req)
	if rr.Code != http.StatusOK || calls != 1 {
		t.Fatalf("status=%d calls=%d want 200/1", rr.Code, calls)
	}
}

func TestGithubRefreshInstallations_NamesTheAccountThatFailed(t *testing.T) {
	t.Parallel()
	h := &GithubHandler{Logger: discardLogger(), refreshFn: func(context.Context) error {
		return fmt.Errorf("%w: acme (12): 403", github.ErrInstallationRefresh)
	}}
	rr := httptest.NewRecorder()
	h.RefreshInstallations(rr, withPerms(httptest.NewRequest(http.MethodPost, "/", nil), auth.PermSettingsAdmin))
	if rr.Code != http.StatusBadGateway || !strings.Contains(rr.Body.String(), "acme (12)") {
		t.Fatalf("got %d %s", rr.Code, rr.Body)
	}
}

func TestGithubSetupCallback_DebouncesRefreshAndRedirectsToLanding(t *testing.T) {
	t.Parallel()
	calls := 0
	h := &GithubHandler{
		Logger:    discardLogger(),
		refreshFn: func(context.Context) error { calls++; return nil },
	}
	for i := 0; i < 3; i++ {
		rr := httptest.NewRecorder()
		h.SetupCallback(rr, httptest.NewRequest(http.MethodGet, "/api/github/setup-callback?installation_id=1", nil))
		if rr.Code != http.StatusFound {
			t.Fatalf("status=%d", rr.Code)
		}
		if loc := rr.Header().Get("Location"); loc != "/github/installed" {
			t.Fatalf("Location=%q", loc)
		}
	}
	if calls != 1 {
		t.Fatalf("refresh ran %d times in the debounce window, want 1", calls)
	}
}

func TestGithubRepos_SortedByLastPushAcrossInstallations(t *testing.T) {
	t.Parallel()
	h := &GithubHandler{Logger: discardLogger(), Cache: &memGithubCache{
		insts: []db.GithubInstallation{
			{ID: 7, AccountLogin: "acme", RepositoriesJSON: `[
				{"fullName":"acme/old","defaultBranch":"main","pushedAt":"2026-01-01T00:00:00Z"},
				{"fullName":"acme/legacy","defaultBranch":"main"}]`},
			{ID: 9, AccountLogin: "zed", RepositoriesJSON: `[
				{"fullName":"zed/new","defaultBranch":"main","pushedAt":"2026-11-01T12:00:00Z"},
				{"fullName":"zed/mid","defaultBranch":"main","pushedAt":"2026-06-01T00:00:00Z"}]`},
		},
	}}
	req := withPerms(httptest.NewRequest(http.MethodGet, "/api/github/repos", nil), auth.PermProjectsCreate)
	rr := httptest.NewRecorder()
	h.ListRepos(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	var got []struct {
		FullName       string  `json:"fullName"`
		InstallationID int64   `json:"installationId"`
		PushedAt       *string `json:"pushedAt"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"zed/new", "zed/mid", "acme/old", "acme/legacy"}
	if len(got) != len(wantOrder) {
		t.Fatalf("got %+v", got)
	}
	for i, name := range wantOrder {
		if got[i].FullName != name {
			t.Fatalf("position %d = %s, want %s (full: %+v)", i, got[i].FullName, name, got)
		}
	}
	if got[0].InstallationID != 9 || got[2].InstallationID != 7 {
		t.Fatalf("installation ids lost in sort: %+v", got)
	}
	if got[0].PushedAt == nil || *got[0].PushedAt != "2026-11-01T12:00:00Z" {
		t.Fatalf("pushedAt not passed through: %+v", got[0].PushedAt)
	}
	if got[3].PushedAt != nil {
		t.Fatalf("repo cached without pushedAt should omit it, got %v", *got[3].PushedAt)
	}
}
