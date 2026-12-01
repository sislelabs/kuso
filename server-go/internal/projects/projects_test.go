package projects

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// fakeService builds a *Service backed by dynamic/fake. Identical setup
// to the kube package tests; we duplicate the helper rather than export
// a test-only fake from kube to avoid polluting kube's API surface.
func fakeService(t *testing.T, seeds ...seed) *Service {
	t.Helper()
	scheme := runtime.NewScheme()
	listKinds := map[schema.GroupVersionResource]string{
		kube.GVRKuso:         "KusoList",
		kube.GVRProjects:     "KusoProjectList",
		kube.GVRServices:     "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons:       "KusoAddonList",
		kube.GVRBuilds:       "KusoBuildList",
		kube.GVRCrons:        "KusoCronList",
		kube.GVRRuns:         "KusoRunList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds)
	for _, s := range seeds {
		if err := dyn.Tracker().Create(s.gvr, s.obj, s.obj.GetNamespace()); err != nil {
			t.Fatalf("seed %s: %v", s.obj.GetName(), err)
		}
	}
	return New(&kube.Client{Dynamic: dyn}, "kuso")
}

type seed struct {
	gvr schema.GroupVersionResource
	obj *unstructured.Unstructured
}

func seedProject(name string, spec kube.KusoProjectSpec) seed {
	return typedSeed(kube.GVRProjects, "KusoProject", name, &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels:    map[string]string{labelProject: name},
		},
		Spec: spec,
	})
}

func seedService(project, service string, spec kube.KusoServiceSpec) seed {
	name := serviceCRName(project, service)
	return typedSeed(kube.GVRServices, "KusoService", name, &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels: map[string]string{
				labelProject: project,
				labelService: service,
			},
		},
		Spec: spec,
	})
}

func seedEnv(project, service, kind, branch, name string) seed {
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", name, &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels: map[string]string{
				labelProject: project,
				labelService: service,
				labelEnv:     kind,
			},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project: project,
			Service: serviceCRName(project, service),
			Kind:    kind,
			Branch:  branch,
		},
	})
}

// seedEnvWithVars is seedEnv plus a pre-populated spec.envVars, for tests
// that need an env CR already carrying literals (e.g. the shadowed-literal
// desync where a CR literal overrides the managed Secret).
func seedEnvWithVars(project, service, kind, branch, name string, vars ...kube.KusoEnvVar) seed {
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", name, &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels: map[string]string{
				labelProject: project,
				labelService: service,
				labelEnv:     kind,
			},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project: project,
			Service: serviceCRName(project, service),
			Kind:    kind,
			Branch:  branch,
			EnvVars: vars,
		},
	})
}

func typedSeed(gvr schema.GroupVersionResource, kind, name string, obj any) seed {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		panic(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: gvr.Group, Version: gvr.Version, Kind: kind})
	if u.GetNamespace() == "" {
		u.SetNamespace("kuso")
	}
	if u.GetName() == "" {
		u.SetName(name)
	}
	return seed{gvr: gvr, obj: u}
}

// ---- project ops --------------------------------------------------------

func TestCreate_AppliesDefaults(t *testing.T) {
	t.Parallel()
	s := fakeService(t)

	got, err := s.Create(context.Background(), CreateProjectRequest{
		Name:        "alpha",
		Description: "alpha service",
		DefaultRepo: &CreateProjectRepoSpec{URL: "https://example.com/repo.git"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got.Name != "alpha" {
		t.Errorf("name: %q", got.Name)
	}
	if got.Spec.DefaultRepo == nil || got.Spec.DefaultRepo.DefaultBranch != "main" {
		t.Errorf("default branch: %+v", got.Spec.DefaultRepo)
	}
	if got.Spec.Previews == nil || got.Spec.Previews.Enabled != false || got.Spec.Previews.TTLDays != 7 {
		t.Errorf("previews defaults: %+v", got.Spec.Previews)
	}
}

func TestCreate_RejectsDuplicate(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "x"},
	}))
	_, err := s.Create(context.Background(), CreateProjectRequest{
		Name:        "alpha",
		DefaultRepo: &CreateProjectRepoSpec{URL: "y"},
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
}

func TestCreate_NameValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		project string
		wantErr error // nil = must succeed
	}{
		// Name is the only hard requirement now. Empty name → ErrInvalid.
		{"MissingFields", "", ErrInvalid},
		// The "kuso-" prefix is reserved for kuso-internal resources (e.g. the
		// cluster-PG addon's synthetic project "kuso-instance"). A user project
		// named "kuso-instance" would otherwise produce an addon CR colliding
		// with the cluster PG.
		{"ReservedKusoPrefix/kuso-instance", "kuso-instance", ErrInvalid},
		{"ReservedKusoPrefix/kuso-foo", "kuso-foo", ErrInvalid},
		{"ReservedKusoPrefix/kuso-", "kuso-", ErrInvalid},
		// "kuso" + addon "postgres" is the control plane's own database.
		{"ReservedKuso", "kuso", ErrInvalid},
		// A name that merely CONTAINS "kuso" but isn't prefixed is fine.
		{"ReservedKusoPrefix/mykuso_allowed", "mykuso", nil},
		// Web-route segments (STATIC_SEGMENTS in web/src/lib/dynamic-params.ts
		// plus the static /projects/new page) are stripped by the SPA's
		// pathname-based param extraction, so a project carrying one of those
		// names would be unreachable in the UI. AddService applies the same
		// rule to service slugs.
		{"ReservedRouteNames/new", "new", ErrInvalid},
		{"ReservedRouteNames/projects", "projects", ErrInvalid},
		{"ReservedRouteNames/services", "services", ErrInvalid},
		{"ReservedRouteNames/addons", "addons", ErrInvalid},
		{"ReservedRouteNames/envs", "envs", ErrInvalid},
		{"ReservedRouteNames/logs", "logs", ErrInvalid},
		{"ReservedRouteNames/settings", "settings", ErrInvalid},
		{"ReservedRouteNames/invite", "invite", ErrInvalid},
		// Names that merely CONTAIN a reserved segment are fine.
		{"ReservedRouteNames/new-app_allowed", "new-app", nil},
		{"ReservedRouteNames/my-settings_allowed", "my-settings", nil},
		{"ReservedRouteNames/logstash_allowed", "logstash", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeService(t)
			_, err := s.Create(context.Background(), CreateProjectRequest{Name: tc.project})
			if tc.wantErr == nil {
				if err != nil {
					t.Errorf("project name %q should be allowed, got %v", tc.project, err)
				}
			} else if !errors.Is(err, tc.wantErr) {
				t.Errorf("project name %q: err = %v, want %v", tc.project, err, tc.wantErr)
			}
		})
	}
}

func TestAddService_RejectsReservedRouteNames(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"},
		BaseDomain:  "alpha.example.com",
	}))
	for _, name := range []string{"new", "services", "settings"} {
		_, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
			Name:    name,
			Runtime: "dockerfile",
			Port:    3000,
		})
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("service name %q should be rejected as reserved (ErrInvalid), got %v", name, err)
		}
	}
	// The check runs on the SLUG, so a display name that slugifies to a
	// reserved segment is rejected too.
	if _, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name:    "New",
		Runtime: "dockerfile",
		Port:    3000,
	}); !errors.Is(err, ErrInvalid) {
		t.Errorf("service name \"New\" (slug \"new\") should be rejected, got %v", err)
	}
	// Containing a reserved segment is fine.
	if _, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name:    "new-web",
		Runtime: "dockerfile",
		Port:    3000,
	}); err != nil {
		t.Errorf("service name %q should be allowed, got %v", "new-web", err)
	}
}

