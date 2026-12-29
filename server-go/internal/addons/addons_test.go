package addons

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

type seed struct {
	gvr schema.GroupVersionResource
	obj *unstructured.Unstructured
}

func fakeService(t *testing.T, seeds ...seed) *Service {
	t.Helper()
	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		kube.GVRProjects:     "KusoProjectList",
		kube.GVRServices:     "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons:       "KusoAddonList",
		kube.GVRCrons:        "KusoCronList",
		GVRCNPGCluster:       "ClusterList",
	})
	for _, s := range seeds {
		if err := dyn.Tracker().Create(s.gvr, s.obj, "kuso"); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	// The fake lists sorted by name; the informer cache production reads
	// has no fixed order. Reverse addon lists so code that forgets to sort
	// shows it.
	dyn.PrependReactor("list", kube.GVRAddons.Resource, func(a k8stesting.Action) (bool, runtime.Object, error) {
		_, obj, err := k8stesting.ObjectReaction(dyn.Tracker())(a)
		if err != nil {
			return true, nil, err
		}
		if l, ok := obj.(*unstructured.UnstructuredList); ok {
			slices.Reverse(l.Items)
		}
		return true, obj, nil
	})
	return &Service{Kube: &kube.Client{Dynamic: dyn}, Namespace: "kuso"}
}

func typedSeed(gvr schema.GroupVersionResource, kind string, obj any) seed {
	m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
	if u.GetNamespace() == "" {
		u.SetNamespace("kuso")
	}
	return seed{gvr: gvr, obj: u}
}

func seedProj(name string) seed {
	return typedSeed(kube.GVRProjects, "KusoProject", &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec:       kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}},
	})
}

func seedEnv(project, service, kind, name string) seed {
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels: map[string]string{
				"kuso.sislelabs.com/project": project,
				"kuso.sislelabs.com/service": service,
				"kuso.sislelabs.com/env":     kind,
			},
		},
		Spec: kube.KusoEnvironmentSpec{Project: project, Service: project + "-" + service, Kind: kind},
	})
}

func TestAddonName(t *testing.T) {
	t.Parallel()
	if got := addonCRName("alpha", "pg"); got != "alpha-pg" {
		t.Errorf("addonCRName: %q", got)
	}
	if got := addonCRName("alpha", "alpha-pg"); got != "alpha-pg" {
		t.Errorf("addonCRName already-prefixed: %q", got)
	}
	if got := connSecretName("alpha-pg"); got != "alpha-pg-conn" {
		t.Errorf("connSecretName: %q", got)
	}
}

func TestAdd_RefreshesEnvSecrets(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		seedEnv("alpha", "web", "production", "alpha-web-production"),
	)

	told := 0
	s.MountsChanged = func(context.Context, string) error { told++; return nil }
	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if told == 0 {
		t.Error("what copies its mounts from the envs was not told")
	}

	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatalf("get env: %v", err)
	}
	want := []string{
		"alpha-pg-conn",
		"alpha-shared",
		"kuso-instance-shared",
		"alpha-web-secrets",
		"alpha-web-production-secrets",
	}
	got := envCR.Spec.EnvFromSecrets
	if len(got) != len(want) {
		t.Fatalf("envFromSecrets = %+v, want exactly %+v", got, want)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			if g == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("envFromSecrets %+v missing %q", got, w)
		}
	}
}

func TestAdd_DuplicateRejected(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg", Namespace: "kuso"},
			Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"},
		}),
	)
	_, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres"})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("got %v", err)
	}
}

func TestAdd_MissingFields(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	_, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg"}) // missing kind
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("got %v", err)
	}
}

