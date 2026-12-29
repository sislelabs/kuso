package builds

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

type branchChecker struct {
	on  bool
	err error
}

func (*branchChecker) CheckRepoAccess(context.Context, int64, string, string) error { return nil }
func (c *branchChecker) CommitOnBranch(context.Context, int64, string, string, string, string) (bool, error) {
	return c.on, c.err
}

// S-1/S-3: a caller limited to tracked branches may not name an arbitrary
// commit on one either. GitHub answers early when the App can see the
// repo; everything else is stamped for the clone step to check.
func TestCreate_TrackedBranchOnlyRefMustBeOnBranch(t *testing.T) {
	t.Parallel()
	const sha = "2222220123456789abcdef0123456789abcdef01"
	cases := []struct {
		name         string
		installation int64
		checker      *branchChecker
		ref          string
		admin        bool
		wantErr      error
		wantStamp    bool
	}{
		{name: "off-branch commit", installation: 42, checker: &branchChecker{}, ref: sha, wantErr: ErrForbidden},
		{name: "commit on the branch", installation: 42, checker: &branchChecker{on: true}, ref: sha, wantStamp: true},
		{name: "lookup failed", installation: 42, checker: &branchChecker{err: errors.New("502")}, ref: sha, wantStamp: true},
		{name: "repo the App can't see", checker: &branchChecker{}, ref: sha, wantStamp: true},
		{name: "branch head", installation: 42, checker: &branchChecker{}},
		{name: "admin", installation: 42, checker: &branchChecker{}, ref: sha, admin: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeService(t,
				seedProject("alpha", "main", "https://github.com/example/alpha", tc.installation),
				seedService("alpha", "web"),
			)
			s.RepoAccess = tc.checker
			b, err := s.Create(context.Background(), "alpha", "web", CreateBuildRequest{
				Branch: "main", Ref: tc.ref, TriggeredBy: "user", TrackedBranchOnly: !tc.admin,
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if got := b.Annotations[AnnRefOnBranch] != ""; got != tc.wantStamp {
				t.Errorf("stamped for the clone check = %v, want %v", got, tc.wantStamp)
			}
		})
	}
}

// A sibling's image of the same commit was checked against the sibling's
// branch, if at all.
func TestReuseSource_NotForRefOnBranchBuilds(t *testing.T) {
	t.Parallel()
	now := time.Now()
	src := reuseBuild("a", "render", now.Add(-time.Minute))
	b := reuseBuild("b", "web", now)
	if ReuseSource(b, []*kube.KusoBuild{src}) == nil {
		t.Fatal("fixture should be reusable")
	}
	b.Annotations[AnnRefOnBranch] = "true"
	if got := ReuseSource(b, []*kube.KusoBuild{src}); got != nil {
		t.Errorf("reused %s, skipping the commit check", got.Name)
	}
}

// ISO-01: the kubelet pulls the static builder image with a credential that
// reads every project's repository.
func TestCreate_StaticBuilderImageOfAnotherProject(t *testing.T) {
	svc := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso"},
		Spec: kube.KusoServiceSpec{Project: "alpha", Runtime: "static",
			Static: &kube.KusoStaticSpec{BuilderImage: RegistryHost + "/beta/web:1"}},
	}
	s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		typedSeed(kube.GVRServices, "KusoService", svc))
	if _, err := s.Create(context.Background(), "alpha", "web", CreateBuildRequest{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	t.Setenv("KUSO_SHARED_IMAGE_PROJECTS", "beta")
	if _, err := s.Create(context.Background(), "alpha", "web", CreateBuildRequest{}); err != nil {
		t.Errorf("shared project: %v", err)
	}
}