// As of v0.3.5, defaultRepo is optional — a project is just a
// container, services bring their own repos. Verify a bare-name
// create succeeds and produces a CR with no DefaultRepo.
func TestCreate_NoRepo_OK(t *testing.T) {
	t.Parallel()
	s := fakeService(t)
	got, err := s.Create(context.Background(), CreateProjectRequest{Name: "empty"})
	if err != nil {
		t.Fatalf("Create with no repo: %v", err)
	}
	if got.Spec.DefaultRepo != nil {
		t.Errorf("expected nil DefaultRepo, got %+v", got.Spec.DefaultRepo)
	}
}

func TestDescribe_RollsUpAll(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "preview", "feat/x", "alpha-web-pr7"),
		// Cross-project resources should NOT appear in the rollup.
		seedProject("beta", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("beta", "api", kube.KusoServiceSpec{Project: "beta"}),
	)
	got, err := s.Describe(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if got.Project.Name != "alpha" {
		t.Errorf("project: %+v", got.Project)
	}
	if len(got.Services) != 2 {
		t.Errorf("services: got %d, want 2", len(got.Services))
	}
	if len(got.Environments) != 2 {
		t.Errorf("envs: got %d, want 2", len(got.Environments))
	}
	// The unified state rollup must ride the describe path (and thus
	// /api/projects/{p} + the /summary batch that reuses Describe).
	// The fake wires no Clientset and no image was ever stamped, so
	// the derivable state here is no_image — the point is the wire
	// field EXISTS, not which state a richer fixture would produce
	// (state_test.go pins the machine itself).
	for _, e := range got.Environments {
		state, _ := e.Status["state"].(string)
		if state != stateNoImage {
			t.Errorf("env %s: status.state = %q, want %q", e.Name, state, stateNoImage)
		}
		if detail, _ := e.Status["stateDetail"].(string); detail == "" {
			t.Errorf("env %s: status.stateDetail missing", e.Name)
		}
	}
}

func TestDescribe_NotFound(t *testing.T) {
	t.Parallel()
	s := fakeService(t)
	if _, err := s.Describe(context.Background(), "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

// TestDescribe_ReflectsMutations verifies that Describe re-reads
// after each mutation. The previous 5s describe cache was removed
// (see A-P1-5): the three list calls inside Describe now go through
// the cached list[T] helper in kube/crds.go, which is informer-
// served, so per-call cost is already O(1) without the explicit
// cache layer. This test asserts the freshness invariant — the
// pointer-equality assertion that used to live here is gone with
// the cache.
func TestDescribe_ReflectsMutations(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
	)
	first, err := s.Describe(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if len(first.Services) != 1 {
		t.Fatalf("services before AddService: %d, want 1", len(first.Services))
	}
	if _, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{Name: "api"}); err != nil {
		t.Fatalf("AddService: %v", err)
	}
	fresh, err := s.Describe(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("Describe (fresh): %v", err)
	}
	if len(fresh.Services) != 2 {
		t.Errorf("services after AddService: %d, want 2", len(fresh.Services))
	}
}

func TestDelete_CascadesEnvsAndServices(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	if err := s.Delete(context.Background(), "alpha"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// Project gone.
	if _, err := s.Get(context.Background(), "alpha"); !errors.Is(err, ErrNotFound) {
		t.Errorf("project still present: %v", err)
	}
	svcs, _ := s.ListServices(context.Background(), "alpha")
	if len(svcs) != 0 {
		t.Errorf("services not cascaded: %+v", svcs)
	}
	envs, _ := s.ListEnvironments(context.Background(), "alpha")
	if len(envs) != 0 {
		t.Errorf("envs not cascaded: %+v", envs)
	}
}

// TestDelete_CleansProjectScopedSecrets is the regression test for the
// orphaned-secret bug: project delete must remove the imperatively-created
// Secrets (<project>-shared, <project>-<svc>-secrets, env-scoped) that no
// helm chart owns. Otherwise they linger in the shared `kuso` namespace and
// a same-named project recreated later inherits the dead project's stale
// (often placeholder) values.
func TestDelete_CleansProjectScopedSecrets(t *testing.T) {
	t.Parallel()

	// Typed clientset seeded with the three orphan-prone Secret shapes.
	cs := k8sfake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-shared", Namespace: "kuso",
			Labels: map[string]string{labelProject: "alpha"},
		}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: kube.ServiceSecretName("alpha", "web"), Namespace: "kuso",
		}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: kube.EnvSecretName("alpha", "web", "production"), Namespace: "kuso",
		}},
		// A DIFFERENT project's shared secret must survive (no over-delete).
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: "beta-shared", Namespace: "kuso",
			Labels: map[string]string{labelProject: "beta"},
		}},
	)

	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		kube.GVRKuso: "KusoList", kube.GVRProjects: "KusoProjectList",
		kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList",
		kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	})
	for _, sd := range []seed{
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	} {
		if err := dyn.Tracker().Create(sd.gvr, sd.obj, sd.obj.GetNamespace()); err != nil {
			t.Fatalf("seed %s: %v", sd.obj.GetName(), err)
		}
	}
	s := New(&kube.Client{Dynamic: dyn, Clientset: cs}, "kuso")

	if err := s.Delete(context.Background(), "alpha"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	gone := []string{
		"alpha-shared",
		kube.ServiceSecretName("alpha", "web"),
		kube.EnvSecretName("alpha", "web", "production"),
	}
	for _, n := range gone {
		if _, err := cs.CoreV1().Secrets("kuso").Get(context.Background(), n, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("secret %s should be deleted, got err=%v", n, err)
		}
	}
	// beta's shared secret must remain untouched.
	if _, err := cs.CoreV1().Secrets("kuso").Get(context.Background(), "beta-shared", metav1.GetOptions{}); err != nil {
		t.Errorf("beta-shared should survive alpha's delete, got err=%v", err)
	}
}

// ---- service ops --------------------------------------------------------

// TestAddService_ImageRuntimeSkipsHold: a runtime=image service carries a
// real image from the start, so it must NOT enter the pre-build holding
// state — its env comes up at the service's min replicas immediately.
func TestAddService_ImageRuntimeSkipsHold(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"},
		BaseDomain:  "alpha.example.com",
	}))
	_, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name:    "web",
		Runtime: "image",
		Port:    3000,
		Image:   &ServiceImageSpec{Repository: "ghcr.io/x/y", Tag: "v1"},
	})
	if err != nil {
		t.Fatalf("AddService(image): %v", err)
	}
	env, err := s.GetEnvironment(context.Background(), "alpha", "alpha-web-production")
	if err != nil {
		t.Fatalf("env: %v", err)
	}
	if env.Spec.ReplicaCountValue() != 1 {
		t.Errorf("runtime=image must skip the pre-build hold: replicas=%d, want 1", env.Spec.ReplicaCountValue())
	}
	if env.Annotations[kube.AnnPromotedAt] == "" {
		t.Error("runtime=image env was born serving its image but has no promoted-at stamp")
	}
}