// TestRefreshEnvSecrets_ExplicitExtraSurvivesStaleList reproduces the
// addon-add read-after-write race: the addon label-list does not yet
// return the just-created addon (here: no addon seeded at all), but
// the explicit extraConnSecrets argument must still land in every
// env's envFromSecrets.
func TestRefreshEnvSecrets_ExplicitExtraSurvivesStaleList(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		seedEnv("alpha", "web", "production", "alpha-web-production"),
	)
	if err := s.refreshEnvSecrets(context.Background(), "alpha", "alpha-cache-conn"); err != nil {
		t.Fatalf("refreshEnvSecrets: %v", err)
	}
	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatalf("get env: %v", err)
	}
	found := false
	for _, g := range envCR.Spec.EnvFromSecrets {
		if g == "alpha-cache-conn" {
			found = true
		}
	}
	if !found {
		t.Fatalf("envFromSecrets %+v missing explicitly-passed alpha-cache-conn", envCR.Spec.EnvFromSecrets)
	}
}

// TestRefreshEnvSecrets_ExtraNotDuplicated confirms an extra conn
// secret that the addon list ALSO returns appears exactly once.
func TestRefreshEnvSecrets_ExtraNotDuplicated(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		seedEnv("alpha", "web", "production", "alpha-web-production"),
	)
	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := s.refreshEnvSecrets(context.Background(), "alpha", "alpha-pg-conn"); err != nil {
		t.Fatalf("refreshEnvSecrets: %v", err)
	}
	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatalf("get env: %v", err)
	}
	count := 0
	for _, g := range envCR.Spec.EnvFromSecrets {
		if g == "alpha-pg-conn" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("alpha-pg-conn appears %d times in %+v, want exactly 1", count, envCR.Spec.EnvFromSecrets)
	}
}

// TestRefreshEnvSecrets_ExcludeDropsStaleConn is the DATA-1 regression:
// when the addon label-list is stale and still returns an addon we just
// deleted, the exclude set must keep its conn secret OUT of every env's
// envFromSecrets (otherwise pods keep a dangling ref that fails
// CreateContainerConfigError once the conn secret is GC'd).
func TestRefreshEnvSecrets_ExcludeDropsStaleConn(t *testing.T) {
	t.Parallel()
	// Seed the addon (simulating the stale cache still listing it) and an
	// env. A plain refresh would mount alpha-pg-conn; the exclude must
	// drop it.
	s := fakeService(t,
		seedProj("alpha"),
		seedEnv("alpha", "web", "production", "alpha-web-production"),
		typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg", Namespace: "kuso", Labels: map[string]string{"kuso.sislelabs.com/project": "alpha"}},
			Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"},
		}),
	)
	if err := s.refreshEnvSecretsFiltered(context.Background(), "alpha", nil, map[string]bool{"alpha-pg-conn": true}); err != nil {
		t.Fatalf("refreshEnvSecretsFiltered: %v", err)
	}
	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatalf("get env: %v", err)
	}
	for _, g := range envCR.Spec.EnvFromSecrets {
		if g == "alpha-pg-conn" {
			t.Fatalf("excluded alpha-pg-conn still present in %+v", envCR.Spec.EnvFromSecrets)
		}
	}
}

func TestDelete_RefreshesEnvSecrets(t *testing.T) {
	t.Parallel()
	// Two addons; delete one and confirm env secret list shrinks to the
	// remaining one.
	s := fakeService(t,
		seedProj("alpha"),
		typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg", Namespace: "kuso", Labels: map[string]string{"kuso.sislelabs.com/project": "alpha"}},
			Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"},
		}),
		typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-redis", Namespace: "kuso", Labels: map[string]string{"kuso.sislelabs.com/project": "alpha"}},
			Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "redis"},
		}),
		seedEnv("alpha", "web", "production", "alpha-web-production"),
	)

	told := 0
	s.MountsChanged = func(context.Context, string) error { told++; return nil }
	if err := s.Delete(context.Background(), "alpha", "pg"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if told == 0 {
		t.Error("what copies its mounts from the envs was not told")
	}
	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatalf("get env: %v", err)
	}
	want := []string{
		"alpha-redis-conn",
		"alpha-shared",
		"kuso-instance-shared",
		"alpha-web-secrets",
		"alpha-web-production-secrets",
	}
	got := envCR.Spec.EnvFromSecrets
	if len(got) != len(want) {
		t.Fatalf("envFromSecrets after delete = %+v, want exactly %+v", got, want)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			if g == w {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("envFromSecrets after delete %+v missing %q", got, w)
		}
	}
}

