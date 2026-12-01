package addons

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// connKeys must say what the chart publishes, or a new addon would be mounted
// over variables a service already has.
func TestConnKeysMatchChart(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("..", "..", "..", "operator", "helm-charts", "kusoaddon", "templates")
	key := regexp.MustCompile(`(?m)^ +([A-Z][A-Z0-9_]+): `)
	conn := regexp.MustCompile(`(?m)^  name: (\{\{ include "kusoaddon\.connSecretName" \. \}\}|\{\{ \$secretName \}\})`)
	for _, kind := range SupportedKinds {
		got := map[string]bool{}
		for _, file := range []string{kind + ".yaml", kind + "-ha.yaml"} {
			raw, err := os.ReadFile(filepath.Join(dir, file))
			if os.IsNotExist(err) && strings.HasSuffix(file, "-ha.yaml") {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, doc := range strings.Split(string(raw), "\n---") {
				if !strings.Contains(doc, "kind: Secret") || !conn.MatchString(doc) {
					continue
				}
				for _, m := range key.FindAllStringSubmatch(doc, -1) {
					got[m[1]] = true
				}
			}
		}
		want := slices.Clone(connKeys[kind])
		slices.Sort(want)
		have := []string{}
		for k := range got {
			have = append(have, k)
		}
		slices.Sort(have)
		if !slices.Equal(have, want) {
			t.Errorf("%s: chart publishes %v, connKeys has %v", kind, have, want)
		}
	}
}

func mountsOf(t *testing.T, s *Service, env string) []string {
	t.Helper()
	e, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", env)
	if err != nil {
		t.Fatal(err)
	}
	return e.Spec.EnvFromSecrets
}

// No way of adding an addon may take over a variable a running service has.
func TestAdd_NeverRepointsARunningService(t *testing.T) {
	t.Parallel()
	const env = "alpha-web-production"
	cases := []struct {
		name    string
		mounted []string
		addons  []seed
		secrets map[string]map[string]string
		req     CreateAddonRequest
		mounts  bool
	}{
		{name: "second postgres", mounted: []string{"alpha-db-conn"}, addons: []seed{seedLabeledAddon("alpha", "db", "postgres")},
			req: CreateAddonRequest{Name: "db3", Kind: "postgres"}},
		{name: "second postgres sorting first", mounted: []string{"alpha-db-conn"}, addons: []seed{seedLabeledAddon("alpha", "db", "postgres")},
			req: CreateAddonRequest{Name: "analytics", Kind: "postgres"}},
		{name: "another engine with DATABASE_URL", mounted: []string{"alpha-db-conn"}, addons: []seed{seedLabeledAddon("alpha", "db", "postgres")},
			req: CreateAddonRequest{Name: "docs", Kind: "mongodb"}},
		{name: "valkey next to redis", mounted: []string{"alpha-cache-conn"}, addons: []seed{seedLabeledAddon("alpha", "cache", "redis")},
			req: CreateAddonRequest{Name: "kv", Kind: "valkey"}},
		{name: "external", mounted: []string{"alpha-db-conn"}, addons: []seed{seedLabeledAddon("alpha", "db", "postgres")},
			req: CreateAddonRequest{Name: "ext", Kind: "postgres", ExternalCredentials: map[string]string{"DATABASE_URL": "postgres://x"}}},
		{name: "service's own secret", mounted: []string{"alpha-web-secrets"}, secrets: map[string]map[string]string{"alpha-web-secrets": {"DATABASE_URL": "postgres://x"}},
			req: CreateAddonRequest{Name: "db", Kind: "postgres"}},
		{name: "shared secret", mounted: []string{"alpha-shared"}, secrets: map[string]map[string]string{"alpha-shared": {"REDIS_URL": "redis://x"}},
			req: CreateAddonRequest{Name: "cache", Kind: "redis"}},
		{name: "external addon with a key of its own", mounted: []string{"alpha-ext-conn"}, addons: []seed{seedAddonCR("alpha-ext", map[string]string{kube.LabelProject: "alpha"}, nil,
			kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", External: &kube.KusoAddonExternal{SecretName: "theirs"}})},
			secrets: map[string]map[string]string{"alpha-ext-conn": {"REDIS_URL": "redis://x"}}, req: CreateAddonRequest{Name: "cache", Kind: "redis"}},
		{name: "first database", mounted: []string{"alpha-cache-conn", "alpha-web-secrets"}, addons: []seed{seedLabeledAddon("alpha", "cache", "redis")},
			secrets: map[string]map[string]string{"alpha-web-secrets": {"PORT": "1"}}, req: CreateAddonRequest{Name: "db", Kind: "postgres"}, mounts: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := fakeServiceWithSecrets(t, append([]seed{seedProj("alpha"),
				seedEnvWithSecrets("alpha", "web", "production", env, nil, tc.mounted)}, tc.addons...)...)
			for name, data := range tc.secrets {
				seedSecret(t, s, name, nil, data)
			}
			a, err := s.Add(ctx, "alpha", tc.req)
			if err != nil {
				t.Fatal(err)
			}
			if a.AutoMounts() != tc.mounts {
				t.Errorf("AutoMounts = %t, want %t (%q)", a.AutoMounts(), tc.mounts, a.Annotations[kube.AnnotationMountOnRequest])
			}
			check := func(when string) {
				t.Helper()
				if got := slices.Contains(mountsOf(t, s, env), a.Name+"-conn"); got != tc.mounts {
					t.Errorf("%s: mounted = %t, want %t (%v)", when, got, tc.mounts, mountsOf(t, s, env))
				}
			}
			check("after add")
			if err := s.RefreshEnvSecrets(ctx, "alpha"); err != nil {
				t.Fatal(err)
			}
			check("after refresh")
			if _, err := s.Add(ctx, "alpha", CreateAddonRequest{Name: "mq", Kind: "nats"}); err != nil {
				t.Fatal(err)
			}
			check("after another addon")
			for _, n := range tc.mounted {
				if !slices.Contains(mountsOf(t, s, env), n) {
					t.Errorf("%s no longer mounted: %v", n, mountsOf(t, s, env))
				}
			}
			auto, err := s.AutoMountConnSecrets(ctx, "alpha")
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(auto, a.Name+"-conn") != tc.mounts {
				t.Errorf("a new env would start from %v", auto)
			}
		})
	}
}

// Two adds that raced past each other's check.
func TestRefresh_RacedSecondDatabaseIsNotMounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	older := seedLabeledAddon("alpha", "zz", "postgres")
	older.obj.SetCreationTimestamp(metav1.NewTime(time.Unix(100, 0)))
	newer := seedLabeledAddon("alpha", "aa", "postgres")
	newer.obj.SetCreationTimestamp(metav1.NewTime(time.Unix(200, 0)))
	for name, mounted := range map[string][]string{"neither mounted yet": nil, "older mounted": {"alpha-zz-conn"}} {
		s := fakeService(t, seedProj("alpha"), older, newer, seedEnvWithSecrets("alpha", "web", "production", "alpha-web-production", nil, mounted))
		if err := s.RefreshEnvSecrets(ctx, "alpha"); err != nil {
			t.Fatal(err)
		}
		got := mountsOf(t, s, "alpha-web-production")
		if !slices.Contains(got, "alpha-zz-conn") || slices.Contains(got, "alpha-aa-conn") {
			t.Errorf("%s: %v", name, got)
		}
		cr, err := s.Kube.GetKusoAddon(ctx, "kuso", "alpha-aa")
		if err != nil {
			t.Fatal(err)
		}
		held, err := s.holdIfRaced(ctx, "kuso", "alpha", cr)
		if err != nil || held.AutoMounts() {
			t.Errorf("%s: the newer one must wait for a subscription (%v)", name, err)
		}
		cr, _ = s.Kube.GetKusoAddon(ctx, "kuso", "alpha-zz")
		if kept, err := s.holdIfRaced(ctx, "kuso", "alpha", cr); err != nil || !kept.AutoMounts() {
			t.Errorf("%s: the older one must stay mounted (%v)", name, err)
		}
	}
}

// Pods that mount two such addons from before this rule keep both.
func TestRefresh_KeepsWhatIsMounted(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"), seedLabeledAddon("alpha", "db", "postgres"), seedLabeledAddon("alpha", "analytics", "postgres"),
		seedEnvWithSecrets("alpha", "web", "production", "alpha-web-production", nil, []string{"alpha-db-conn", "alpha-analytics-conn"}))
	if err := s.RefreshEnvSecrets(context.Background(), "alpha"); err != nil {
		t.Fatal(err)
	}
	if got := mountsOf(t, s, "alpha-web-production"); len(got) < 2 || got[0] != "alpha-db-conn" || got[1] != "alpha-analytics-conn" {
		t.Errorf("%v", got)
	}
}