func TestAddService_AutoCreatesProductionEnv(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"},
		BaseDomain:  "alpha.example.com",
	}))

	created, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name:    "web",
		Runtime: "dockerfile",
		Port:    3000,
	})
	if err != nil {
		t.Fatalf("AddService: %v", err)
	}
	if created.Name != "alpha-web" || created.Spec.Project != "alpha" || created.Spec.Port != 3000 {
		t.Errorf("service: %+v", created)
	}

	env, err := s.GetEnvironment(context.Background(), "alpha", "alpha-web-production")
	if err != nil {
		t.Fatalf("env not auto-created: %v", err)
	}
	if env.Spec.Kind != "production" || env.Spec.Branch != "main" {
		t.Errorf("env spec: %+v", env.Spec)
	}
	if env.Spec.Host != "web.alpha.example.com" {
		t.Errorf("host: got %q", env.Spec.Host)
	}
	// Pre-build holding state: a build-based service (dockerfile here) has
	// no image at create time, so the env is held at replicaCount=0 to
	// avoid crash-looping a ":latest" placeholder. The first successful
	// build's promote bumps it back to the service min. (runtime=image
	// services skip the hold — covered by TestAddService_ImageRuntime*.)
	if env.Spec.Port != 3000 || env.Spec.ReplicaCountValue() != 0 {
		t.Errorf("port/replicas: %d/%d (want 3000/0 pre-build hold)", env.Spec.Port, env.Spec.ReplicaCountValue())
	}
	if env.Spec.ReplicaCount == nil || *env.Spec.ReplicaCount != 0 {
		t.Errorf("expected explicit replicaCount=0 holding state, got %v", env.Spec.ReplicaCount)
	}
}

// TestAddService_CopiesSecurityContextToProductionEnv guards against the
// gap where a brand-new service's securityContext (and resources) were
// dropped from the auto-created production env: the propagation loop only
// synced them on a LATER PatchService, so a service needing extra Linux
// capabilities on its very first deploy (e.g. uptime-kuma from the
// marketplace) would crash-loop until the user touched the service again.
func TestAddService_CopiesSecurityContextToProductionEnv(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"},
		BaseDomain:  "alpha.example.com",
	}))

	wantSC := &kube.KusoSecurityContext{
		Capabilities: &kube.KusoCapabilities{Add: []string{"SETUID"}},
	}
	created, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name:            "web",
		Runtime:         "image",
		Port:            3000,
		Image:           &ServiceImageSpec{Repository: "ghcr.io/x/y", Tag: "v1"},
		SecurityContext: wantSC,
	})
	if err != nil {
		t.Fatalf("AddService: %v", err)
	}
	if !reflect.DeepEqual(created.Spec.SecurityContext, wantSC) {
		t.Fatalf("service securityContext: got %+v, want %+v", created.Spec.SecurityContext, wantSC)
	}

	env, err := s.GetEnvironment(context.Background(), "alpha", "alpha-web-production")
	if err != nil {
		t.Fatalf("env not auto-created: %v", err)
	}
	if !reflect.DeepEqual(env.Spec.SecurityContext, wantSC) {
		t.Errorf("production env securityContext: got %+v, want %+v", env.Spec.SecurityContext, wantSC)
	}
}

// TestAddService_CopiesReleaseHookToProductionEnv guards the same
// create-path gap for the release hook: the pre-deploy migration Job runs
// off env.Spec.Release, so a first deploy of a service that ships an empty
// DB (e.g. Plausible from the marketplace) must have the hook on its env at
// create time — otherwise the app boots before migrations run and crashes
// on missing tables until a later PatchService re-propagates it.
func TestAddService_CopiesReleaseHookToProductionEnv(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"},
		BaseDomain:  "alpha.example.com",
	}))

	wantCmd := []string{"sh", "-c", "bin/migrate"}
	created, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name:    "web",
		Runtime: "image",
		Port:    3000,
		Image:   &ServiceImageSpec{Repository: "ghcr.io/x/y", Tag: "v1"},
		Release: &PatchReleaseRequest{Command: wantCmd, TimeoutSeconds: 300},
	})
	if err != nil {
		t.Fatalf("AddService: %v", err)
	}
	if created.Spec.Release == nil || !reflect.DeepEqual(created.Spec.Release.Command, wantCmd) {
		t.Fatalf("service release: got %+v, want cmd %+v", created.Spec.Release, wantCmd)
	}

	env, err := s.GetEnvironment(context.Background(), "alpha", "alpha-web-production")
	if err != nil {
		t.Fatalf("env not auto-created: %v", err)
	}
	if env.Spec.Release == nil {
		t.Fatal("production env has no release hook — first deploy would skip migrations")
	}
	if !reflect.DeepEqual(env.Spec.Release.Command, wantCmd) {
		t.Errorf("production env release command: got %+v, want %+v", env.Spec.Release.Command, wantCmd)
	}
}

// TestSlugifyServiceName covers the display-name → slug path used by
// AddService when the user types "Todo API" in the dialog. Edge cases:
// leading/trailing whitespace, runs of separators, diacritics dropped,
// emoji-only input → empty.
func TestSlugifyServiceName(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"Todo API":          "todo-api",
		"  Auth  Service ":  "auth-service",
		"foo--bar":          "foo-bar",
		"foo_bar.baz":       "foo-bar-baz",
		"FOO":               "foo",
		"a/b":               "ab",
		"":                  "",
		"   ":               "",
		"🎉":                 "",
		"-leading":          "leading",
		"trailing-":         "trailing",
		"Todo API v2 Beta!": "todo-api-v2-beta",
	}
	for in, want := range cases {
		if got := SlugifyServiceName(in); got != want {
			t.Errorf("SlugifyServiceName(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestAddService_DisplayNameSlugifies asserts that a free-form name
// passed in CreateServiceRequest.Name is slugified for the CR + URL,
// while the original input is preserved as the display name.
func TestAddService_DisplayNameSlugifies(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"},
		BaseDomain:  "alpha.example.com",
	}))
	created, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name:    "Todo API",
		Runtime: "dockerfile",
		Port:    8080,
	})
	if err != nil {
		t.Fatalf("AddService: %v", err)
	}
	if created.Name != "alpha-todo-api" {
		t.Errorf("CR name: got %q, want alpha-todo-api", created.Name)
	}
	if created.Spec.DisplayName != "Todo API" {
		t.Errorf("display name: got %q, want %q", created.Spec.DisplayName, "Todo API")
	}
	// Production env's host should track the slug, not the display name.
	env, err := s.GetEnvironment(context.Background(), "alpha", "alpha-todo-api-production")
	if err != nil {
		t.Fatalf("env not auto-created: %v", err)
	}
	if env.Spec.Host != "todo-api.alpha.example.com" {
		t.Errorf("host: got %q", env.Spec.Host)
	}
}

func TestAddService_RejectsDuplicate(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
	)
	_, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{Name: "web"})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("got %v", err)
	}
}

