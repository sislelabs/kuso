package spec

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// fakeKube builds a *kube.Client backed by dynamic/fake, mirroring the
// setup in internal/projects/projects_test.go. Crons are registered so
// PlanFor's KusoCron listing works.
func fakeKube(t *testing.T, seeds ...planSeed) (*kube.Client, string) {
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
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds)
	for _, s := range seeds {
		if err := dyn.Tracker().Create(s.gvr, s.obj, s.obj.GetNamespace()); err != nil {
			t.Fatalf("seed %s: %v", s.obj.GetName(), err)
		}
	}
	return &kube.Client{Dynamic: dyn}, "kuso"
}

type planSeed struct {
	gvr schema.GroupVersionResource
	obj *unstructured.Unstructured
}

func typedPlanSeed(gvr schema.GroupVersionResource, kind, name string, obj any) planSeed {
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
	return planSeed{gvr: gvr, obj: u}
}

func seedPlanService(project, service string) planSeed {
	name := project + "-" + service
	return typedPlanSeed(kube.GVRServices, "KusoService", name, &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec:       kube.KusoServiceSpec{Project: project},
	})
}

func seedPlanAddon(project, addon string) planSeed {
	name := project + "-" + addon
	return typedPlanSeed(kube.GVRAddons, "KusoAddon", name, &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec:       kube.KusoAddonSpec{Project: project},
	})
}

func seedPlanCron(project, cron string) planSeed {
	name := project + "-" + cron
	return typedPlanSeed(kube.GVRCrons, "KusoCron", name, &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec:       kube.KusoCronSpec{Project: project, Schedule: "0 0 * * *"},
	})
}

func TestPlanFor_DiffsCronsAndRoutesDeletesByPrune(t *testing.T) {
	t.Parallel()
	k, ns := fakeKube(t,
		seedPlanService("shop", "old"),
		seedPlanAddon("shop", "staledb"),
		seedPlanCron("shop", "stale-cron"),
	)
	f := &File{
		Project:  "shop",
		Prune:    false,
		Services: []ServiceSpec{{Name: "api", Runtime: "dockerfile", Port: 8080}},
		Crons:    []CronSpec{{Name: "nightly", Kind: "http", Schedule: "0 2 * * *", URL: "https://x"}},
	}
	plan, err := PlanFor(context.Background(), k, ns, f)
	if err != nil {
		t.Fatalf("PlanFor: %v", err)
	}
	if len(plan.ServicesToCreate) != 1 || plan.ServicesToCreate[0] != "api" {
		t.Fatalf("want service api created, got %+v", plan.ServicesToCreate)
	}
	if len(plan.CronsToCreate) != 1 || plan.CronsToCreate[0] != "nightly" {
		t.Fatalf("want cron nightly created, got %+v", plan.CronsToCreate)
	}
	// prune is false → stale resources go to WouldDelete, not *ToDelete.
	if len(plan.ServicesToDelete) != 0 || len(plan.AddonsToDelete) != 0 || len(plan.CronsToDelete) != 0 {
		t.Fatalf("prune=false must leave *ToDelete empty: %+v", plan)
	}
	if len(plan.WouldDelete) == 0 {
		t.Fatalf("prune=false must populate WouldDelete: %+v", plan)
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, k := range []string{"addonsToUpdate", "servicesToDelete", "cronsToUpdate"} {
		if !strings.Contains(string(raw), `"`+k+`":[]`) {
			t.Fatalf("%s must encode as [], got %s", k, raw)
		}
	}
}

func TestPlanFor_PruneTrueExecutesDeletes(t *testing.T) {
	t.Parallel()
	k, ns := fakeKube(t,
		seedPlanService("shop", "old"),
		seedPlanAddon("shop", "staledb"),
		seedPlanCron("shop", "stale-cron"),
	)
	f := &File{Project: "shop", Prune: true,
		Services: []ServiceSpec{{Name: "api", Runtime: "dockerfile", Port: 8080}}}
	plan, err := PlanFor(context.Background(), k, ns, f)
	if err != nil {
		t.Fatalf("PlanFor: %v", err)
	}
	if len(plan.ServicesToDelete) == 0 {
		t.Fatalf("prune=true must populate ServicesToDelete: %+v", plan)
	}
	if len(plan.WouldDelete) != 0 {
		t.Fatalf("prune=true must leave WouldDelete empty: %+v", plan)
	}
}

func seedEnvScoped(p planSeed, labels map[string]string) planSeed {
	p.obj.SetLabels(labels)
	return p
}

func TestPlanFor_PruneSkipsEnvScopedClones(t *testing.T) {
	t.Parallel()
	k, ns := fakeKube(t,
		seedPlanService("shop", "api"),
		seedEnvScoped(seedPlanService("shop", "api-staging"), map[string]string{kube.LabelEnv: "staging"}),
		seedEnvScoped(seedPlanAddon("shop", "db"), map[string]string{kube.LabelEnv: "production"}),
		seedEnvScoped(seedPlanAddon("shop", "db-staging"), map[string]string{kube.LabelEnv: "staging"}),
		seedEnvScoped(seedPlanAddon("shop", "db-pr-52"), map[string]string{
			kube.LabelEnv: "preview-pr-52", "kuso.sislelabs.com/preview-pr": "52",
		}),
		seedPlanAddon("shop", "staledb"),
	)
	f := &File{Project: "shop", Prune: true,
		Services: []ServiceSpec{{Name: "api", Runtime: "dockerfile", Port: 8080}},
		Addons:   []AddonSpec{{Name: "db", Kind: "postgres"}},
	}
	plan, err := PlanFor(context.Background(), k, ns, f)
	if err != nil {
		t.Fatalf("PlanFor: %v", err)
	}
	if len(plan.ServicesToDelete) != 0 {
		t.Fatalf("env-group service copy must not be pruned: %+v", plan.ServicesToDelete)
	}
	if len(plan.AddonsToDelete) != 1 || plan.AddonsToDelete[0] != "staledb" {
		t.Fatalf("want only staledb pruned, got %+v", plan.AddonsToDelete)
	}
	// The seeded CR has no kind, so db shows as (not-applied) drift
	// rather than unchanged — either way it's matched, not created.
	if len(plan.AddonsToCreate) != 0 || (changeFor(plan, "addon:db") == nil && !reflect.DeepEqual(plan.AddonsUnchanged, []string{"db"})) {
		t.Fatalf("env=production addon is the project's own: unchanged %+v create %+v changes %+v", plan.AddonsUnchanged, plan.AddonsToCreate, plan.Changes)
	}
}

func seedServiceCron(project, service, cron string) planSeed {
	name := project + "-" + service + "-" + cron
	return typedPlanSeed(kube.GVRCrons, "KusoCron", name, &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec: kube.KusoCronSpec{Project: project, Service: project + "-" + service,
			Schedule: "0 0 * * *", Command: []string{"true"}},
	})
}