func TestRefreshEnvSecrets_KeepsSharedSecrets(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		seedEnv("alpha", "web", "production", "alpha-web-production"),
	)

	// Adding an addon triggers RefreshEnvSecrets.
	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres"}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatalf("get env: %v", err)
	}

	// The fan-out must keep BOTH shared-secret entries, not just the
	// addon conn-secret. This is the regression guard for the bug
	// where envFromSecrets was replaced with addon-conn-secrets only.
	has := func(name string) bool {
		for _, s := range envCR.Spec.EnvFromSecrets {
			if s == name {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		"alpha-pg-conn",
		"alpha-shared",
		"kuso-instance-shared",
		"alpha-web-secrets",
		"alpha-web-production-secrets",
	} {
		if !has(want) {
			t.Errorf("envFromSecrets missing %q: %+v", want, envCR.Spec.EnvFromSecrets)
		}
	}
}

func TestRefreshEnvSecrets_PerServiceIsolation(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		seedEnv("alpha", "web", "production", "alpha-web-production"),
		seedEnv("alpha", "api", "production", "alpha-api-production"),
	)

	// Adding an addon triggers RefreshEnvSecrets across every env.
	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres"}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	has := func(list []string, name string) bool {
		for _, s := range list {
			if s == name {
				return true
			}
		}
		return false
	}

	webEnv, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatalf("get web env: %v", err)
	}
	apiEnv, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-api-production")
	if err != nil {
		t.Fatalf("get api env: %v", err)
	}

	// Each env carries ITS OWN service secret, and not the sibling's.
	if !has(webEnv.Spec.EnvFromSecrets, "alpha-web-secrets") {
		t.Errorf("web env missing alpha-web-secrets: %+v", webEnv.Spec.EnvFromSecrets)
	}
	if has(webEnv.Spec.EnvFromSecrets, "alpha-api-secrets") {
		t.Errorf("web env wrongly has alpha-api-secrets: %+v", webEnv.Spec.EnvFromSecrets)
	}
	if !has(apiEnv.Spec.EnvFromSecrets, "alpha-api-secrets") {
		t.Errorf("api env missing alpha-api-secrets: %+v", apiEnv.Spec.EnvFromSecrets)
	}
	if has(apiEnv.Spec.EnvFromSecrets, "alpha-web-secrets") {
		t.Errorf("api env wrongly has alpha-web-secrets: %+v", apiEnv.Spec.EnvFromSecrets)
	}
}

func TestDelete_NotFound(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	if err := s.Delete(context.Background(), "alpha", "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func seedAddon(project, name, kind string) seed {
	return typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: project + "-" + name, Namespace: "kuso"},
		Spec:       kube.KusoAddonSpec{Project: project, Kind: kind},
	})
}