func TestAddService_ProjectNotFound(t *testing.T) {
	t.Parallel()
	s := fakeService(t)
	_, err := s.AddService(context.Background(), "ghost", CreateServiceRequest{Name: "web"})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestDeleteService_CascadesEnvs(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "preview", "feat/x", "alpha-web-pr7"),
	)
	if err := s.DeleteService(context.Background(), "alpha", "web"); err != nil {
		t.Fatalf("DeleteService: %v", err)
	}
	envs, _ := s.ListEnvironments(context.Background(), "alpha")
	if len(envs) != 0 {
		t.Errorf("envs not cascaded: %+v", envs)
	}
}

func TestSetEnv_ReplacesAndRedacts(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{
			Project: "alpha",
			EnvVars: []kube.KusoEnvVar{{Name: "OLD", Value: "old"}},
		}),
	)
	// API_BASE chosen because PORT is now reserved (see
	// TestSetEnv_RejectsReservedNames). Behaviour under test is the
	// same: a plain var round-trips with its value visible.
	err := s.SetEnv(context.Background(), "alpha", "web", []EnvVar{
		{Name: "API_BASE", Value: "https://api.example.com"},
		{Name: "DB_URL", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "alpha-shared", "key": "DB_URL"}}},
	})
	if err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	got, err := s.GetEnv(context.Background(), "alpha", "web")
	if err != nil {
		t.Fatalf("GetEnv: %v", err)
	}
	if len(got) != 2 || got[0].Name != "API_BASE" || got[0].Value != "https://api.example.com" {
		t.Errorf("plain var: %+v", got)
	}
	if got[1].Name != "DB_URL" || got[1].Value != "" || got[1].ValueFrom == nil {
		t.Errorf("secret-backed var should be redacted: %+v", got[1])
	}
}

// TestSetEnv_RejectsReservedNames asserts that PORT / HOSTNAME /
// KUBERNETES_* fail validation rather than silently overriding the
// runtime's port and hostname. PORT was the v0.7.49 demo's cause of
// 502: a postgres POSTGRES_PORT got plumbed into a variable named
// PORT, the API listened on 5432, and the kube Service kept routing
// to 8080. Server-side gate prevents that class of misconfig at the
// boundary regardless of how the var got typed (UI, CLI, API, drag-
// to-connect).
func TestSetEnv_RejectsReservedNames(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
	}{
		{"PORT"},
		{"HOSTNAME"},
		{"KUBERNETES_SERVICE_HOST"},
		{"KUBERNETES_PORT_443_TCP"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeService(t,
				seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
				seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
			)
			err := s.SetEnv(context.Background(), "alpha", "web", []EnvVar{
				{Name: tc.name, Value: "anything"},
			})
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("expected ErrInvalid for %q, got %v", tc.name, err)
			}
		})
	}
}

// TestSetEnv_AllowsLookalikes ensures the reserved-name check is
// exact (not a prefix match for the canonical names) — variables
// like PORT_PUBLIC, HOSTNAME_OVERRIDE, KUBERNETES_VERSION (different
// project entirely) should pass through. KUBERNETES_* is the
// intentional prefix; PORT and HOSTNAME are exact-match only.
func TestSetEnv_AllowsLookalikes(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
	)
	allowed := []string{"PORT_PUBLIC", "HOSTNAME_OVERRIDE", "MY_PORT", "PORT2"}
	for _, name := range allowed {
		err := s.SetEnv(context.Background(), "alpha", "web", []EnvVar{
			{Name: name, Value: "ok"},
		})
		if err != nil {
			t.Errorf("expected %q to pass, got %v", name, err)
		}
	}
}

// TestSetEnv_PropagatesToEnvironments verifies that env-var edits saved
// on KusoService also reach owned KusoEnvironments. The kusoenvironment
// helm chart reads only KusoEnvironment.spec.envVars (no merge step
// for service-level vars), so without propagation a SetEnv call saves
// to the service CR but the running pod never sees the change.
func TestSetEnv_PropagatesToEnvironments(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "preview", "feat/x", "alpha-web-pr7"),
	)
	err := s.SetEnv(context.Background(), "alpha", "web", []EnvVar{
		{Name: "API_BASE", Value: "https://api.example.com"},
	})
	if err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	for _, envName := range []string{"alpha-web-production", "alpha-web-pr7"} {
		env, err := s.GetEnvironment(context.Background(), "alpha", envName)
		if err != nil {
			t.Fatalf("GetEnvironment %s: %v", envName, err)
		}
		if len(env.Spec.EnvVars) != 1 || env.Spec.EnvVars[0].Name != "API_BASE" || env.Spec.EnvVars[0].Value != "https://api.example.com" {
			t.Errorf("env %s did not receive propagated envVars: %+v", envName, env.Spec.EnvVars)
		}
	}
}

// TestPatchService_PortPropagatesToEnvironments verifies that a port
// edit on KusoService also rewrites every owned env's spec.port.
// kusoenvironment chart reads only env-CR port for containerPort +
// Service.targetPort, so without propagation the user-visible port
// edit appears to save but never affects the running pod (this is
// what tripped the v0.7.39 demo deploy: PATCH /api/.../web set
// service.port=8080 but env.port stayed at 3000 → Bad Gateway).
func TestPatchService_PortPropagatesToEnvironments(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	newPort := int32(8080)
	if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{Port: &newPort}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	env, err := s.GetEnvironment(context.Background(), "alpha", "alpha-web-production")
	if err != nil {
		t.Fatalf("GetEnvironment: %v", err)
	}
	if env.Spec.Port != 8080 {
		t.Errorf("env port not propagated: got %d, want 8080", env.Spec.Port)
	}
}

// TestPatchService_DomainsReachProductionOnly: routing reads the env CR,
// so a service-level domains PATCH must mirror its diff onto the
// production env (like AddDomain) — otherwise PATCH and `kuso apply`
// report success while no Ingress changes. Other envs must not inherit
// production's hosts (the v0.16.19 cross-env Ingress conflict).
func TestPatchService_DomainsReachProductionOnly(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "staging", "stage", "alpha-web-staging"),
	)
	ctx := context.Background()
	add := []ServiceDomain{
		{Host: "api.example.com", TLS: true},
		{Host: "Alt.Example.com", TLS: true},
	}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Domains: &add}); err != nil {
		t.Fatalf("PatchService add domains: %v", err)
	}
	prod, err := s.GetEnvironment(ctx, "alpha", "alpha-web-production")
	if err != nil {
		t.Fatalf("GetEnvironment: %v", err)
	}
	if got := strings.Join(prod.Spec.AdditionalHosts, ","); got != "api.example.com,alt.example.com" {
		t.Errorf("production additionalHosts = %q, want both hosts", got)
	}
	staging, _ := s.GetEnvironment(ctx, "alpha", "alpha-web-staging")
	if len(staging.Spec.AdditionalHosts) != 0 {
		t.Errorf("staging inherited production hosts: %v", staging.Spec.AdditionalHosts)
	}

	keep := []ServiceDomain{{Host: "api.example.com", TLS: true}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Domains: &keep}); err != nil {
		t.Fatalf("PatchService remove domain: %v", err)
	}
	prod, _ = s.GetEnvironment(ctx, "alpha", "alpha-web-production")
	if got := strings.Join(prod.Spec.AdditionalHosts, ","); got != "api.example.com" {
		t.Errorf("after removal production additionalHosts = %q, want api.example.com", got)
	}
}

