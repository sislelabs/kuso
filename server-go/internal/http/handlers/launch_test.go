package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/gitremote"
)

type fakeRepo struct {
	dirs  map[string][]string
	files map[string]string
	reads []string
}

func (f *fakeRepo) Refs(context.Context, string, string) (*gitremote.Info, error) {
	return &gitremote.Info{DefaultBranch: "trunk"}, nil
}

func (f *fakeRepo) ListDir(_ context.Context, _, branch, dir, _ string) ([]string, error) {
	if branch != "trunk" {
		return nil, gitremote.ErrNotAccessible
	}
	return f.dirs[dir], nil
}

func (f *fakeRepo) ReadFile(_ context.Context, _, _, p, _ string) (string, error) {
	f.reads = append(f.reads, p)
	return f.files[p], nil
}

// A repo URL alone is read through the remote: the service directory,
// the nested directories that matter, and only the files the planner uses.
func TestLaunchPlanFromRepoURL(t *testing.T) {
	t.Parallel()
	repo := &fakeRepo{
		dirs: map[string][]string{
			"app":        {"package.json", "prisma/", "README.md", "src/"},
			"app/prisma": {"schema.prisma", "migrations/"},
		},
		files: map[string]string{
			"app/package.json":         `{"dependencies":{"next":"15","@prisma/client":"6"}}`,
			"app/prisma/schema.prisma": `datasource db { provider = "postgresql" }`,
		},
	}
	r := chi.NewRouter()
	(&LaunchHandler{Remote: repo, Logger: quietLogger()}).Mount(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/launch/plan", strings.NewReader(`{"repoUrl":"https://github.com/acme/shop","path":"app"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	var p apiv1.LaunchPlan
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if p.Project != "shop" || p.Branch != "trunk" || len(p.Addons) != 1 || strings.Join(p.Service.Release, " ") != "npx prisma migrate deploy" ||
		!strings.Contains(p.YAML, "path: app") {
		t.Fatalf("plan = %+v", p)
	}
	if strings.Join(repo.reads, ",") != "app/package.json,app/prisma/schema.prisma" {
		t.Fatalf("read %v", repo.reads)
	}
	// LAUNCHHC: by URL the source isn't read, so no health route is claimed.
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "health route not checked") {
		t.Errorf("warnings = %q", p.Warnings)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/launch/plan", strings.NewReader(`{"names":["go.mod"]}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "git repo") {
		t.Fatalf("no repo: %d %s", w.Code, w.Body)
	}
}
