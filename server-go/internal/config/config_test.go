package config

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func newService(t *testing.T, kusoSpec map[string]any, hasZeropodNs bool) *Service {
	t.Helper()
	cs := fake.NewSimpleClientset()
	if hasZeropodNs {
		_, _ = cs.CoreV1().Namespaces().Create(context.Background(), &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "zeropod-system"},
		}, metav1.CreateOptions{})
	}
	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		kube.GVRKuso: "KusoList",
	})
	if kusoSpec != nil {
		k := &kube.Kuso{
			ObjectMeta: metav1.ObjectMeta{Name: "kuso", Namespace: "kuso"},
			Spec:       kusoSpec,
		}
		m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(k)
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(kube.GVRKuso.GroupVersion().WithKind("Kuso"))
		if err := dyn.Tracker().Create(kube.GVRKuso, u, "kuso"); err != nil {
			t.Fatalf("seed kuso: %v", err)
		}
	}
	return New(&kube.Client{Clientset: cs, Dynamic: dyn}, "kuso")
}

func TestReload_AppliesCROverlay(t *testing.T) {
	t.Parallel()
	s := newService(t, map[string]any{
		"kuso": map[string]any{
			"console": map[string]any{"enabled": true},
			"admin":   map[string]any{"disabled": true},
			"shell":   map[string]any{"disabled": true},
		},
	}, true)
	if err := s.Reload(context.Background()); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	feats := s.Features()
	if !feats.ConsoleEnabled {
		t.Error("ConsoleEnabled should be true from CR overlay")
	}
	if !feats.AdminDisabled {
		t.Error("AdminDisabled should be true from CR overlay")
	}
	if !feats.ShellDisabled {
		t.Error("ShellDisabled should be true from CR overlay")
	}
	if !feats.Sleep {
		t.Error("Sleep should be true (zeropod-system ns present)")
	}
	if got := s.Settings(); got["kuso"] == nil {
		t.Errorf("settings cache missing kuso key: %+v", got)
	}
}

func TestReload_NoCRGivesEmptySettings(t *testing.T) {
	t.Parallel()
	s := newService(t, nil, false)
	if err := s.Reload(context.Background()); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := s.Settings(); len(got) != 0 {
		t.Errorf("expected empty settings, got %+v", got)
	}
	if s.Features().Sleep {
		t.Error("Sleep should be false without zeropod ns")
	}
}

func TestUpdateSettings_RefusesAdminDisabled(t *testing.T) {
	t.Parallel()
	s := newService(t, map[string]any{
		"kuso": map[string]any{"admin": map[string]any{"disabled": true}},
	}, false)
	_ = s.Reload(context.Background())
	if err := s.UpdateSettings(context.Background(), map[string]any{"kuso": map[string]any{}}); err == nil {
		t.Fatal("expected admin-disabled error")
	}
}

func TestFeaturesFromEnv(t *testing.T) {
	// t.Setenv + t.Parallel are incompatible.
	t.Setenv("GITHUB_CLIENT_ID", "id")
	t.Setenv("GITHUB_CLIENT_SECRET", "sec")
	t.Setenv("GITHUB_CLIENT_CALLBACKURL", "cb")
	t.Setenv("GITHUB_CLIENT_ORG", "org")
	t.Setenv("KUSO_BUILD_REGISTRY", "registry.example.com")
	feats := featuresFromEnv()
	if !feats.GithubAuth {
		t.Error("GithubAuth should be true when all GitHub envs are set")
	}
	if !feats.BuildPipeline {
		t.Error("BuildPipeline should be true when KUSO_BUILD_REGISTRY is set")
	}
	if feats.OAuth2Auth {
		t.Error("OAuth2Auth should be false without OAUTH2 envs")
	}
}

// TestDefaultBaseDomain verifies the served-app domain comes from
// KUSO_DOMAIN, with the legacy literal only as the unset fallback —
// the decoupling that lets a fresh install serve apps on its own
// domain without code changes. t.Setenv forbids t.Parallel.
func TestDefaultBaseDomain(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "apps.example.com")
	if got := DefaultBaseDomain(); got != "apps.example.com" {
		t.Errorf("with KUSO_DOMAIN set: got %q, want apps.example.com", got)
	}

	t.Setenv("KUSO_DOMAIN", "")
	if got := DefaultBaseDomain(); got != fallbackBaseDomain {
		t.Errorf("with KUSO_DOMAIN unset: got %q, want fallback %q", got, fallbackBaseDomain)
	}
}

// The cluster config form PUT only the keys it edits, and UpdateSettings
// replaced the whole spec, wiping banner/registry/templates.
func TestUpdateSettings_MergesTopLevelKeys(t *testing.T) {
	t.Parallel()
	s := newService(t, map[string]any{
		"clusterissuer": "letsencrypt-prod",
		"registry":      map[string]any{"enabled": true},
	}, false)
	_ = s.Reload(context.Background())
	if err := s.UpdateSettings(context.Background(), map[string]any{"clusterissuer": "letsencrypt-staging"}); err != nil {
		t.Fatal(err)
	}
	got := s.Settings()
	if got["clusterissuer"] != "letsencrypt-staging" {
		t.Errorf("clusterissuer = %v", got["clusterissuer"])
	}
	if got["registry"] == nil {
		t.Errorf("registry wiped by an update that didn't mention it: %+v", got)
	}
}

// Installs never created the singleton CR, so every settings write on
// them 404'd ("kuso CR not found") until one was made by hand.
func TestUpdateSettings_CreatesMissingCR(t *testing.T) {
	t.Parallel()
	s := newService(t, nil, false)
	_ = s.Reload(context.Background())
	if err := s.UpdateSettings(context.Background(), map[string]any{
		"dependencyUpdates": map[string]any{"enabled": true},
		"banner":            nil,
	}); err != nil {
		t.Fatal(err)
	}
	got := s.Settings()
	du, _ := got["dependencyUpdates"].(map[string]any)
	if du["enabled"] != true {
		t.Errorf("dependencyUpdates = %+v", got["dependencyUpdates"])
	}
	if _, ok := got["banner"]; ok {
		t.Errorf("a null key was written into the new CR: %+v", got)
	}
}

func TestReload_RemovedSettingFallsBackToTheEnvironment(t *testing.T) {
	t.Parallel()
	s := newService(t, map[string]any{"kuso": map[string]any{
		"shell": map[string]any{"disabled": true}, "console": map[string]any{"enabled": true}, "admin": map[string]any{"disabled": false},
	}}, false)
	if err := s.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f := s.Features(); !f.ShellDisabled || !f.ConsoleEnabled {
		t.Fatalf("settings not applied: %+v", f)
	}
	if err := s.UpdateSettings(t.Context(), map[string]any{"kuso": nil}); err != nil {
		t.Fatal(err)
	}
	if got, want := s.Features(), New(s.Kube, "kuso").Features(); got != want {
		t.Errorf("after removing the settings: %+v, a restarted server has %+v", got, want)
	}
}
