package uptime

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// One project's uptime must not read every other project's services and
// environments, and both reads must agree on what is checked.
func TestKubeClusterTargets_OneProject(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
	})
	create := func(gvr schema.GroupVersionResource, kind string, v any) {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(v)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		if err := dyn.Tracker().Create(gvr, u, u.GetNamespace()); err != nil {
			t.Fatal(err)
		}
	}
	var deps []runtime.Object
	for _, p := range []string{"shop", "blog"} {
		ns := "ns-" + p
		project := &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: p, Namespace: "kuso"}}
		project.Spec.Uptime = &kube.KusoProjectUptime{Disabled: p == "shop"}
		create(kube.GVRProjects, "KusoProject", project)
		create(kube.GVRServices, "KusoService", &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: p + "-web", Namespace: ns, Labels: map[string]string{kube.LabelProject: p}}})
		for _, env := range []string{"production", "staging", "preview-pr-1"} {
			e := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: p + "-web-" + env, Namespace: ns,
				Labels: map[string]string{kube.LabelProject: p, kube.LabelEnv: env}}}
			e.Spec.Project, e.Spec.Service, e.Spec.Kind = p, p+"-web", "production"
			create(kube.GVREnvironments, "KusoEnvironment", e)
			deps = append(deps, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: e.Name, Namespace: ns}})
		}
	}
	k := KubeCluster{Kube: &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset(deps...)}}

	all, err := k.Targets(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, x := range all {
		names = append(names, x.Env)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"blog-web-production", "shop-web-production"}) {
		t.Fatalf("all targets = %v", names)
	}

	dyn.ClearActions()
	one, err := k.Targets(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].Env != "shop-web-production" || !one[0].Disabled {
		t.Fatalf("shop targets = %+v, want its disabled production env", one)
	}
	for _, a := range dyn.Actions() {
		list, ok := a.(k8stesting.ListAction)
		if !ok || a.GetResource() == kube.GVRProjects {
			continue
		}
		if got := list.GetListRestrictions().Labels.String(); got != kube.LabelProject+"=shop" {
			t.Errorf("listed %s with selector %q, want only the project's", a.GetResource().Resource, got)
		}
	}
}

// A production env that was deployed and lost its Deployment is checked (and
// found down), not paused.
func TestBuildTargets_DeletedDeploymentIsNotPaused(t *testing.T) {
	t.Parallel()
	svc := kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso"}}
	env := kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso"},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production", Image: &kube.KusoImage{Repository: "r", Tag: "1"}}}
	get := func() Target {
		return BuildTargets(nil, []kube.KusoService{svc}, []kube.KusoEnvironment{env}, map[string]Workload{}, nil)[0]
	}
	if p := get().Paused; p != "" {
		t.Errorf("paused = %q", p)
	}
	env.Spec.Image = nil
	if p := get().Paused; p != PausedNoDeployment {
		t.Errorf("never deployed: paused = %q", p)
	}
}

// A production service without a Deployment (waiting for its first build)
// must not cost a live apiserver GET on every read once the informer knows
// there is none.
func TestKubeClusterTargets_SyncedCacheMissMakesNoLiveGet(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRKuso: "KusoList", kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList",
		kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	})
	for gvr, obj := range map[schema.GroupVersionResource]any{
		kube.GVRServices: &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "shop-web", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop"}}},
		kube.GVREnvironments: &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "shop-web-production", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop", kube.LabelEnv: "production"}},
			Spec:       kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web", Kind: "production"},
		},
	} {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetAPIVersion(gvr.GroupVersion().String())
		u.SetKind("Kuso" + map[schema.GroupVersionResource]string{kube.GVRServices: "Service", kube.GVREnvironments: "Environment"}[gvr])
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	cs := kubefake.NewSimpleClientset()
	var gets atomic.Int32
	cs.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		gets.Add(1)
		return false, nil, nil
	})
	kc := &kube.Client{Dynamic: dyn, Clientset: cs}
	kc.Cache = kube.NewCache(kc)
	kc.Cache.Start()
	t.Cleanup(kc.Cache.Stop)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !kc.Cache.WaitForSync(ctx) {
		t.Fatal("informers did not sync")
	}
	targets, err := KubeCluster{Kube: kc}.Targets(ctx, "")
	if err != nil || len(targets) != 1 || targets[0].Unknown {
		t.Fatalf("targets = %+v, err %v, want the one env, known to have no Deployment", targets, err)
	}
	if n := gets.Load(); n != 0 {
		t.Errorf("%d live Deployment GETs after the cache synced", n)
	}
}