// TestUpdate_BackupRoundTrip covers the v0.7.53 addition: backup
// schedule + retention are settable via UpdateAddonRequest, no longer
// kubectl-patch-only. Three sub-cases exercise the validator + the
// disable path.
func TestUpdate_BackupRoundTrip(t *testing.T) {
	t.Parallel()
	t.Run("set schedule + retention", func(t *testing.T) {
		s := fakeService(t,
			seedProj("alpha"),
			seedAddon("alpha", "pg", "postgres"),
		)
		sched, ret := "0 3 * * *", 14
		got, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{
			Backup: &UpdateBackupPatch{Schedule: &sched, RetentionDays: &ret},
		})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if got.Spec.Backup == nil || got.Spec.Backup.Schedule != "0 3 * * *" || got.Spec.Backup.RetentionDays != 14 {
			t.Errorf("backup not persisted: %+v", got.Spec.Backup)
		}
	})

	t.Run("kind without a backup producer rejected", func(t *testing.T) {
		s := fakeService(t,
			seedProj("alpha"),
			seedAddon("alpha", "ch", "clickhouse"),
		)
		sched := "0 3 * * *"
		_, err := s.Update(context.Background(), "alpha", "ch", UpdateAddonRequest{
			Backup: &UpdateBackupPatch{Schedule: &sched},
		})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "no backup producer for kind clickhouse") {
			t.Fatalf("got %v, want ErrInvalid naming the kind", err)
		}
	})

	t.Run("empty schedule disables", func(t *testing.T) {
		s := fakeService(t,
			seedProj("alpha"),
			typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg", Namespace: "kuso"},
				Spec: kube.KusoAddonSpec{
					Project: "alpha",
					Kind:    "postgres",
					Backup:  &kube.KusoBackup{Schedule: "0 3 * * *", RetentionDays: 14},
				},
			}),
		)
		empty := ""
		got, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{
			Backup: &UpdateBackupPatch{Schedule: &empty},
		})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if got.Spec.Backup.Schedule != "" {
			t.Errorf("schedule not cleared: %q", got.Spec.Backup.Schedule)
		}
		if got.Spec.Backup.RetentionDays != 14 {
			t.Errorf("retention got clobbered: %d", got.Spec.Backup.RetentionDays)
		}
	})

	t.Run("malformed schedule rejected", func(t *testing.T) {
		s := fakeService(t,
			seedProj("alpha"),
			seedAddon("alpha", "pg", "postgres"),
		)
		bad := "every monday"
		_, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{
			Backup: &UpdateBackupPatch{Schedule: &bad},
		})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("want ErrInvalid, got %v", err)
		}
	})

	t.Run("retention out of range", func(t *testing.T) {
		s := fakeService(t,
			seedProj("alpha"),
			seedAddon("alpha", "pg", "postgres"),
		)
		neg := -1
		if _, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{
			Backup: &UpdateBackupPatch{RetentionDays: &neg},
		}); !errors.Is(err, ErrInvalid) {
			t.Errorf("negative: want ErrInvalid, got %v", err)
		}
		huge := 99999
		if _, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{
			Backup: &UpdateBackupPatch{RetentionDays: &huge},
		}); !errors.Is(err, ErrInvalid) {
			t.Errorf("huge: want ErrInvalid, got %v", err)
		}
	})
}

// TestUpdate_TogglesPooler covers the opt-in PgBouncer pooler toggle:
// spec.pooler.enabled is settable via UpdateAddonRequest in both
// directions, lazy-initialising the pooler block on first set.
func TestUpdate_TogglesPooler(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		seedAddon("alpha", "pg", "postgres"),
	)

	enabled := true
	got, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{
		Pooler: &AddonPoolerPatch{Enabled: &enabled},
	})
	if err != nil {
		t.Fatalf("Update enable: %v", err)
	}
	if got.Spec.Pooler == nil || !got.Spec.Pooler.Enabled {
		t.Errorf("pooler not enabled: %+v", got.Spec.Pooler)
	}

	disabled := false
	got, err = s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{
		Pooler: &AddonPoolerPatch{Enabled: &disabled},
	})
	if err != nil {
		t.Fatalf("Update disable: %v", err)
	}
	if got.Spec.Pooler == nil || got.Spec.Pooler.Enabled {
		t.Errorf("pooler not disabled: %+v", got.Spec.Pooler)
	}
}

// TestUpdate_TLS covers the tls flip on a live postgres addon: safe per
// EDIT_SAFETY.md (pod template + conn secret only; the data PVC is
// untouched), so Update accepts it — validated the same way Add does
// (postgres-only, "disable"/"require"). Before this, the only way to
// flip tls was a raw kubectl patch.
func TestUpdate_TLS(t *testing.T) {
	t.Parallel()
	t.Run("flip disable→require on postgres", func(t *testing.T) {
		s := fakeService(t,
			seedProj("alpha"),
			seedAddon("alpha", "pg", "postgres"),
		)
		req := "require"
		got, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{TLS: &req})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if got.Spec.TLS != "require" {
			t.Errorf("tls = %q, want require", got.Spec.TLS)
		}
	})

	t.Run("flip back to disable", func(t *testing.T) {
		s := fakeService(t,
			seedProj("alpha"),
			typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg", Namespace: "kuso"},
				Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", TLS: "require"},
			}),
		)
		off := "disable"
		got, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{TLS: &off})
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
		if got.Spec.TLS != "disable" {
			t.Errorf("tls = %q, want disable", got.Spec.TLS)
		}
	})

	t.Run("invalid value rejected", func(t *testing.T) {
		s := fakeService(t,
			seedProj("alpha"),
			seedAddon("alpha", "pg", "postgres"),
		)
		bad := "verify-full"
		if _, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{TLS: &bad}); !errors.Is(err, ErrInvalid) {
			t.Errorf("want ErrInvalid, got %v", err)
		}
	})

	t.Run("require on non-postgres rejected", func(t *testing.T) {
		s := fakeService(t,
			seedProj("alpha"),
			seedAddon("alpha", "cache", "redis"),
		)
		req := "require"
		if _, err := s.Update(context.Background(), "alpha", "cache", UpdateAddonRequest{TLS: &req}); !errors.Is(err, ErrInvalid) {
			t.Errorf("want ErrInvalid, got %v", err)
		}
	})
}