func TestPatchService_RejectsInvalidFields(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "api", "production", "main", "alpha-api-production"),
	)
	ctx := context.Background()
	zero, neg := int32(0), int32(-5)
	bogus := "bogus"
	minNeg := -3
	tooLong := 3601
	badHost := []ServiceDomain{{Host: "Not A Host!!"}}
	cases := map[string]PatchServiceRequest{
		"port 0":            {Port: &zero},
		"port -5":           {Port: &neg},
		"runtime":           {Runtime: &bogus},
		"scale.min":         {Scale: &PatchScaleRequest{Min: &minNeg}},
		"scale up window":   {Scale: &PatchScaleRequest{ScaleUpStabilizationSeconds: &tooLong}},
		"scale down window": {Scale: &PatchScaleRequest{ScaleDownStabilizationSeconds: &tooLong}},
		"scale up pods":     {Scale: &PatchScaleRequest{ScaleUpPods: &minNeg}},
		"scale up percent":  {Scale: &PatchScaleRequest{ScaleUpPercent: &tooLong}},
		"bad host":          {Domains: &badHost},
		"masked arg":        {BuildArgs: &map[string]string{"NPM_TOKEN": EnvMaskSentinel}},
	}
	for name, req := range cases {
		if _, err := s.PatchService(ctx, "alpha", "web", req); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
	// A host already served by another service's env is a conflict, and
	// nothing is written.
	if _, err := s.AddEnvDomain(ctx, "alpha", "api", "production", "shop.example.com", ""); err != nil {
		t.Fatalf("seed api domain: %v", err)
	}
	taken := []ServiceDomain{{Host: "shop.example.com", TLS: true}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Domains: &taken}); !errors.Is(err, ErrConflict) {
		t.Errorf("taken host: want ErrConflict, got %v", err)
	}
	svc, _ := s.GetService(ctx, "alpha", "web")
	if len(svc.Spec.Domains) != 0 {
		t.Errorf("conflicting host was written to the service spec: %v", svc.Spec.Domains)
	}
}

// Reverting an apply revision used to write the "••••••••" mask as the
// real value of every build arg.
func TestRevertService_KeepsMaskedBuildArgs(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", BuildArgs: map[string]string{"NPM_TOKEN": "real-token"}}),
	)
	ctx := context.Background()
	snap := []byte(`{"patch":{"buildArgs":{"NPM_TOKEN":"` + EnvMaskSentinel + `","NODE_ENV":"production"}}}`)
	if err := s.RevertServiceSnapshot(ctx, "alpha", "web", snap); err != nil {
		t.Fatalf("revert: %v", err)
	}
	svc, _ := s.GetService(ctx, "alpha", "web")
	if svc.Spec.BuildArgs["NPM_TOKEN"] != "real-token" || svc.Spec.BuildArgs["NODE_ENV"] != "production" {
		t.Fatalf("buildArgs after revert = %v", svc.Spec.BuildArgs)
	}
}

// TestGetDrift_DomainDivergenceIsNotPending is the regression test for
// the sticky "pending changes" badge. Custom domains are per-env: the
// env CR's AdditionalHosts is the source of truth and svc.Spec.Domains
// is only a create-time seed (see
// TestPatchService_DomainsDoNotPropagateToEnvironments). GetDrift used
// to compare the two and report SpecPending=["domains"] whenever they
// diverged — which is the *normal* steady state once the user edits a
// host on the env or seeds an apex while the service template carries a
// www host. Nothing propagates the field, so the badge could never
// clear. The drift report must ignore the domain divergence entirely.
func TestGetDrift_DomainDivergenceIsNotPending(t *testing.T) {
	t.Parallel()
	envSeed := typedSeed(kube.GVREnvironments, "KusoEnvironment", "alpha-web-production",
		&kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "alpha-web-production",
				Namespace: "kuso",
				Labels: map[string]string{
					labelProject: "alpha",
					labelService: "web",
					labelEnv:     "production",
				},
			},
			Spec: kube.KusoEnvironmentSpec{
				Project: "alpha",
				Service: serviceCRName("alpha", "web"),
				Kind:    "production",
				Branch:  "main",
				Port:    3000,
				// Env host diverges from the service-level template
				// below — the exact condition that pinned the badge.
				AdditionalHosts: []string{"apex.example.com"},
				SharedEnvKeys:   []string{},
			},
		})
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{
			Project:       "alpha",
			Port:          3000,
			Domains:       []kube.KusoDomain{{Host: "www.example.com", TLS: true}},
			SharedEnvKeys: []string{},
		}),
		envSeed,
	)
	d, err := s.GetDrift(context.Background(), "alpha", "web", "")
	if err != nil {
		t.Fatalf("GetDrift: %v", err)
	}
	for _, f := range d.SpecPending {
		if f == "domains" {
			t.Fatalf("SpecPending contains %q — domain divergence must not be reported as drift (got %+v)", f, d.SpecPending)
		}
	}
	if len(d.SpecPending) != 0 {
		t.Errorf("SpecPending = %+v, want empty (port/internal/envVars/sharedEnvKeys all match)", d.SpecPending)
	}
}

// TestPatchService_PrivateEgressPropagatesToEnvironments verifies that
// toggling PrivateEgress on a KusoService also writes the new value
// onto every owned KusoEnvironment. The kusoenvironment chart stamps
// the public-egress pod label off the env CR's spec.privateEgress
// field; a service-level toggle that isn't propagated never reaches a
// running pod (the pod keeps its old label and the network policy stays
// wrong forever).
func TestPatchService_PrivateEgressPropagatesToEnvironments(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		// Service starts with PrivateEgress=false (zero value).
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "preview", "feat/x", "alpha-web-pr7"),
	)
	enable := true
	if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{PrivateEgress: &enable}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	for _, envName := range []string{"alpha-web-production", "alpha-web-pr7"} {
		env, err := s.GetEnvironment(context.Background(), "alpha", envName)
		if err != nil {
			t.Fatalf("GetEnvironment %s: %v", envName, err)
		}
		if !env.Spec.PrivateEgress {
			t.Errorf("env %s: PrivateEgress not propagated: got false, want true", envName)
		}
	}
}