func TestPlanFor_PruneSkipsServiceCrons(t *testing.T) {
	t.Parallel()
	stale := seedPlanCron("shop", "stale-cron")
	stale.obj.Object["spec"].(map[string]any)["kind"] = "http"
	k, ns := fakeKube(t, seedServiceCron("shop", "api", "nightly"), stale)
	f := &File{Project: "shop", Prune: true}
	plan, err := PlanFor(context.Background(), k, ns, f)
	if err != nil {
		t.Fatalf("PlanFor: %v", err)
	}
	if len(plan.CronsToDelete) != 1 || plan.CronsToDelete[0] != "stale-cron" {
		t.Fatalf("want only the project cron pruned, got %+v", plan.CronsToDelete)
	}
}

// AG-M1: a plan names refs that can't work, and apply refuses what they
// would break; refs to addons the file itself declares are fine.
func TestPlanAndApply_BadRefs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k, ns := fakeKube(t, seedPlanAddon("alpha", "db"), seedPlanService("alpha", "old"))
	k.Clientset = kubefake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-conn", Namespace: ns}, Data: map[string][]byte{"DATABASE_URL": nil}})
	f := &File{Project: "alpha",
		Addons: []AddonSpec{{Name: "db", Kind: "postgres"}, {Name: "cache", Kind: "redis"}},
		Services: []ServiceSpec{
			{Name: "old", Env: map[string]EnvValue{"A": {Value: "${{ db.URL }}"}}},
			{Name: "new", Env: map[string]EnvValue{"B": {Value: "${{ nope.X }}"}}},
			{Name: "fine", Env: map[string]EnvValue{"C": {Value: "${{ cache.REDIS_URL }}"}, "D": {Value: "${{ new.URL }}"}, "E": {Value: "${{ db.DATABASE_URL }}"}}},
		}}
	plan, err := PlanFor(ctx, k, ns, f)
	if err != nil {
		t.Fatal(err)
	}
	warns := strings.Join(plan.Warnings, "\n")
	for _, want := range []string{`service:old: env var "A"`, "it offers DATABASE_URL", `service:new: env var "B"`} {
		if !strings.Contains(warns, want) {
			t.Errorf("warnings %q lack %q", warns, want)
		}
	}
	if strings.Contains(warns, "service:fine") {
		t.Errorf("good refs warned about: %s", warns)
	}
	fp := &fakeProjects{}
	res, err := (&Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}}).Apply(ctx, plan, f, ApplyOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 2 {
		t.Errorf("step errors = %+v, want old's env and new's create", res.Errors)
	}
	if len(fp.created) != 1 || fp.created[0].req.Name != "fine" {
		t.Errorf("created = %+v, want only fine", fp.created)
	}
	for _, e := range fp.envSet {
		if e.service != "fine" {
			t.Errorf("env written on %s despite its bad ref", e.service)
		}
	}
}