// TestRefreshEnvSecrets_RespectsSharedEnvKeys pins the subscription
// contract on the addon-event rebuild path. resolveSharedEnvKeysForEnv
// (projects package) prunes the project/instance shared secrets from
// envFromSecrets when spec.sharedEnvKeys is non-nil — subscribed keys
// arrive as per-key valueFrom entries instead. refreshEnvSecrets used
// to re-add the shared secrets unconditionally on EVERY addon event,
// silently blanket-mounting all shared keys (JWT_SECRET, payment
// secrets, the instance-PG admin DSN) into pods that subscribed to
// one key. Found live: gadgets's public frontend carried every
// platform secret while the UI truthfully said "1/13 subscribed".
func TestRefreshEnvSecrets_RespectsSharedEnvKeys(t *testing.T) {
	t.Parallel()
	subscribedEnv := typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "alpha-web-production",
			Namespace: "kuso",
			Labels: map[string]string{
				"kuso.sislelabs.com/project": "alpha",
				"kuso.sislelabs.com/service": "web",
				"kuso.sislelabs.com/env":     "production",
			},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project:       "alpha",
			Service:       "alpha-web",
			Kind:          "production",
			SharedEnvKeys: []string{"ENVIRONMENT"},
		},
	})
	s := fakeService(t,
		seedProj("alpha"),
		subscribedEnv,
		seedEnv("alpha", "api", "production", "alpha-api-production"), // legacy: nil SharedEnvKeys
		// addons.List filters on the project label — a bare seedAddon is
		// invisible to the refresh, so label it like a kuso-created CR.
		typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "alpha-pg",
				Namespace: "kuso",
				Labels:    map[string]string{"kuso.sislelabs.com/project": "alpha"},
			},
			Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"},
		}),
	)

	if err := s.RefreshEnvSecrets(context.Background(), "alpha"); err != nil {
		t.Fatalf("RefreshEnvSecrets: %v", err)
	}

	has := func(list []string, name string) bool {
		for _, s := range list {
			if s == name {
				return true
			}
		}
		return false
	}

	sub, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatalf("get subscribed env: %v", err)
	}
	for _, banned := range []string{"alpha-shared", "kuso-instance-shared"} {
		if has(sub.Spec.EnvFromSecrets, banned) {
			t.Errorf("subscribed env re-leaked %s via envFromSecrets: %v", banned, sub.Spec.EnvFromSecrets)
		}
	}
	// The addon conn + per-service secrets still arrive.
	if !has(sub.Spec.EnvFromSecrets, "alpha-pg-conn") || !has(sub.Spec.EnvFromSecrets, "alpha-web-secrets") {
		t.Errorf("subscribed env lost non-shared secrets: %v", sub.Spec.EnvFromSecrets)
	}

	legacy, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-api-production")
	if err != nil {
		t.Fatalf("get legacy env: %v", err)
	}
	for _, want := range []string{"alpha-shared", "kuso-instance-shared", "alpha-pg-conn"} {
		if !has(legacy.Spec.EnvFromSecrets, want) {
			t.Errorf("legacy (nil sharedEnvKeys) env missing %s: %v", want, legacy.Spec.EnvFromSecrets)
		}
	}
}

