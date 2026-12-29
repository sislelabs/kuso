package projects

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

// ISO-02: a project CR and the children of home-namespace projects share one
// helm release namespace. The second of two equal names never installs; when
// that is the project, its pods run without NetworkPolicies.
func TestReleaseNames_ProjectAndHomeNamespaceChildren(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("ja", kube.KusoProjectSpec{BaseDomain: "ja.example.com"}),
		seedProject("ja-api", kube.KusoProjectSpec{}),
		seedService("ja", "web", kube.KusoServiceSpec{}),
		seedEnv("ja", "web", "production", "main", "my-web-production"),
		seedAddon("ja", "pg", "postgres"),
		seedCron("ja-nightly", kube.KusoCronSpec{Project: "ja"}),
	)
	for _, name := range []string{"my-web", "my-web-production", "ja-pg", "ja-nightly"} {
		if _, err := s.Create(ctx, CreateProjectRequest{Name: name}); !errors.Is(err, ErrConflict) {
			t.Errorf("project %s over another project's child: %v, want ErrConflict", name, err)
		}
	}
	if _, err := s.Create(ctx, CreateProjectRequest{Name: "ja-free"}); err != nil {
		t.Errorf("unrelated project refused: %v", err)
	}
	if _, err := s.AddService(ctx, "ja", CreateServiceRequest{Name: "api", Runtime: "image",
		Image: &ServiceImageSpec{Repository: "nginx"}}); !errors.Is(err, ErrConflict) {
		t.Errorf("service named like project ja-api: %v, want ErrConflict", err)
	}
	if err := CheckReleaseNameFree(ctx, s.Kube, "kuso-other", s.Namespace, "ja-api"); err != nil {
		t.Errorf("a project's own namespace can reuse the name: %v", err)
	}
}

// ISO-03: previews.baseDomain goes through the checks baseDomain does.
func TestUpdate_PreviewsBaseDomainIsChecked(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.example.com")
	ctx := context.Background()
	legacy := "victim.kuso.example.com"
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{Previews: &kube.KusoPreviewsSpec{Enabled: true}}),
		seedProject("old", kube.KusoProjectSpec{Previews: &kube.KusoPreviewsSpec{Enabled: true, BaseDomain: legacy}}),
	)
	set := func(project, v string) error {
		_, err := s.Update(ctx, project, UpdateProjectRequest{Previews: &UpdateProjectPreviewsSpec{BaseDomain: &v}})
		return err
	}
	for _, bad := range []string{"victim.kuso.example.com", "kuso.example.com", "shop.com\"\nx: y", "shop .com", "localhost", "com"} {
		if err := set("alpha", bad); !errors.Is(err, ErrConflict) && !errors.Is(err, ErrInvalid) {
			t.Errorf("previews.baseDomain %q: %v, want refused", bad, err)
		}
		if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{BaseDomain: &bad}); !errors.Is(err, ErrConflict) && !errors.Is(err, ErrInvalid) {
			t.Errorf("baseDomain %q: %v, want refused", bad, err)
		}
	}
	for _, ok := range []string{"alpha.kuso.example.com", "shop.com", ""} {
		if err := set("alpha", ok); err != nil {
			t.Errorf("previews.baseDomain %q refused: %v", ok, err)
		}
	}
	if err := set("old", legacy); err != nil {
		t.Errorf("re-saving an unchanged value: %v", err)
	}
}

// ISO-06: an env that would take another service's preview name.
func TestAddEnvironment_ReservesPreviewNames(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}), seedService("alpha", "web", kube.KusoServiceSpec{}))
	if _, err := s.AddEnvironment(context.Background(), "alpha", "web", CreateEnvRequest{Name: "x-pr-1", Branch: "main"}); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrConflict) {
		t.Errorf("env x-pr-1: %v, want refused", err)
	}
}