// TestPatchService_StaticBuildpacksCommand verifies the three
// config-as-code patch fields land on the KusoService CR: a non-nil
// Static/Buildpacks pointer replaces the build config, a non-nil
// Command pointer replaces the run command.
func TestPatchService_StaticBuildpacksCommand(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{
			Project: "alpha", Port: 8080,
			Static:  &kube.KusoStaticSpec{BuildCmd: "old build", OutputDir: "old"},
			Command: []string{"old"},
		}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	static := &ServiceStaticSpec{BuildCmd: "npm run build", OutputDir: "dist"}
	buildpacks := &ServiceBuildpacksSpec{BuilderImage: "paketobuildpacks/builder:base"}
	command := []string{"./serve", "--port", "8080"}
	if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{
		Static:     static,
		Buildpacks: buildpacks,
		Command:    &command,
	}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	svc, err := s.GetService(context.Background(), "alpha", "web")
	if err != nil {
		t.Fatalf("GetService: %v", err)
	}
	if svc.Spec.Static == nil || svc.Spec.Static.BuildCmd != "npm run build" || svc.Spec.Static.OutputDir != "dist" {
		t.Errorf("Static not applied: %+v", svc.Spec.Static)
	}
	if svc.Spec.Buildpacks == nil || svc.Spec.Buildpacks.BuilderImage != "paketobuildpacks/builder:base" {
		t.Errorf("Buildpacks not applied: %+v", svc.Spec.Buildpacks)
	}
	if len(svc.Spec.Command) != 3 || svc.Spec.Command[0] != "./serve" {
		t.Errorf("Command not applied: %+v", svc.Spec.Command)
	}

	// A non-nil Command pointer to an empty slice clears the command.
	empty := []string{}
	if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{Command: &empty}); err != nil {
		t.Fatalf("PatchService clear command: %v", err)
	}
	svc2, err := s.GetService(context.Background(), "alpha", "web")
	if err != nil {
		t.Fatalf("GetService 2: %v", err)
	}
	if len(svc2.Spec.Command) != 0 {
		t.Errorf("Command not cleared: %+v", svc2.Spec.Command)
	}
}

// ---- environment ops ----------------------------------------------------

func TestDeleteEnvironment_RefusesProduction(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	err := s.DeleteEnvironment(context.Background(), "alpha", "alpha-web-production")
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

func TestDeleteEnvironment_AllowsPreview(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedEnv("alpha", "web", "preview", "feat/x", "alpha-web-pr7"),
	)
	if err := s.DeleteEnvironment(context.Background(), "alpha", "alpha-web-pr7"); err != nil {
		t.Errorf("DeleteEnvironment: %v", err)
	}
	if _, err := s.GetEnvironment(context.Background(), "alpha", "alpha-web-pr7"); !errors.Is(err, ErrNotFound) {
		t.Errorf("env still present: %v", err)
	}
}

func TestGetEnvironment_RejectsCrossProject(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	if _, err := s.GetEnvironment(context.Background(), "beta", "alpha-web-production"); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound for cross-project, got %v", err)
	}
}

// Previews copy a staging env's config, so turning them on needs one.
func TestUpdate_EnablingPreviewsNeedsStagingEnv(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{Previews: &kube.KusoPreviewsSpec{TTLDays: 7}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "preview-pr-3", "feat", "alpha-web-pr-3"),
	)
	enable := true
	_, err := s.Update(context.Background(), "alpha", UpdateProjectRequest{
		Previews: &UpdateProjectPreviewsSpec{Enabled: &enable},
	})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "staging environment") {
		t.Fatalf("enabling previews without staging: err = %v, want ErrInvalid naming staging", err)
	}
}

func TestUpdate_TogglesPreviews(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"},
		Previews:    &kube.KusoPreviewsSpec{Enabled: false, TTLDays: 7},
	}), seedEnv("alpha", "web", "staging", "staging", "alpha-web-staging"))
	enable := true
	got, err := s.Update(context.Background(), "alpha", UpdateProjectRequest{
		Previews: &UpdateProjectPreviewsSpec{Enabled: &enable},
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.Spec.Previews == nil || !got.Spec.Previews.Enabled {
		t.Errorf("previews not enabled: %+v", got.Spec.Previews)
	}
	if got.Spec.Previews.TTLDays != 7 {
		t.Errorf("ttl bled to zero: %d", got.Spec.Previews.TTLDays)
	}
	if got.Spec.DefaultRepo.URL != "x" || got.Spec.DefaultRepo.DefaultBranch != "main" {
		t.Errorf("default repo was clobbered: %+v", got.Spec.DefaultRepo)
	}
}

func TestUpdate_SetsPreviewsBaseDomain(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"},
		Previews:    &kube.KusoPreviewsSpec{Enabled: true, TTLDays: 7},
	}))
	dom := "tickero.bg"
	got, err := s.Update(context.Background(), "alpha", UpdateProjectRequest{
		Previews: &UpdateProjectPreviewsSpec{BaseDomain: &dom},
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.Spec.Previews == nil || got.Spec.Previews.BaseDomain != "tickero.bg" {
		t.Errorf("previews baseDomain not set: %+v", got.Spec.Previews)
	}
	// Setting baseDomain must not clobber enabled/ttl.
	if !got.Spec.Previews.Enabled || got.Spec.Previews.TTLDays != 7 {
		t.Errorf("baseDomain set clobbered other previews fields: %+v", got.Spec.Previews)
	}
}

func TestUpdate_ClearsGitHubInstallation(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"},
		GitHub:      &kube.KusoProjectGithubSpec{InstallationID: 42},
	}))
	got, err := s.Update(context.Background(), "alpha", UpdateProjectRequest{
		GitHub: &CreateProjectGithubSpec{InstallationID: 0},
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.Spec.GitHub != nil {
		t.Errorf("expected GitHub binding cleared; got %+v", got.Spec.GitHub)
	}
}

func TestUpdate_NotFound(t *testing.T) {
	t.Parallel()
	s := fakeService(t)
	if _, err := s.Update(context.Background(), "ghost", UpdateProjectRequest{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("expected ErrNotFound, got %v", err)
	}
}

// TestUpdate_BaseDomainRewritesEnvHosts is the regression test for the
// propagateBaseDomain FQN bug: changing a project's base domain must rewrite
// each env's default auto-host. The bug passed env.Spec.Service (the FQN
// "alpha-web") to defaultHost, which expects the short name "web", so
// `expected` never matched the stored "web.old.example.com" and the rewrite
// was silently skipped.
func TestUpdate_BaseDomainRewritesEnvHosts(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{
			DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"},
			BaseDomain:  "old.example.com",
		}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	// Set the env's host to the OLD default (what AddService would stamp).
	if e, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production"); err == nil {
		e.Spec.Host = "web.old.example.com"
		e.Spec.AdditionalHosts = []string{"custom.example.org"} // custom host must survive
		_, _ = putEnvFixture(context.Background(), s.Kube, "kuso", e)
	}

	newBase := "new.example.com"
	if _, err := s.Update(context.Background(), "alpha", UpdateProjectRequest{BaseDomain: &newBase}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	env, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if env.Spec.Host != "web.new.example.com" {
		t.Errorf("env host should be rewritten to web.new.example.com, got %q", env.Spec.Host)
	}
	// tlsHosts must include the new host AND keep the custom additionalHost.
	if !containsHost(env.Spec.TLSHosts, "web.new.example.com") || !containsHost(env.Spec.TLSHosts, "custom.example.org") {
		t.Errorf("tlsHosts wrong after base-domain change: %v", env.Spec.TLSHosts)
	}
}

// Scale-speed overrides ride the service spec into the production env's
// autoscaling block (the chart values the HPA renders from); a service
// that sets none of them must write none, so the chart defaults apply.
func TestPatchService_ScaleSpeedReachesEnv(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000,
			Resources: map[string]any{"limits": map[string]any{"cpu": "1", "memory": "512Mi"}}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	ctx := context.Background()
	autoscaling := func() map[string]any {
		t.Helper()
		env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
		if err != nil {
			t.Fatalf("get env: %v", err)
		}
		raw, _ := json.Marshal(env.Spec.Autoscaling)
		out := map[string]any{}
		_ = json.Unmarshal(raw, &out)
		return out
	}

	mn, mx := 2, 8
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &mn, Max: &mx}}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	for _, k := range []string{"scaleUpStabilizationSeconds", "scaleUpPods", "scaleUpPercent", "scaleDownStabilizationSeconds"} {
		if v, ok := autoscaling()[k]; ok {
			t.Errorf("unset %s must not reach the env, got %v", k, v)
		}
	}

	upWindow, pods, pct, downWindow := 0, 4, 100, 600
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{
		ScaleUpStabilizationSeconds: &upWindow, ScaleUpPods: &pods, ScaleUpPercent: &pct, ScaleDownStabilizationSeconds: &downWindow,
	}}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	got := autoscaling()
	// An explicit 0 window means "no stabilization" and has to survive.
	want := map[string]float64{"scaleUpStabilizationSeconds": 0, "scaleUpPods": 4, "scaleUpPercent": 100, "scaleDownStabilizationSeconds": 600, "minReplicas": 2, "maxReplicas": 8}
	for k, w := range want {
		if v, ok := got[k]; !ok || v != w {
			t.Errorf("%s = %v (present %v), want %v", k, v, ok, w)
		}
	}

	// -1 puts a window back on the chart default; 0 does it for the step.
	reset, zero := -1, 0
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{
		ScaleUpStabilizationSeconds: &reset, ScaleUpPods: &zero, ScaleUpPercent: &zero, ScaleDownStabilizationSeconds: &reset,
	}}); err != nil {
		t.Fatalf("PatchService reset: %v", err)
	}
	got = autoscaling()
	for _, k := range []string{"scaleUpStabilizationSeconds", "scaleUpPods", "scaleUpPercent", "scaleDownStabilizationSeconds"} {
		if v, ok := got[k]; ok {
			t.Errorf("reset %s still on the env: %v", k, v)
		}
	}
}

