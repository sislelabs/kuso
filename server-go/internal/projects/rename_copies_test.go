package projects

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

var renameDay = time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

func bornAt(s seed, at time.Time) seed {
	s.obj.SetCreationTimestamp(metav1.NewTime(at))
	return s
}

func copyNames(t *testing.T, s *Service, service string) []string {
	t.Helper()
	list, err := s.EnvGroupCopies(context.Background(), "alpha", service)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := range list {
		out = append(out, list[i].Name)
	}
	return out
}

func renameCopySeeds() []seed {
	return []seed{
		seedProject("alpha", kube.KusoProjectSpec{}),
		bornAt(seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}), renameDay),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		bornAt(seedGroupService("alpha", "web-staging", "staging", "web"), renameDay.Add(time.Hour)),
		copyEnvOf("web"),
	}
}

func copyEnvOf(source string) seed {
	e := seedGroupEnv("alpha", "web-staging", "staging", "")
	e.obj.SetAnnotations(map[string]string{annEnvGroupSource: "alpha-" + source})
	return e
}

func TestRenameTakesItsStagingCopyAlong(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil, renameCopySeeds()...)
	if _, err := s.RenameService(ctx, "alpha", "web", "site"); err != nil {
		t.Fatal(err)
	}
	if got := copyNames(t, s, "site"); len(got) != 1 || got[0] != "alpha-web-staging" {
		t.Fatalf("copies of site = %v, want alpha-web-staging", got)
	}
	e, err := s.Kube.ResolveServiceEnv(ctx, "kuso", "alpha", "site", "staging")
	if err != nil || e.Name != "alpha-web-staging-production" {
		t.Fatalf("staging of site = %v, %v", e, err)
	}
	if err := s.SetServiceBranchInEnv(ctx, "alpha", "staging", "site", "next"); err != nil {
		t.Errorf("set staging's branch of site: %v", err)
	}
	if _, err := s.AddEnvironment(ctx, "alpha", "site", CreateEnvRequest{Name: "staging", Branch: "main", ShareAddons: true}); err == nil {
		t.Error("site got a second staging")
	}

	if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "image", Port: 80, Image: &ServiceImageSpec{Repository: "nginx", Tag: "1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Kube.ResolveServiceEnv(ctx, "kuso", "alpha", "web", "staging"); err == nil {
		t.Error("the new web answers for site's staging")
	}
	if err := s.DeleteService(ctx, "alpha", "web"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-web-staging"); err != nil {
		t.Errorf("deleting the new web took site's staging copy: %v", err)
	}
}

// What a rename by an older server left: the copy names web, which is gone or
// is a newer service.
func TestStrandedCopyGoesBackToTheRenamedService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	renamed := renameDay.Add(2 * time.Hour)
	seeds := []seed{
		seedProject("alpha", kube.KusoProjectSpec{}),
		bornAt(seedService("alpha", "site", kube.KusoServiceSpec{Project: "alpha", Port: 3000}), renamed),
		bornAt(seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}), renamed.Add(time.Hour)),
		bornAt(seedGroupService("alpha", "web-staging", "staging", "web"), renameDay),
		copyEnvOf("web"),
	}
	s := fakeServiceWithSecrets(t, nil, seeds...)
	if got := copyNames(t, s, "web"); len(got) != 0 {
		t.Fatalf("the new web owns %v, made before it", got)
	}
	s.repairRenames(ctx)
	if got := copyNames(t, s, "site"); len(got) != 0 {
		t.Fatalf("copies of site without a record of the rename = %v", got)
	}
	s.ServiceRenames = func(context.Context, string) ([]ServiceRename, error) {
		return []ServiceRename{{From: "web", To: "site", At: renamed.Add(time.Second)}}, nil
	}
	s.repairRenames(ctx)
	if got := copyNames(t, s, "site"); len(got) != 1 {
		t.Fatalf("copies of site after the repair = %v, want its staging", got)
	}
	if _, err := s.Kube.ResolveServiceEnv(ctx, "kuso", "alpha", "site", "staging"); err != nil {
		t.Error(err)
	}
}

// The bin's next sweep would stop the copy, and the purge delete its data.
func TestStrandedCopyIsNotGivenToABinnedService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	renamed := renameDay.Add(2 * time.Hour)
	site := bornAt(seedService("alpha", "site", kube.KusoServiceSpec{Project: "alpha", Port: 3000}), renamed)
	site.obj.SetAnnotations(map[string]string{kube.AnnInBin: "item"})
	s := fakeServiceWithSecrets(t, nil, seedProject("alpha", kube.KusoProjectSpec{}), site,
		bornAt(seedGroupService("alpha", "web-staging", "staging", "web"), renameDay), copyEnvOf("web"))
	s.ServiceRenames = func(context.Context, string) ([]ServiceRename, error) {
		return []ServiceRename{{From: "web", To: "site", At: renamed.Add(time.Second)}}, nil
	}
	s.repairRenames(ctx)
	if got := copyNames(t, s, "site"); len(got) != 0 {
		t.Errorf("the binned site was given %v", got)
	}
}

func TestRenameMovesTheDeployHook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil, seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"))
	b := builds.New(s.Kube, "kuso")
	tok, err := b.EnsureDeployHook(ctx, "alpha", "web", false)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.RenameService(ctx, "alpha", "web", "site")
	if err != nil {
		t.Fatal(err)
	}
	if r := res.References.Remaining; len(r) != 1 || r[0].Kind != "deploy hook" {
		t.Errorf("remaining = %+v, want the deploy hook", r)
	}
	if got, _ := b.DeployHookToken(ctx, "alpha", "site"); got != tok {
		t.Error("the hook did not move to site")
	}
	if got, _ := b.DeployHookToken(ctx, "alpha", "web"); got != "" {
		t.Error("the next service named web would have site's hook")
	}
}
