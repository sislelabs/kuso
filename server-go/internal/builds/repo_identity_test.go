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
}

func (n *namedRepo) LookupRepo(context.Context, int64, string, string) (int64, string, error) {
	return n.id, n.fullName, nil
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