// Ingress request limits resolve service-over-project and land on every
// env of the service, previews included: a preview shares the same
// ingress as production.
func TestRequestLimits_ResolveOntoEnvs(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "preview", "feat/x", "alpha-web-pr-9"),
		seedEnv("alpha", "api", "production", "main", "alpha-api-production"),
	)
	ctx := context.Background()
	limits := func(env string) kube.KusoRequestLimits {
		t.Helper()
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", env)
		if err != nil {
			t.Fatalf("get %s: %v", env, err)
		}
		if e.Spec.RequestLimits == nil {
			return kube.KusoRequestLimits{}
		}
		return *e.Spec.RequestLimits
	}
	ip := func(v int) *int { return &v }

	// Project default reaches every service's envs.
	if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{RequestLimits: &PatchRequestLimits{MaxConcurrent: ip(300), RatePerSecond: ip(50)}}); err != nil {
		t.Fatalf("update project: %v", err)
	}
	want := kube.KusoRequestLimits{MaxConcurrent: 300, RatePerSecond: 50}
	for _, env := range []string{"alpha-web-production", "alpha-web-pr-9", "alpha-api-production"} {
		if got := limits(env); got != want {
			t.Errorf("%s after project default = %+v, want %+v", env, got, want)
		}
	}

	// A service overrides field by field: its own cap, the project's rate.
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{RequestLimits: &PatchRequestLimits{MaxConcurrent: ip(-1), Burst: ip(80)}}); err != nil {
		t.Fatalf("patch service: %v", err)
	}
	want = kube.KusoRequestLimits{MaxConcurrent: -1, RatePerSecond: 50, Burst: 80}
	for _, env := range []string{"alpha-web-production", "alpha-web-pr-9"} {
		if got := limits(env); got != want {
			t.Errorf("%s after service override = %+v, want %+v", env, got, want)
		}
	}
	if got := limits("alpha-api-production"); got != (kube.KusoRequestLimits{MaxConcurrent: 300, RatePerSecond: 50}) {
		t.Errorf("sibling service changed: %+v", got)
	}

	// 0 clears an override; with nothing set anywhere the env carries no
	// block and the chart default applies.
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{RequestLimits: &PatchRequestLimits{MaxConcurrent: ip(0), Burst: ip(0)}}); err != nil {
		t.Fatalf("clear service: %v", err)
	}
	if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{RequestLimits: &PatchRequestLimits{MaxConcurrent: ip(0), RatePerSecond: ip(0)}}); err != nil {
		t.Fatalf("clear project: %v", err)
	}
	for _, env := range []string{"alpha-web-production", "alpha-web-pr-9", "alpha-api-production"} {
		e, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", env)
		if e.Spec.RequestLimits != nil {
			t.Errorf("%s still carries limits after clearing: %+v", env, *e.Spec.RequestLimits)
		}
	}

	for name, bad := range map[string]PatchRequestLimits{
		"cap below -1": {MaxConcurrent: ip(-2)},
		"cap too big":  {MaxConcurrent: ip(1000001)},
		"rate too big": {RatePerSecond: ip(1000001)},
		"burst < 0":    {Burst: ip(-1)},
	} {
		b := bad
		if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{RequestLimits: &b}); !errors.Is(err, ErrInvalid) {
			t.Errorf("service %s: want ErrInvalid, got %v", name, err)
		}
		if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{RequestLimits: &b}); !errors.Is(err, ErrInvalid) {
			t.Errorf("project %s: want ErrInvalid, got %v", name, err)
		}
	}
}

// Fast scale-up multiplies whatever one pod may use, so it is only
// accepted on a service whose pods have a memory limit: then max
// replicas x limit is a known ceiling. A pod-size preset is enough.
func TestPatchService_FastScaleUpNeedsPodLimits(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	ctx := context.Background()
	ip := func(v int) *int { return &v }
	fast := PatchScaleRequest{Min: ip(2), Max: ip(8), ScaleUpPods: ip(4)}

	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &fast}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("fast scale-up without pod limits: want ErrInvalid, got %v", err)
	}
	// The default speed needs nothing, and neither does a service that
	// cannot autoscale.
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: ip(2), Max: ip(8)}}); err != nil {
		t.Fatalf("default speed: %v", err)
	}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: ip(2), Max: ip(2), ScaleUpPods: ip(4)}}); err != nil {
		t.Fatalf("fixed replicas: %v", err)
	}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{ScaleUpPods: ip(0)}}); err != nil {
		t.Fatalf("reset: %v", err)
	}

	limits := map[string]any{"requests": map[string]any{"cpu": "100m", "memory": "256Mi"}, "limits": map[string]any{"memory": "1Gi"}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &fast, Resources: &limits}); err != nil {
		t.Fatalf("fast scale-up with pod limits: %v", err)
	}
	// Dropping the limits afterwards would remove the ceiling.
	none := map[string]any{}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Resources: &none}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("clearing limits under fast scale-up: want ErrInvalid, got %v", err)
	}
	// An unrelated edit on a service that already runs fast without
	// limits (set before this rule existed) is not blocked.
	svc, _ := s.GetService(ctx, "alpha", "web")
	svc.Spec.Resources = nil
	if _, err := putServiceFixture(ctx, s.Kube, "kuso", svc); err != nil {
		t.Fatalf("seed legacy state: %v", err)
	}
	port := int32(4000)
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port}); err != nil {
		t.Fatalf("unrelated edit on a legacy fast service: %v", err)
	}
}

