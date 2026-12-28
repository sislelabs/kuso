package builds

import (
	"context"
	"errors"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

type namedRepo struct {
	lineage
	id       int64
	fullName string
	err      error
}

func (n *namedRepo) LookupRepo(context.Context, int64, string, string) (int64, string, error) {
	return n.id, n.fullName, n.err
}

// A manual build has no webhook to compare: it asks GitHub what the name
// stands for before it clones.
func TestCreate_ChecksWhichRepositoryHasTheName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("alpha", "main", "", 42), seedService("alpha", "web"))
	build := func(id int64, fullName, sha string) (string, error) {
		s.RepoAccess = &namedRepo{id: id, fullName: fullName}
		b, err := s.Create(ctx, "alpha", "web", CreateBuildRequest{Branch: "main", Ref: strings.Repeat(sha, 40), TriggeredBy: "user"})
		if err != nil {
			return "", err
		}
		return b.Spec.Repo.URL, nil
	}
	if url, err := build(9, "example/web", "a"); err != nil || url != "https://github.com/example/web" {
		t.Fatalf("first build: %s, %v", url, err)
	}
	svc, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-web")
	if err != nil {
		t.Fatal(err)
	}
	if id := kube.BoundGithubRepoID(svc.Annotations, svc.Spec.Repo.URL); id != 9 {
		t.Fatalf("recorded id = %d, want 9", id)
	}
	if url, err := build(9, "example/site", "b"); err != nil || url != "https://github.com/example/site" {
		t.Errorf("renamed: cloned %s, %v; want the present name", url, err)
	}
	if _, err := build(77, "example/web", "c"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "another has its name") {
		t.Errorf("another repository under the name: err = %v, want a refusal", err)
	}
}

// Without the App (uninstalled, or never on that account) a public repo is
// cloned by name, so a recorded id has to be checked all the same.
func TestRepoIdentityWithoutAnInstallation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("alpha", "main", "", 0), seedService("alpha", "web"), seedService("alpha", "token"), seedService("alpha", "unbound"))
	for _, name := range []string{"alpha-web", "alpha-token"} {
		if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", name, func(cur *kube.KusoService) error {
			if name == "alpha-token" {
				cur.Spec.Repo.URL = "https://user:pat@github.com/example/token"
			}
			kube.BindGithubRepo(cur, cur.Spec.Repo.URL, 9)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	build := func(service string) error {
		_, err := s.Create(ctx, "alpha", service, CreateBuildRequest{Branch: "main", Ref: strings.Repeat("a", 40), TriggeredBy: "user"})
		return err
	}
	s.RepoAccess = &namedRepo{id: 77, fullName: "example/web"}
	for _, name := range []string{"web", "token"} {
		if err := build(name); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: another repository: err = %v, want a refusal", name, err)
		}
		if _, err := s.CloneSource(ctx, "alpha", name); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: sandbox clone of another repository: err = %v, want a refusal", name, err)
		}
	}
	s.RepoAccess = &namedRepo{err: errors.New("rate limited")}
	if err := build("web"); !errors.Is(err, ErrGitHubUnavailable) || errors.Is(err, ErrInvalid) {
		t.Errorf("GitHub gave no answer: err = %v, want a refusal that can be tried again", err)
	}
	s.RepoAccess = &namedRepo{err: ErrNoRepoAccess}
	if err := build("web"); !errors.Is(err, ErrInvalid) {
		t.Errorf("GitHub says no: err = %v, want ErrInvalid", err)
	}
	if err := build("unbound"); err != nil {
		t.Errorf("a repo without a recorded id must not need GitHub's answer: %v", err)
	}
	s.RepoAccess = &namedRepo{id: 9, fullName: "example/site"}
	if src, err := s.CloneSource(ctx, "alpha", "web"); err != nil || src.URL != "https://github.com/example/site" {
		t.Errorf("sandbox clone after a rename: %+v, %v", src, err)
	}
	if err := build("web"); err != nil {
		t.Errorf("same repository: %v", err)
	}
}
