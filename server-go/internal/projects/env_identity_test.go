package projects

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// seedMigratedEnv is a staging env in the shape a P4 migration leaves it:
// the copy's CR name, the base service's labels and spec.service, and its
// own managed Secrets named by annotation.
func seedMigratedEnv(project, service, scope string, from []string, vars ...kube.KusoEnvVar) seed {
	copyShort := service + "-" + scope
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", "", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: project + "-" + copyShort + "-production", Namespace: "kuso",
			Labels: map[string]string{labelProject: project, labelService: service, labelEnv: scope},
			Annotations: map[string]string{
				kube.AnnManagedSecrets: kube.ServiceSecretName(project, copyShort) + "," + kube.EnvSecretName(project, copyShort, scope),
			},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project: project, Service: serviceCRName(project, service), Kind: "custom",
			EnvFromSecrets: from, EnvVars: vars,
		},
	})
}

// R2: a cron of the base service scoped to staging follows the staging env,
// never production, and a legacy copy's cron keeps following its copy.
func TestRefreshServiceCrons_FollowsTheCronsEnvScope(t *testing.T) {
	prodFrom := []string{"alpha-db-conn", "alpha-web-secrets"}
	stagingFrom := []string{"alpha-db-staging-conn", "alpha-web-staging-secrets"}
	prod := seedEnvSpec("alpha", "web", "production", "alpha-web-production", kube.KusoEnvironmentSpec{Kind: "production", EnvFromSecrets: prodFrom})
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		prod,
		seedMigratedEnv("alpha", "web", "staging", stagingFrom),
		seedCron("alpha-web-nightly", kube.KusoCronSpec{Project: "alpha", Service: "alpha-web", EnvScope: "production"}),
		seedCron("alpha-web-staging-nightly", kube.KusoCronSpec{Project: "alpha", Service: "alpha-web", EnvScope: "staging"}),
		seedCron("alpha-web-old", kube.KusoCronSpec{Project: "alpha", Service: "alpha-web"}),
	)
	ctx := context.Background()
	if err := s.RefreshProjectCrons(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"alpha-web-nightly":         prodFrom,
		"alpha-web-staging-nightly": stagingFrom,
		"alpha-web-old":             prodFrom,
	}
	for name, from := range want {
		c, err := s.Kube.GetKusoCron(ctx, "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(c.Spec.EnvFromSecrets, from) {
			t.Errorf("%s envFrom = %v, want %v", name, c.Spec.EnvFromSecrets, from)
		}
	}
}

// R3: no name suffix says "production" or "group copy". A named env called
// pre-production is a named env; a migrated env keeps its group host by
// annotation; a legacy copy is recognised as its service's home env.
func TestWebHostForEnv_SchemeByIdentityNotNameSuffix(t *testing.T) {
	mk := func(name, svc, label string, ann map[string]string) *kube.KusoEnvironment {
		return &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{labelEnv: label}, Annotations: ann},
			Spec:       kube.KusoEnvironmentSpec{Service: svc, Kind: "custom"},
		}
	}
	base := "example.com"
	cases := []struct {
		env     *kube.KusoEnvironment
		service string
		want    string
	}{
		{mk("p-web-pre-production", "p-web", "pre-production", nil), "web", customEnvHost("web", "p", "pre-production", base)},
		{mk("p-web-staging-production", "p-web-staging", "staging", nil), "web-staging", buildEnvHost(base, "p", "web", "staging")},
		{mk("p-web-staging-production", "p-web", "staging", map[string]string{kube.AnnHostScheme: "group"}), "web", buildEnvHost(base, "p", "web", "staging")},
		{mk("p-web-staging", "p-web", "staging", nil), "web", customEnvHost("web", "p", "staging", base)},
	}
	for _, tc := range cases {
		if got := webHostForEnv(tc.env, "p", tc.service, base); got != tc.want {
			t.Errorf("%s (service %s): host %q, want %q", tc.env.Name, tc.env.Spec.Service, got, tc.want)
		}
	}
}

func TestMissingSiblingWarnings_FindsMigratedSiblingByLabel(t *testing.T) {
	t.Parallel()
	ref := ExpandServiceKey(ServiceRef{FQN: "alpha-api", NS: "kuso"}, "URL")
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{SharedEnvKeys: []string{}, EnvVars: []kube.KusoEnvVar{{Name: "API_URL", Value: ref}}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "api", "production", "main", "alpha-api-production"),
		seedMigratedEnv("alpha", "api", "staging", nil),
	)
	if got := s.NamedEnvInheritanceWarnings(context.Background(), "alpha", "web", "staging"); len(got) != 0 {
		t.Fatalf("api has a staging env (by label); warnings = %q", got)
	}
	if got := s.NamedEnvInheritanceWarnings(context.Background(), "alpha", "web", "qa"); len(got) != 1 {
		t.Fatalf("api has no qa env; warnings = %q", got)
	}
}

func TestPreviewPRNumberOf_ReadsTheLabelOfTheCR(t *testing.T) {
	t.Parallel()
	named := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "p-web-pr-7", Labels: map[string]string{labelEnv: "pr-7"}}}
	if got := previewPRNumberOf(named, named.Name, "p-web"); got != "" {
		t.Errorf("a named env read as PR %q", got)
	}
	preview := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "p-web-pr-7", Labels: map[string]string{labelEnv: "preview-pr-7"}}}
	if got := previewPRNumberOf(preview, preview.Name, "p-web"); got != "7" {
		t.Errorf("preview PR = %q, want 7", got)
	}
	if got := previewPRNumberOf(nil, "p-web-pr-9", "p-web"); got != "9" {
		t.Errorf("gone CR falls back to its name: %q", got)
	}
}