// A broken ref the service already stores is reported but doesn't block
// the rest of the file.
func TestPlan_StoredBrokenRefOnlyWarns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k, ns := fakeKube(t, typedPlanSeed(kube.GVRServices, "KusoService", "alpha-old", &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-old"},
		Spec: kube.KusoServiceSpec{Project: "alpha", EnvVars: []kube.KusoEnvVar{{Name: "A", ValueFrom: map[string]any{
			"secretKeyRef": map[string]any{"name": "alpha-gone-conn", "key": "URL"}}}}},
	}))
	plan, err := PlanFor(ctx, k, ns, &File{Project: "alpha", Services: []ServiceSpec{
		{Name: "old", Env: map[string]EnvValue{"A": {Value: "${{ gone.URL }}"}, "B": {Value: "x"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Warnings) != 1 || len(plan.badRefs) != 0 {
		t.Errorf("warnings %v, blocked %v", plan.Warnings, plan.badRefs)
	}
}

// AG-M9: re-applying a file whose addon was pruned could not bring the
// kept data back.
func TestApply_AdoptsKeptAddonData(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	k, ns := fakeKube(t)
	f := &File{Project: "alpha", Addons: []AddonSpec{{Name: "db", Kind: "postgres", Size: "large", StorageSize: "20Gi"}, {Name: "new", Kind: "redis"}}}
	for _, adopt := range []bool{false, true} {
		plan, err := PlanFor(ctx, k, ns, f)
		if err != nil {
			t.Fatal(err)
		}
		fa := &fakeAddons{kept: []addons.RetainedAddon{{Name: "db", Kind: "postgres", Version: "16"}, {Name: "other", Kind: "redis"}}, back: kube.KusoAddonSpec{Kind: "postgres", Size: "small", StorageSize: "10Gi"}}
		r := &Reconciler{Projects: &fakeProjects{}, Addons: fa, Crons: &fakeCrons{}}
		if err := r.MarkRetained(ctx, plan, "alpha"); err != nil {
			t.Fatal(err)
		}
		if len(plan.AddonsRetained) != 1 || plan.AddonsRetained[0].Name != "db" || !strings.Contains(strings.Join(plan.Warnings, ""), "--adopt-data") {
			t.Fatalf("plan = %+v %v", plan.AddonsRetained, plan.Warnings)
		}
		if _, err := r.Apply(ctx, plan, f, ApplyOpts{AdoptData: adopt}); err != nil {
			t.Fatal(err)
		}
		if adopt != (len(fa.adopted) == 1) || adopt == strings.Contains(strings.Join(fa.added, ","), "db") {
			t.Errorf("adopt=%v: adopted %v, added %v", adopt, fa.adopted, fa.added)
		}
		if !adopt {
			continue
		}
		// The file's settings land in the same apply; what can't change is named.
		if len(fa.updated) != 1 || fa.updated[0].req.StorageSize == nil || *fa.updated[0].req.StorageSize != "20Gi" {
			t.Errorf("updated after the reattach = %+v, want storageSize 20Gi", fa.updated)
		}
		if i := slices.IndexFunc(plan.Changes, func(c ResourceChange) bool { return c.Resource == "addon:db" && c.NotApplied }); i < 0 {
			t.Errorf("size small -> large is not reported: %+v", plan.Changes)
		}
	}
}
