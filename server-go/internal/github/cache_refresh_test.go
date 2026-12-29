package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/db"
)

type memInstallations map[int64]db.GithubInstallation

func (m memInstallations) Upsert(_ context.Context, in db.GithubInstallation) error {
	m[in.ID] = in
	return nil
}
func (m memInstallations) SetRepos(context.Context, int64, []db.GithubRepo) error {
	return errors.New("not used")
}
func (m memInstallations) List(context.Context) ([]db.GithubInstallation, error) {
	var out []db.GithubInstallation
	for _, in := range m {
		out = append(out, in)
	}
	return out, nil
}
func (m memInstallations) Repos(_ context.Context, id int64) ([]db.GithubRepo, error) {
	var out []db.GithubRepo
	err := json.Unmarshal([]byte(m[id].RepositoriesJSON), &out)
	return out, err
}
func (m memInstallations) Delete(_ context.Context, id int64) error {
	delete(m, id)
	return nil
}

func TestRefreshInstallations(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/api/v3")
		switch p {
		case "/app/installations":
			fmt.Fprint(w, `[{"id":11,"account":{"login":"suspended"},"suspended_at":"2026-01-01T00:00:00Z"},
				{"id":12,"account":{"login":"failing"}},{"id":13,"account":{"login":"new-failing"}},{"id":22,"account":{"login":"late"}}]`)
		case "/app/installations/22/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/installation/repositories":
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"id":5,"name":"shop","full_name":"late/shop"}]}`)
		case "/app/installations/8":
			fmt.Fprint(w, `{"id":8}`)
		case "/app/installations/9":
			w.WriteHeader(http.StatusBadGateway)
		case "/app/installations/7":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"refused"}`)
		}
	}))
	defer srv.Close()
	old := `[{"id":5,"fullName":"kept/repo"}]`
	m := memInstallations{}
	for id, login := range map[int64]string{7: "late", 8: "missed-by-paging", 9: "outage", 11: "suspended", 12: "failing"} {
		m[id] = db.GithubInstallation{ID: id, AccountLogin: login, RepositoriesJSON: old}
	}

	err := testClient(t, srv.URL).RefreshInstallations(context.Background(), m)
	if !errors.Is(err, ErrInstallationRefresh) || !strings.Contains(err.Error(), "failing (12)") || strings.Contains(err.Error(), "suspended (11)") {
		t.Errorf("err = %v, want it to name the failing account alone", err)
	}
	if id, _ := ResolveInstallationForRepo(context.Background(), m, "late", "shop"); id != 22 {
		t.Errorf("late/shop resolves to %d, want 22", id)
	}
	if _, ok := m[7]; ok {
		t.Error("an installation GitHub no longer has is still cached")
	}
	for _, id := range []int64{8, 9, 11, 12} {
		if m[id].RepositoriesJSON != old {
			t.Errorf("installation %d lost its cached repos: %+v", id, m[id])
		}
	}
	if m[13].AccountLogin != "new-failing" {
		t.Error("a new installation whose repos can't be read must still be known")
	}
}
