package previewdb

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// newTestCloner builds a Cloner backed by a fake dynamic client, seeded with a
// project + the given addon CRs. The Cloner's Addons service shares the same fake
// client, so EnsureEnvAddons' List/Add/Get all hit the same store.
func newTestCloner(t *testing.T, project string, addonCRs ...*kube.KusoAddon) (*Cloner, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		kube.GVRProjects:     "KusoProjectList",
		kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons:       "KusoAddonList",
		kube.GVRServices:     "KusoServiceList",
		kube.GVRCrons:        "KusoCronList",
	})
	mustSeed(t, dyn, kube.GVRProjects, "KusoProject", &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: project, Namespace: "kuso"},
		Spec:       kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}},
	})
	for _, a := range addonCRs {
		mustSeed(t, dyn, kube.GVRAddons, "KusoAddon", a)
	}
	k := &kube.Client{Dynamic: dyn}
	return &Cloner{
		Kube:    k,
		Addons:  addons.New(k, "kuso"),
		Logger:  slog.Default(),
		BaseCtx: context.Background(),
	}, dyn
}

func mustSeed(t *testing.T, dyn *dynamicfake.FakeDynamicClient, gvr schema.GroupVersionResource, kind string, obj any) {
	t.Helper()
	m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
	if u.GetNamespace() == "" {
		u.SetNamespace("kuso")
	}
	if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
		t.Fatalf("seed %s: %v", kind, err)
	}
}

func addonCR(project, short, kind string) *kube.KusoAddon {
	return &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name:      project + "-" + short,
			Namespace: "kuso",
			// addons.List filters by the project label, so a seeded addon must
			// carry it to be discoverable.
			Labels: map[string]string{kube.LabelProject: project},
		},
		Spec: kube.KusoAddonSpec{Project: project, Kind: kind},
	}
}

// TestEnsureEnvAddons_NamesLabelsKinds verifies that a named env clones every
// requested stateful kind, names each clone "<short>-<env>", labels it env=<env>,
// and returns the clones' conn-secret names. Non-requested kinds are skipped.
func TestEnsureEnvAddons_NamesLabelsKinds(t *testing.T) {
	t.Parallel()
	c, dyn := newTestCloner(t, "alpha",
		addonCR("alpha", "pg", "postgres"),
		addonCR("alpha", "cache", "redis"),
		addonCR("alpha", "files", "s3"),
	)

	conns, err := c.EnsureEnvAddons(context.Background(), "alpha", "staging", EnvAddonOpts{
		Kinds: []string{"postgres", "redis"}, // NOT s3 → s3 must be skipped
	})
	if err != nil {
		t.Fatalf("EnsureEnvAddons: %v", err)
	}

	wantConns := []string{"alpha-cache-staging-conn", "alpha-pg-staging-conn"}
	got := append([]string(nil), conns...)
	sort.Strings(got)
	if len(got) != len(wantConns) || got[0] != wantConns[0] || got[1] != wantConns[1] {
		t.Fatalf("conns = %v, want %v", got, wantConns)
	}

	// The clones exist with the canonical env label.
	for _, short := range []string{"pg-staging", "cache-staging"} {
		a := getAddon(t, dyn, "alpha-"+short)
		if a == nil {
			t.Fatalf("clone alpha-%s not created", short)
		}
		if a.Labels[kube.LabelEnv] != "staging" {
			t.Fatalf("clone alpha-%s env label = %q, want staging", short, a.Labels[kube.LabelEnv])
		}
		// Named-env clones carry NO preview labels.
		if _, ok := a.Labels["kuso.sislelabs.com/preview-pr"]; ok {
			t.Fatalf("clone alpha-%s should not carry a preview-pr label", short)
		}
	}

	// s3 was not requested → no s3 clone.
	if getAddon(t, dyn, "alpha-files-staging") != nil {
		t.Fatalf("s3 clone created but s3 kind was not requested")
	}
}

