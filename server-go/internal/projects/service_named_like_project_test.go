package projects

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// ux H3: the staging copy of service "shop" in project "shop" is
// "shop-staging", which every lookup took for the CR name of a service
// "staging".
func TestServiceNamedLikeItsProject_StagingCopyResolves(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRKuso: "KusoList", kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	})
	mkSvc := func(crName, project, short string) seed {
		sd := seedService(project, short, kube.KusoServiceSpec{Project: project})
		sd.obj.SetName(crName)
		return sd
	}
	for _, sd := range []seed{
		seedProject("shop", kube.KusoProjectSpec{}),
		seedProject("two", kube.KusoProjectSpec{}),
		mkSvc("shop-shop", "shop", "shop"),
		mkSvc("shop-shop-staging", "shop", "shop-staging"),
		mkSvc("shop-api", "shop", "api"),
		// Both readings of "two-x" exist: the CR name wins, as before.
		mkSvc("two-x", "two", "x"),
		mkSvc("two-two-x", "two", "two-x"),
	} {
		if err := dyn.Tracker().Create(sd.gvr, sd.obj, sd.obj.GetNamespace()); err != nil {
			t.Fatal(err)
		}
	}
	kc := &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}
	kc.Cache = kube.NewCache(kc)
	kc.Cache.Start()
	t.Cleanup(kc.Cache.Stop)
	if !kc.Cache.WaitForSync(t.Context()) {
		t.Fatal("cache never synced")
	}
	s := New(kc, "kuso")
	ctx := context.Background()
	if _, err := s.GetService(ctx, "shop", "shop-staging"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("without name lookup: err = %v, want the old 404", err)
	}
	kube.UseForServiceNames(kc.Cache)
	t.Cleanup(func() { kube.UseForServiceNames(nil) })
	for _, tc := range [][3]string{
		{"shop", "shop-staging", "shop-shop-staging"},
		{"shop", "shop-shop-staging", "shop-shop-staging"},
		{"shop", "shop", "shop-shop"},
		{"shop", "api", "shop-api"},
		{"shop", "shop-api", "shop-api"},
		{"two", "two-x", "two-x"},
	} {
		svc, err := s.GetService(ctx, tc[0], tc[1])
		if err != nil || svc.Name != tc[2] {
			t.Errorf("GetService(%s, %s) = %v, %v; want %s", tc[0], tc[1], svc, err, tc[2])
		}
	}
	// Given by its CR name, "two-x" was checked and "x" was changed.
	replicas := 3
	req := ServiceChangesRequest{Patch: &PatchServiceRequest{Scale: &PatchScaleRequest{Min: &replicas}}}
	if _, err := s.ApplyServiceChanges(ctx, "two", "two-two-x", req); !errors.Is(err, ErrNotFound) {
		t.Errorf("changes to two-two-x: err = %v, want them refused", err)
	}
	if got := kube.ServiceShort("shop", "shop-staging"); got != "shop-staging" {
		t.Errorf("short = %q", got)
	}
	if got := envCRNameFor("shop", "shop-staging", "production"); got != "shop-shop-staging-production" {
		t.Errorf("env CR = %q", got)
	}
	if _, err := s.GetService(ctx, "shop", "shop-nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
}