// TestOrderedConnSecrets pins deterministic conn-secret ordering for
// the env rebuild. addons.List is served from the informer cache (map
// order), so without an explicit sort two consecutive refreshes can
// emit the same SET in a different ORDER — that's a spec change, the
// operator re-renders, and every env in the project rolling-restarts
// for nothing. Real incident: the spurious restart hit a staging env
// whose image tag had been swept → ImagePullBackOff.
func TestOrderedConnSecrets(t *testing.T) {
	t.Parallel()
	shuffled := []kube.KusoAddon{
		{ObjectMeta: metav1.ObjectMeta{Name: "alpha-storage"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "alpha-queue"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "alpha-cache"}},
	}
	got := orderedConnSecrets(shuffled, map[string]bool{connSecretName("alpha-queue"): true})
	want := []string{"alpha-cache-conn", "alpha-db-conn", "alpha-storage-conn"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v (order must be name-sorted, excluded addon dropped)", got, want)
		}
	}
}

// TestAdd_WiresConnSecretViaExplicitHandoff confirms Add wires the new
// addon's conn secret into existing services even though Add relies on
// the explicit hand-off rather than the (cache-lagged) addon list.
func TestAdd_WiresConnSecretViaExplicitHandoff(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		seedEnv("alpha", "web", "production", "alpha-web-production"),
		seedEnv("alpha", "api", "production", "alpha-api-production"),
	)
	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "cache", Kind: "redis"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	for _, envName := range []string{"alpha-web-production", "alpha-api-production"} {
		envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", envName)
		if err != nil {
			t.Fatalf("get env %s: %v", envName, err)
		}
		found := false
		for _, g := range envCR.Spec.EnvFromSecrets {
			if g == "alpha-cache-conn" {
				found = true
			}
		}
		if !found {
			t.Errorf("env %s envFromSecrets %+v missing alpha-cache-conn", envName, envCR.Spec.EnvFromSecrets)
		}
	}
}

// TestAdd_EnvScopedClone_DoesNotLeakIntoProjectEnvs is the regression test
// for the preview-DB-clone leak: an addon created with an env label (a
// preview-pr-N clone) must NOT be fanned out project-wide. The clone conn
// would otherwise land on every env — including production frontend and
// services that don't subscribe to it.
func TestAdd_EnvScopedClone_DoesNotLeakIntoProjectEnvs(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		seedEnv("alpha", "web", "production", "alpha-web-production"),
		seedEnv("alpha", "api", "production", "alpha-api-production"),
	)
	// Create a preview-DB clone (env-scoped via the preview-pr env label).
	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{
		Name: "db-pr-35", Kind: "postgres",
		ExtraLabels: map[string]string{kube.LabelEnv: "preview-pr-35"},
	}); err != nil {
		t.Fatalf("Add clone: %v", err)
	}
	// Neither production env should have gained the clone's conn secret.
	for _, envName := range []string{"alpha-web-production", "alpha-api-production"} {
		envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", envName)
		if err != nil {
			t.Fatalf("get env %s: %v", envName, err)
		}
		for _, g := range envCR.Spec.EnvFromSecrets {
			if g == "alpha-db-pr-35-conn" {
				t.Errorf("env %s leaked the env-scoped clone conn alpha-db-pr-35-conn: %+v", envName, envCR.Spec.EnvFromSecrets)
			}
		}
	}
}

// envFrom is last-source-wins, so two envs seeded with the same conn
// secrets in different orders resolve a shared key differently, and the
// next refresh rolls their pods over a no-op diff.
func TestConnSecretsForProject_NameSorted(t *testing.T) {
	t.Parallel()
	addon := func(n string) seed {
		return typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: n, Labels: map[string]string{"kuso.sislelabs.com/project": "p"}},
			Spec:       kube.KusoAddonSpec{Project: "p", Kind: "redis"},
		})
	}
	s := fakeService(t, seedProj("p"), addon("p-zeta"), addon("p-alpha"), addon("p-mid"))
	got, err := s.ConnSecretsForProject(context.Background(), "p")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"p-alpha-conn", "p-mid-conn", "p-zeta-conn"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