// TestPatchService_ScaleDoesNotTouchPreviewEnvs is the regression test for
// the preview-replica leak: a production scale change (min 2 / max 5 → HPA)
// must propagate to the production env but NOT to live preview envs, which
// are pinned to a single replica with no autoscaling.
func TestPatchService_ScaleDoesNotTouchPreviewEnvs(t *testing.T) {
	t.Parallel()
	one := 1
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		// A live preview env, pinned to 1 replica / no autoscaling.
		func() seed {
			sd := seedEnv("alpha", "web", "preview", "feat/x", "alpha-web-pr-9")
			// patch the seeded preview env to carry replicaCount=1
			return sd
		}(),
	)
	// Pre-set the preview env's replicaCount=1 (mirrors ensurePreviewEnv).
	if pe, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-pr-9"); err == nil {
		pe.Spec.ReplicaCount = &one
		_, _ = putEnvFixture(context.Background(), s.Kube, "kuso", pe)
	}

	mn, mx := 2, 5
	if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{
		Scale: &PatchScaleRequest{Min: &mn, Max: &mx},
	}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}

	// Production env should have gained the HPA (min 2).
	prod, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if prod.Spec.Autoscaling == nil || prod.Spec.Autoscaling.MinReplicas != 2 {
		t.Errorf("production env should get HPA min 2, got %+v", prod.Spec.Autoscaling)
	}
	// Preview env must be untouched: no HPA, still 1 replica.
	prev, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-pr-9")
	if prev.Spec.Autoscaling != nil {
		t.Errorf("preview env must NOT get production's HPA, got %+v", prev.Spec.Autoscaling)
	}
	if prev.Spec.ReplicaCount == nil || *prev.Spec.ReplicaCount != 1 {
		t.Errorf("preview env replicaCount should stay 1, got %v", prev.Spec.ReplicaCount)
	}
}

// Changing a project's default branch must restamp env.Spec.Branch on envs
// still tracking the old default — build promotion filters on branch match,
// so a stranded env silently stops deploying (the 2026-07 saiton incident:
// deploy/kuso → main left production at image=nil, 0/0, no error anywhere).
// Envs on other branches (PR previews) and envs of services with an explicit
// repo-branch pin must be left alone.
func TestUpdate_DefaultBranchRestampsEnvs(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{
			DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"},
		}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "preview", "feat/x", "alpha-web-pr-9"),
		// A second service explicitly pinned to "main" — the pin means the
		// user chose that branch by name; a project-default change must not
		// move it.
		seedService("alpha", "worker", kube.KusoServiceSpec{
			Project: "alpha", Port: 3000,
			Repo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"},
		}),
		seedEnv("alpha", "worker", "production", "main", "alpha-worker-production"),
	)

	if _, err := s.Update(context.Background(), "alpha", UpdateProjectRequest{
		DefaultRepo: &CreateProjectRepoSpec{DefaultBranch: "develop"},
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	web, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if web.Spec.Branch != "develop" {
		t.Errorf("production env should follow the new default branch, got %q", web.Spec.Branch)
	}
	prev, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-pr-9")
	if prev.Spec.Branch != "feat/x" {
		t.Errorf("preview env branch must stay pinned to its PR branch, got %q", prev.Spec.Branch)
	}
	worker, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-worker-production")
	if worker.Spec.Branch != "main" {
		t.Errorf("explicitly-pinned service's env must not follow the project default, got %q", worker.Spec.Branch)
	}
}

// Same contract at the service level: PatchService with a repo.branch change
// restamps this service's envs that tracked the old effective branch.
func TestPatchService_RepoBranchRestampsEnvs(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{
			DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"},
		}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "preview", "feat/x", "alpha-web-pr-9"),
	)

	if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{
		Repo: &PatchRepoRequest{URL: "x", Branch: "develop"},
	}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}

	prod, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if prod.Spec.Branch != "develop" {
		t.Errorf("production env should follow the service repo branch, got %q", prod.Spec.Branch)
	}
	prev, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-pr-9")
	if prev.Spec.Branch != "feat/x" {
		t.Errorf("preview env branch must stay pinned to its PR branch, got %q", prev.Spec.Branch)
	}
}

// platformApiEgress must reach the env CR (the chart stamps the pod label
// off the env, not the service) — same contract as privateEgress.
func TestPatchService_PlatformAPIEgressPropagatesToEnvironments(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	on := true
	if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{
		PlatformAPIEgress: &on,
	}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	svc, _ := s.GetService(context.Background(), "alpha", "web")
	if !svc.Spec.PlatformAPIEgress {
		t.Fatalf("service spec should carry platformApiEgress=true")
	}
	env, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if !env.Spec.PlatformAPIEgress {
		t.Errorf("env spec should mirror platformApiEgress=true")
	}
}

// The web settings panel PATCHes volumes as {name, mountPath, sizeGi}
// only; that used to reset an RWX volume to the RWO default class.
func TestPatchService_VolumesKeepStorageClassAndAccessMode(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Volumes: []kube.KusoVolume{
			{Name: "data", MountPath: "/data", SizeGi: 5, StorageClass: "longhorn", AccessMode: "RWX"},
		}}),
	)
	vols := []VolumePatch{{Name: "data", MountPath: "/data", SizeGi: 10}}
	out, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{Volumes: &vols})
	if err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	v := out.Spec.Volumes[0]
	if v.StorageClass != "longhorn" || v.AccessMode != "ReadWriteMany" || v.SizeGi != 10 {
		t.Fatalf("volume = %+v, want longhorn/RWX/10", v)
	}
}

func TestPatchService_PreviewToggleKeepsSeedAndReviewURL(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Previews: &kube.KusoServicePreviews{ReviewURL: true, Seed: "npm run seed"}}),
	)
	out, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{Previews: &PatchPreviewsRequest{Disabled: true}})
	if err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	p := out.Spec.Previews
	if p == nil || !p.Disabled || !p.ReviewURL || p.Seed != "npm run seed" {
		t.Fatalf("previews = %+v", p)
	}
}

// The env chart silently drops bad volumes and malformed quantities, so
// they must fail at write time with a message the user can act on.
func TestPatchService_RejectsBadVolumesAndQuantities(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
	)
	ctx := context.Background()
	vols := map[string][]VolumePatch{
		"bad name": {{Name: "Data_1", MountPath: "/data"}},
		"relative": {{Name: "data", MountPath: "data"}},
		"dup name": {{Name: "data", MountPath: "/a"}, {Name: "data", MountPath: "/b"}},
		"dup path": {{Name: "a", MountPath: "/data"}, {Name: "b", MountPath: "/data"}},
	}
	for name, v := range vols {
		if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &v}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
	bad := map[string]any{"limits": map[string]any{"memory": "lots"}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Resources: &bad}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad quantity: want ErrInvalid, got %v", err)
	}
	good := map[string]any{"requests": map[string]any{"cpu": "100m", "memory": "256Mi"}, "limits": map[string]any{"memory": "1Gi"}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Resources: &good}); err != nil {
		t.Errorf("valid resources rejected: %v", err)
	}
}