// TestEnsureEnvAddons_SkipsExistingCloneAndEnvScopedSources verifies idempotency
// (an existing clone is reused, not duplicated) and that an addon already scoped
// to an env (a clone) is never cloned again.
func TestEnsureEnvAddons_SkipsEnvScopedSources(t *testing.T) {
	t.Parallel()
	// Source pg + an already-env-scoped addon (a clone) that must be ignored.
	cloneSrc := addonCR("alpha", "pg-staging", "postgres")
	cloneSrc.Labels[kube.LabelEnv] = "staging" // keep the project label addonCR set
	c, dyn := newTestCloner(t, "alpha",
		addonCR("alpha", "pg", "postgres"),
		cloneSrc,
	)

	conns, err := c.EnsureEnvAddons(context.Background(), "alpha", "qa", EnvAddonOpts{Kinds: []string{"postgres"}})
	if err != nil {
		t.Fatalf("EnsureEnvAddons: %v", err)
	}
	// Only the real source got cloned → alpha-pg-qa. The env-scoped pg-staging
	// was skipped (no alpha-pg-staging-qa).
	if len(conns) != 1 || conns[0] != "alpha-pg-qa-conn" {
		t.Fatalf("conns = %v, want [alpha-pg-qa-conn]", conns)
	}
	if getAddon(t, dyn, "alpha-pg-staging-qa") != nil {
		t.Fatalf("an env-scoped source was cloned — clone-of-a-clone bug")
	}
}

// TestEnsureEnvAddons_NameSuffixPreservesPrNNaming pins the preview clone
// contract: with NameSuffix the clone NAME stays "<base>-pr-N" (DeletePRAddons +
// the canvas -pr-N regex depend on it) even though the env-label SCOPE is
// "preview-pr-N". Regression guard for the EnsureEnvAddons generalization. Calls
// EnsureEnvAddons directly with SeedAll=false so no seed goroutine is spawned (the
// fake has no real cluster for a seed Job).
func TestEnsureEnvAddons_NameSuffixPreservesPrNNaming(t *testing.T) {
	t.Parallel()
	c, dyn := newTestCloner(t, "alpha", addonCR("alpha", "pg", "postgres"))

	conns, err := c.EnsureEnvAddons(context.Background(), "alpha", "preview-pr-36", EnvAddonOpts{
		Kinds:      []string{"postgres"},
		NameSuffix: "-pr-36",
		PreviewPR:  "36",
	})
	if err != nil {
		t.Fatalf("EnsureEnvAddons: %v", err)
	}
	if len(conns) != 1 || conns[0] != "alpha-pg-pr-36-conn" {
		t.Fatalf("conns = %v, want [alpha-pg-pr-36-conn]", conns)
	}
	clone := getAddon(t, dyn, "alpha-pg-pr-36")
	if clone == nil {
		t.Fatalf("clone alpha-pg-pr-36 not created (naming regression — got -preview-pr-N?)")
	}
	if clone.Labels[kube.LabelEnv] != "preview-pr-36" {
		t.Fatalf("clone env label = %q, want preview-pr-36", clone.Labels[kube.LabelEnv])
	}
	if clone.Labels["kuso.sislelabs.com/preview-pr"] != "36" {
		t.Fatalf("clone missing preview-pr=36 source-tracking label: %v", clone.Labels)
	}
}

// TestEnsureEnvAddons_CloneCarriesTLS pins spec fidelity between a source addon
// and its per-env clone: a tls=require source must clone into a tls=require
// preview DB. A dropped TLS field means the clone's conn secret advertises
// sslmode=disable — apps that gate on "no sslmode=disable in production"
// (previews inherit the production ENVIRONMENT via shared secrets) crashloop.
func TestEnsureEnvAddons_CloneCarriesTLS(t *testing.T) {
	t.Parallel()
	src := addonCR("alpha", "pg", "postgres")
	src.Spec.TLS = "require"
	src.Spec.Version, src.Spec.Variant, src.Spec.AppRole = "17", "pgvector", true
	c, dyn := newTestCloner(t, "alpha", src)

	if _, err := c.EnsureEnvAddons(context.Background(), "alpha", "preview-pr-37", EnvAddonOpts{
		Kinds:      []string{"postgres"},
		NameSuffix: "-pr-37",
		PreviewPR:  "37",
	}); err != nil {
		t.Fatalf("EnsureEnvAddons: %v", err)
	}
	clone := getAddon(t, dyn, "alpha-pg-pr-37")
	if clone == nil {
		t.Fatalf("clone alpha-pg-pr-37 not created")
	}
	if clone.Spec.Variant != "pgvector" || clone.Spec.ImagePin == nil || !clone.Spec.AppRole {
		t.Errorf("clone variant = %q pin = %v appRole = %v; a dump of the source can't replay into it", clone.Spec.Variant, clone.Spec.ImagePin, clone.Spec.AppRole)
	}
	if clone.Spec.TLS != "require" {
		t.Fatalf("clone tls = %q, want require (source spec.tls dropped by the cloner)", clone.Spec.TLS)
	}
}

