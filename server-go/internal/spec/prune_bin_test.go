package spec

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/crons"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/trash"
)

// clients-7: what prune deletes goes to the recycle bin like any other
// delete, and the next apply leaves what is in the bin alone.
func TestApply_PruneDeletesIntoTheBin(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRServices: "KusoServiceList", kube.GVRCrons: "KusoCronList", kube.GVRBuilds: "KusoBuildList", kube.GVRRuns: "KusoRunList",
		addons.GVRCNPGCluster: "ClusterList",
	})
	seed := func(gvr schema.GroupVersionResource, kind string, obj any) {
		t.Helper()
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	labels := map[string]string{kube.LabelProject: "shop"}
	seed(kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "kuso", UID: "u1"}})
	seed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "shop-db", Namespace: "kuso", Labels: labels},
		Spec: kube.KusoAddonSpec{Project: "shop", Kind: "postgres"}})
	seed(kube.GVRServices, "KusoService", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-old", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop", kube.LabelService: "old"}},
		Spec:       kube.KusoServiceSpec{Project: "shop", SharedEnvKeys: []string{}, SubscribedAddons: []string{}}})
	kc := &kube.Client{Dynamic: dyn, Clientset: fake.NewSimpleClientset()}
	psvc, asvc := projects.New(kc, "kuso"), addons.New(kc, "kuso")
	bin := &trash.Service{DB: d, Kube: kc, Namespace: "kuso", Projects: psvc, Addons: asvc, Retention: 48 * time.Hour, Logger: slog.New(slog.DiscardHandler)}
	r := &Reconciler{Projects: psvc, Addons: asvc, Crons: crons.New(kc, "kuso"), Bin: bin}

	f := &File{Project: "shop", Prune: true}
	apply := func() *Plan {
		t.Helper()
		plan, err := PlanFor(ctx, kc, "kuso", f)
		if err != nil {
			t.Fatal(err)
		}
		res, err := r.Apply(ctx, plan, f, ApplyOpts{By: "sam"})
		if err != nil || len(res.Errors) > 0 {
			t.Fatalf("apply: %+v %v", res, err)
		}
		return plan
	}
	if plan := apply(); !slices.Equal(plan.ServicesToDelete, []string{"old"}) || !slices.Equal(plan.AddonsToDelete, []string{"db"}) {
		t.Fatalf("plan deletes services %v addons %v, want old and db", plan.ServicesToDelete, plan.AddonsToDelete)
	}
	items, err := d.ListTrash(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range items {
		got = append(got, it.Kind+"/"+it.Name+" by "+it.DeletedBy)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"addon/db by sam", "service/old by sam"}) {
		t.Errorf("bin = %v, want the pruned service and addon", got)
	}
	for gvr, name := range map[schema.GroupVersionResource]string{kube.GVRServices: "shop-old", kube.GVRAddons: "shop-db"} {
		if _, err := dyn.Resource(gvr).Namespace("kuso").Get(ctx, name, metav1.GetOptions{}); err != nil {
			t.Errorf("%s was deleted at once: %v", name, err)
		}
	}
	if plan := apply(); len(plan.ServicesToDelete)+len(plan.AddonsToDelete) != 0 {
		t.Errorf("a second apply deletes services %v addons %v again", plan.ServicesToDelete, plan.AddonsToDelete)
	}
	// Declaring what is in the bin is refused with the way out.
	f.Addons = []AddonSpec{{Name: "db", Kind: "postgres"}}
	plan, err := PlanFor(ctx, kc, "kuso", f)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Errors) != 1 || !strings.Contains(plan.Errors[0].Message, "kuso trash restore shop addon/db") {
		t.Errorf("plan errors = %+v, want the restore command for addon db", plan.Errors)
	}
}
