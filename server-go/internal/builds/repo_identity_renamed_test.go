package builds

import (
	"context"
	"strings"
	"testing"
)

// The repo was renamed before kuso recorded its id. A build learns the id.
func TestCreate_RecordsTheIDOfAnAlreadyRenamedRepo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("alpha", "main", "", 42), seedService("alpha", "web"))
	build := func(id int64, fullName, sha string) string {
		s.RepoAccess = &namedRepo{id: id, fullName: fullName}
		b, err := s.Create(ctx, "alpha", "web", CreateBuildRequest{Branch: "main", Ref: strings.Repeat(sha, 40), TriggeredBy: "user"})
		if err != nil {
			t.Logf("build refused: %v", err)
			return ""
		}
		return b.Spec.Repo.URL
	}
	if u := build(9, "example2/web", "a"); u != "https://github.com/example2/web" {
		t.Fatalf("builds %q", u)
	}
	if u := build(77, "example/web", "b"); u != "" {
		t.Errorf("stranger's repository 77 is built with the service's secrets: %s", u)
	}
}