// An env made to have its own addons gets a copy of one added later, and
// production's only if it was made to share.
func TestAdd_ReachesNamedEnvsAsTheirOwnCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	named := func(env string, own bool) seed {
		sd := seedEnvWithSecrets("alpha", "web", env, "alpha-web-"+env, nil, nil)
		if own {
			sd.obj.SetAnnotations(map[string]string{AnnotationOwnAddons: "true"})
		}
		return sd
	}
	s := fakeService(t, seedProj("alpha"), seedEnv("alpha", "web", "production", "alpha-web-production"), named("staging", true), named("qa", false))
	var asked []string
	s.CloneForEnv = func(ctx context.Context, project, env string, kinds []string) error {
		asked = append(asked, env+":"+strings.Join(kinds, ","))
		_, err := s.Add(ctx, project, CreateAddonRequest{Name: "db-" + env, Kind: "postgres",
			ExtraLabels: map[string]string{kube.LabelEnv: env}, ExtraAnnotations: map[string]string{"kuso.sislelabs.com/env-group-source-addon": "alpha-db"}})
		return err
	}
	a, err := s.Add(ctx, "alpha", CreateAddonRequest{Name: "db", Kind: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"staging:postgres"}) {
		t.Errorf("copies asked for: %v", asked)
	}
	if got := mountsOf(t, s, "alpha-web-staging"); slices.Contains(got, "alpha-db-conn") || !slices.Contains(got, "alpha-db-staging-conn") {
		t.Errorf("staging: %v", got)
	}
	if got := mountsOf(t, s, "alpha-web-production"); !slices.Contains(got, "alpha-db-conn") {
		t.Errorf("production: %v", got)
	}
	if got, err := s.NamedEnvsMounting(ctx, "alpha", a); err != nil || !slices.Equal(got, []string{"web-qa"}) {
		t.Errorf("shared with %v, %v", got, err)
	}

	s.CloneForEnv = nil
	for kind, want := range map[string]bool{"nats": false, "mailpit": true} {
		if _, err := s.Add(ctx, "alpha", CreateAddonRequest{Name: kind, Kind: kind}); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(mountsOf(t, s, "alpha-web-staging"), "alpha-"+kind+"-conn"); got != want {
			t.Errorf("staging mounts production's %s: %t", kind, got)
		}
	}
}

// A named env sharing two buckets mounts both through read-only Secrets.
func TestRefresh_KeepsReadOnlyBuckets(t *testing.T) {
	t.Parallel()
	env := seedEnvWithSecrets("alpha", "web", "qa", "alpha-web-qa", nil, []string{"alpha-files-readonly", "alpha-media-readonly"})
	env.obj.SetAnnotations(map[string]string{AnnotationSharedS3ReadOnly: "true"})
	s := fakeService(t, seedProj("alpha"), seedLabeledAddon("alpha", "files", "s3"), seedLabeledAddon("alpha", "media", "s3"), env)
	if err := s.RefreshEnvSecrets(context.Background(), "alpha"); err != nil {
		t.Fatal(err)
	}
	got := mountsOf(t, s, "alpha-web-qa")
	if !slices.Contains(got, "alpha-files-readonly") || !slices.Contains(got, "alpha-media-readonly") {
		t.Errorf("%v", got)
	}
}
