package builds

import (
	"context"
	"log/slog"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

func targetEnvFixture(t *testing.T) *Service {
	t.Helper()
	return fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		seedLabelledEnv("alpha", "web", "alpha-web-production", "production", "main"),
		seedLabelledEnv("alpha", "web", "alpha-web-staging", "staging", "main"),
		typedSeed(kube.GVRServices, "KusoService", &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-worker", Namespace: "kuso"},
			Spec:       kube.KusoServiceSpec{Project: "alpha", Runtime: "worker", FromService: "web"},
		}),
		seedLabelledEnv("alpha", "worker", "alpha-worker-production", "production", "main"),
		seedLabelledEnv("alpha", "worker", "alpha-worker-staging", "staging", "main"),
		typedSeed(kube.GVRCrons, "KusoCron", &kube.KusoCron{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-sweep", Namespace: "kuso"},
			Spec: kube.KusoCronSpec{Project: "alpha", Service: "alpha-web", Kind: "service",
				Image: &kube.KusoImage{Repository: "r", Tag: "old"}},
		}),
	)
}

// promoteAs makes a build through Create (so the stamp is the real one)
// and promotes it under tag.
func promoteAs(t *testing.T, s *Service, req CreateBuildRequest, tag string) *kube.KusoBuild {
	t.Helper()
	ctx := context.Background()
	b, err := s.Create(ctx, "alpha", "web", req)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	b.Spec.Image = &kube.KusoImage{Repository: "r", Tag: tag}
	p := &Poller{Svc: s, Logger: slog.Default()}
	if _, err := p.promoteImageCount(ctx, "kuso", b); err != nil {
		t.Fatalf("promote: %v", err)
	}
	return b
}

func sweepTag(t *testing.T, s *Service) string {
	t.Helper()
	c, err := s.Kube.GetKusoCron(context.Background(), "kuso", "alpha-sweep")
	if err != nil {
		t.Fatal(err)
	}
	return c.Spec.Image.Tag
}

// H1: production and staging both track main; a build asked for staging
// deployed production too.
func TestPromote_EnvScopedBuildReachesOnlyThatEnv(t *testing.T) {
	t.Parallel()
	s := targetEnvFixture(t)
	b := promoteAs(t, s, CreateBuildRequest{Env: "staging"}, "stg")
	for name, want := range map[string]string{
		"alpha-web-staging": "stg", "alpha-web-production": "",
		"alpha-worker-staging": "stg", "alpha-worker-production": "",
	} {
		if got := envTag(t, s, name); got != want {
			t.Errorf("%s tag = %q, want %q", name, got, want)
		}
	}
	if got := sweepTag(t, s); got != "old" {
		t.Errorf("staging build moved the production cron to %q", got)
	}
	got := lookupBuildTargets(context.Background(), s.Kube, "kuso", "kuso", b)
	if len(got) != 1 || got[0].Env != "staging" {
		t.Errorf("build targets = %+v, want staging only", got)
	}
}

func TestPromote_ProductionScopedBuildLeavesStaging(t *testing.T) {
	t.Parallel()
	s := targetEnvFixture(t)
	promoteAs(t, s, CreateBuildRequest{Env: "production"}, "prod")
	if got := envTag(t, s, "alpha-web-staging"); got != "" {
		t.Errorf("staging tag = %q, want untouched", got)
	}
	if got := envTag(t, s, "alpha-web-production"); got != "prod" {
		t.Errorf("production tag = %q", got)
	}
	if got := sweepTag(t, s); got != "prod" {
		t.Errorf("production cron tag = %q, want prod", got)
	}
}

func TestPromote_UnscopedBuildReachesEveryEnvOnTheBranch(t *testing.T) {
	t.Parallel()
	s := targetEnvFixture(t)
	promoteAs(t, s, CreateBuildRequest{Branch: "main"}, "all")
	for _, name := range []string{"alpha-web-staging", "alpha-web-production", "alpha-worker-staging", "alpha-worker-production"} {
		if got := envTag(t, s, name); got != "all" {
			t.Errorf("%s tag = %q, want all", name, got)
		}
	}
}

// A staging-only build must not stand in for a deploy of the branch.
func TestCreate_EnvScopedBuildDoesNotCoalesceWithBranchBuild(t *testing.T) {
	t.Parallel()
	s := targetEnvFixture(t)
	ctx := context.Background()
	if _, err := s.Create(ctx, "alpha", "web", CreateBuildRequest{Env: "staging"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond) // build names carry the millisecond
	out, err := s.CreateWithOutcome(ctx, "alpha", "web", CreateBuildRequest{Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Existing {
		t.Error("branch build coalesced into the staging-only build")
	}
}

// A staging-only build is not the branch's deploy: it neither makes an
// older push redundant nor cancels one held for its siblings.
func TestEnvScopedBuildDoesNotSupersedeBranchBuild(t *testing.T) {
	t.Parallel()
	s := targetEnvFixture(t)
	ctx := context.Background()
	b, err := s.Create(ctx, "alpha", "web", CreateBuildRequest{Env: "staging", Ref: "abcdef0123456789abcdef0123456789abcdef01", TriggeredBy: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.builtCommits(ctx, "kuso", "alpha", "web", "main", "1111110123456789abcdef0123456789abcdef01", "main"); len(got) != 0 {
		t.Errorf("builtCommits = %v, want none", got)
	}
	plain := &kube.KusoBuild{Spec: b.Spec}
	if samePromotionScope(plain, b) {
		t.Error("env-scoped and branch builds share a promotion scope")
	}
}

func TestCreate_EnvScopedBuildBakesThatEnvsVars(t *testing.T) {
	t.Parallel()
	stg := seedStagingEnv("alpha", "web")
	if err := unstructured.SetNestedField(stg.obj.Object, "main", "spec", "branch"); err != nil {
		t.Fatal(err)
	}
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedServiceWithSecretEnv("alpha", "web", "alpha-db-conn", "url"),
		seedProductionEnv("alpha", "web"),
		stg,
	)
	mkSecret(t, s, "alpha-db-conn", "url", "postgres://PROD/db")
	mkSecret(t, s, "alpha-db-staging-conn", "url", "postgres://STAGING/db")
	got, err := s.Create(context.Background(), "alpha", "web", CreateBuildRequest{Env: "staging"})
	if err != nil {
		t.Fatal(err)
	}
	if v := got.Spec.BuildEnv["DATABASE_URL"]; v != BuildEnvSecretRef("alpha-db-staging-conn", "url") {
		t.Errorf("DATABASE_URL=%q, want staging's", v)
	}
}