// An instance tenant created before Add refused tls=require there must still
// clone: the cloner drops the inert value rather than inheriting the refusal.
func TestEnsureEnvAddons_InstanceTenantDropsInertTLS(t *testing.T) {
	t.Parallel()
	src := addonCR("alpha", "pg", "postgres")
	src.Spec.TLS = "require"
	src.Spec.UseInstanceAddon = "pg"
	c, _ := newTestCloner(t, "alpha", src)
	// No instance secrets: the provision itself fails further on, past the
	// TLS guard, which is all this needs.
	c.Kube.Clientset = kubefake.NewSimpleClientset()

	_, err := c.EnsureEnvAddons(context.Background(), "alpha", "preview-pr-38", EnvAddonOpts{
		Kinds:      []string{"postgres"},
		NameSuffix: "-pr-38",
		PreviewPR:  "38",
	})
	if err != nil && strings.Contains(err.Error(), "tls=require") {
		t.Fatalf("instance-tenant clone refused over inert tls: %v", err)
	}
}

func getAddon(t *testing.T, dyn *dynamicfake.FakeDynamicClient, name string) *kube.KusoAddon {
	t.Helper()
	u, err := dyn.Resource(kube.GVRAddons).Namespace("kuso").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	var a kube.KusoAddon
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &a); err != nil {
		t.Fatalf("decode addon %s: %v", name, err)
	}
	return &a
}

// The clone's conn replaces the source's, so a dropped pooler hands the app
// POOLER_URL="", and a dropped placement schedules it on any node.
func TestEnsureEnvAddons_CloneCarriesPoolerAndPlacement(t *testing.T) {
	t.Parallel()
	src := addonCR("alpha", "pg", "postgres")
	src.Spec.Pooler = &kube.KusoAddonPooler{Enabled: true, PoolSize: 10}
	src.Spec.Placement = &kube.KusoPlacement{Labels: map[string]string{"region": "eu"}}
	c, dyn := newTestCloner(t, "alpha", src)

	if _, err := c.EnsureEnvAddons(context.Background(), "alpha", "staging", EnvAddonOpts{
		Kinds:      []string{"postgres"},
		NameSuffix: "-staging",
	}); err != nil {
		t.Fatalf("EnsureEnvAddons: %v", err)
	}
	clone := getAddon(t, dyn, "alpha-pg-staging")
	if clone == nil {
		t.Fatalf("clone alpha-pg-staging not created")
	}
	if clone.Spec.Pooler == nil || !clone.Spec.Pooler.Enabled || clone.Spec.Pooler.PoolSize != 10 {
		t.Errorf("clone pooler = %+v, want the source's", clone.Spec.Pooler)
	}
	if clone.Spec.Placement == nil || clone.Spec.Placement.Labels["region"] != "eu" {
		t.Errorf("clone placement = %+v, want the source's", clone.Spec.Placement)
	}
}

// ISO-02: PR code holding a superuser DSN can run shell commands in the
// clone pod, so the clone's role is no stronger than its source's.
func TestEnsurePRAddons_CloneFollowsSourceAppRole(t *testing.T) {
	t.Parallel()
	plain, role, ha := addonCR("alpha", "old", "postgres"), addonCR("alpha", "new", "postgres"), addonCR("alpha", "ha", "postgres")
	role.Spec.AppRole = true
	ha.Spec.HA = true
	c, dyn := newTestCloner(t, "alpha", plain, role, ha)
	if _, _, err := c.EnsurePRAddons(context.Background(), "alpha", 7, ""); err != nil {
		t.Fatal(err)
	}
	for short, want := range map[string]bool{"old-pr-7": false, "new-pr-7": true, "ha-pr-7": true} {
		a := getAddon(t, dyn, "alpha-"+short)
		if a == nil {
			t.Fatalf("clone %s not created", short)
		}
		if a.Spec.AppRole != want {
			t.Errorf("%s: appRole = %v, want %v", short, a.Spec.AppRole, want)
		}
	}
}
