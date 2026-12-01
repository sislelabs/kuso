package instancepg

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/instancesecrets"
	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

// A project in its own namespace (kuso-<name>) that uses the cluster DB
// must count as a consumer, or DELETE /api/instance-pg passes its "no
// consumers" gate and drops a DB that project still mounts.
func TestListConsumers_SeesCustomNamespaceProjects(t *testing.T) {
	t.Parallel()
	addon := func(ns, name, project string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(schema.GroupVersionKind{Group: kube.GVRAddons.Group, Version: kube.GVRAddons.Version, Kind: "KusoAddon"})
		u.SetNamespace(ns)
		u.SetName(name)
		_ = unstructured.SetNestedField(u.Object, map[string]any{"project": project, "kind": "postgres", "useInstanceAddon": "pg"}, "spec")
		return u
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{kube.GVRAddons: "KusoAddonList"})
	for _, o := range []*unstructured.Unstructured{
		addon("kuso", "home-db", "home"),
		addon("kuso-koreni", "koreni-db", "koreni"),
	} {
		if err := dyn.Tracker().Create(kube.GVRAddons, o, o.GetNamespace()); err != nil {
			t.Fatal(err)
		}
	}
	s := &Service{Kube: &kube.Client{Dynamic: dyn}, Namespace: "kuso"}
	got, err := s.listConsumers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, p := range got {
		seen[p] = true
	}
	if !seen["home"] || !seen["koreni"] || len(got) != 2 {
		t.Fatalf("consumers = %v, want [home koreni]", got)
	}
}

// A project starts using the server while it is being disabled.
func TestDisable_TenantAddedMeanwhileKeepsTheServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	server := &unstructured.Unstructured{Object: map[string]any{}}
	server.SetGroupVersionKind(schema.GroupVersionKind{Group: kube.GVRAddons.Group, Version: kube.GVRAddons.Version, Kind: "KusoAddon"})
	server.SetNamespace("kuso")
	server.SetName(addonCRName())
	server.SetLabels(map[string]string{LabelInstancePG: "true"})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{kube.GVRAddons: "KusoAddonList"})
	if err := dyn.Tracker().Create(kube.GVRAddons, server, "kuso"); err != nil {
		t.Fatal(err)
	}
	cs := k8sfake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: instancesecrets.SecretName, Namespace: "kuso"},
		Data: map[string][]byte{adminSecretKey: []byte("postgres://admin")}})
	kubetest.Strict(cs)
	k := &kube.Client{Dynamic: dyn, Clientset: cs}
	s := New(k, "kuso", instancesecrets.New(k, "kuso"), nil)
	tenant := server.DeepCopy()
	tenant.SetName("shop-db")
	tenant.SetNamespace("kuso-shop")
	tenant.SetLabels(nil)
	_ = unstructured.SetNestedField(tenant.Object, map[string]any{"project": "shop", "kind": "postgres", "useInstanceAddon": "pg"}, "spec")
	// It lands as the DSN is dropped.
	cs.PrependReactor("*", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if u, ok := a.(k8stesting.UpdateAction); ok && u.GetObject().(*corev1.Secret).Name == instancesecrets.SecretName {
			_ = dyn.Tracker().Create(kube.GVRAddons, tenant, "kuso-shop")
		}
		return false, nil, nil
	})
	if err := s.Disable(ctx); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if a, err := s.findManagedAddon(ctx); err != nil || a == nil {
		t.Errorf("the server was deleted under its tenant: %v", err)
	}
	if dsn, _ := s.readAdminDSN(ctx); dsn != "postgres://admin" {
		t.Errorf("admin dsn = %q, want it back", dsn)
	}
}
