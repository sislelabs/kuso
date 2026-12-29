package spec

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// seedFullService seeds a KusoService CR with a representative field
// set so the round-trip exercises the non-trivial mappings.
func seedFullService(project, service string) planSeed {
	name := project + "-" + service
	return typedPlanSeed(kube.GVRServices, "KusoService", name, &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec: kube.KusoServiceSpec{
			Project:       project,
			Runtime:       "dockerfile",
			Port:          8080,
			PrivateEgress: true,
			Repo:          &kube.KusoRepoRef{URL: "https://github.com/me/api", DefaultBranch: "main"},
			Domains:       []kube.KusoDomain{{Host: "api.shop.example.com", TLS: true}},
			Scale:         func() *kube.KusoScaleSpec { s := &kube.KusoScaleSpec{Max: 6, TargetCPU: 65}; s.SetMin(2); return s }(),
			Sleep:         &kube.KusoServiceSleep{Enabled: true, AfterMinutes: 20, NonProduction: "off"},
			Placement:     &kube.KusoPlacement{Labels: map[string]string{"region": "eu"}},
			Volumes:       []kube.KusoVolume{{Name: "data", MountPath: "/data", SizeGi: 5}},
			EnvVars: []kube.KusoEnvVar{
				{Name: "LOG_LEVEL", Value: "info"},
				{Name: "DATABASE_URL", ValueFrom: map[string]any{
					"secretKeyRef": map[string]any{
						"name": project + "-db-conn",
						"key":  "DATABASE_URL",
					},
				}},
			},
		},
	})
}

func seedFullAddon(project, addon string) planSeed {
	name := project + "-" + addon
	return typedPlanSeed(kube.GVRAddons, "KusoAddon", name, &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec: kube.KusoAddonSpec{
			Project: project,
			Kind:    "postgres",
			Version: "16",
			HA:      true,
			Pooler:  &kube.KusoAddonPooler{Enabled: true},
			Backup:  &kube.KusoBackup{Schedule: "0 3 * * *", RetentionDays: 7},
		},
	})
}

func seedFullCron(project, cron string) planSeed {
	name := project + "-" + cron
	return typedPlanSeed(kube.GVRCrons, "KusoCron", name, &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec: kube.KusoCronSpec{
			Project:  project,
			Kind:     "http",
			Schedule: "0 2 * * *",
			URL:      "https://x",
		},
	})
}

func seedProject(project string) planSeed {
	return typedPlanSeed(kube.GVRProjects, "KusoProject", project, &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: project, Namespace: "kuso"},
		Spec:       kube.KusoProjectSpec{BaseDomain: "shop.example.com"},
	})
}

func TestExport_OmitsNonAddonSecretRefs(t *testing.T) {
	t.Parallel()
	name := "shop-api"
	svc := typedPlanSeed(kube.GVRServices, "KusoService", name, &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec: kube.KusoServiceSpec{
			Project: "shop",
			Runtime: "dockerfile",
			EnvVars: []kube.KusoEnvVar{
				{Name: "API_KEY", ValueFrom: map[string]any{
					"secretKeyRef": map[string]any{"name": "manual-secret", "key": "API_KEY"},
				}},
				{Name: "PLAIN", Value: "ok"},
			},
		},
	})
	k, ns := fakeKube(t, seedProject("shop"), svc)
	f, err := Export(context.Background(), k, ns, "shop")
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(f.Services) != 1 {
		t.Fatalf("service missing: %+v", f.Services)
	}
	env := f.Services[0].Env
	if _, ok := env["API_KEY"]; ok {
		t.Fatalf("non-addon secret ref must be omitted, got %+v", env["API_KEY"])
	}
	if env["PLAIN"].Value != "ok" {
		t.Fatalf("plain env dropped: %+v", env)
	}
}

func TestExport_LeavesOutEnvScopedClones(t *testing.T) {
	t.Parallel()
	k, ns := fakeKube(t,
		seedProject("shop"),
		seedFullService("shop", "api"),
		seedEnvScoped(seedFullService("shop", "api-staging"), map[string]string{kube.LabelEnv: "staging"}),
		seedFullAddon("shop", "db"),
		seedEnvScoped(seedFullAddon("shop", "db-staging"), map[string]string{kube.LabelEnv: "staging"}),
		seedEnvScoped(seedFullAddon("shop", "db-pr-52"), map[string]string{
			kube.LabelEnv: "preview-pr-52", "kuso.sislelabs.com/preview-pr": "52",
		}),
	)
	f, err := Export(context.Background(), k, ns, "shop")
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(f.Services) != 1 || f.Services[0].Name != "api" {
		t.Fatalf("want only api exported, got %+v", f.Services)
	}
	if len(f.Addons) != 1 || f.Addons[0].Name != "db" {
		t.Fatalf("want only db exported, got %+v", f.Addons)
	}
}

func TestExport_LeavesOutServiceCrons(t *testing.T) {
	t.Parallel()
	k, ns := fakeKube(t, seedProject("shop"), seedFullCron("shop", "ping"), seedServiceCron("shop", "api", "nightly"))
	f, err := Export(context.Background(), k, ns, "shop")
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(f.Crons) != 1 || f.Crons[0].Name != "ping" {
		t.Fatalf("want only the project cron exported, got %+v", f.Crons)
	}
}

// A project with its own execution namespace keeps its KusoProject CR in
// the home namespace but every service/addon/cron CR in spec.namespace.
// Export listed all of them from the home namespace and returned just
// apiVersion/project/baseDomain (live: `kuso project export e2e`).
func TestExport_CustomNamespaceProject(t *testing.T) {
	t.Parallel()
	inNS := func(s planSeed) planSeed { s.obj.SetNamespace("kuso-e2e"); return s }
	proj := typedPlanSeed(kube.GVRProjects, "KusoProject", "e2e", &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e", Namespace: "kuso"},
		Spec:       kube.KusoProjectSpec{BaseDomain: "e2e.example.com", Namespace: "kuso-e2e"},
	})
	k, home := fakeKube(t,
		proj,
		inNS(seedFullService("e2e", "api")),
		inNS(seedFullAddon("e2e", "db")),
		inNS(seedFullCron("e2e", "nightly")),
	)
	f, err := Export(context.Background(), k, home, "e2e")
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if f.BaseDomain != "e2e.example.com" {
		t.Errorf("baseDomain = %q", f.BaseDomain)
	}
	if len(f.Services) != 1 || f.Services[0].Name != "api" {
		t.Errorf("services = %+v, want [api]", f.Services)
	}
	if len(f.Addons) != 1 || f.Addons[0].Name != "db" {
		t.Errorf("addons = %+v, want [db]", f.Addons)
	}
	if len(f.Crons) != 1 || f.Crons[0].Name != "nightly" {
		t.Errorf("crons = %+v, want [nightly]", f.Crons)
	}
}

func TestPlanFor_CustomNamespaceProjectIsNoOp(t *testing.T) {
	t.Parallel()
	inNS := func(s planSeed) planSeed { s.obj.SetNamespace("kuso-e2e"); return s }
	proj := typedPlanSeed(kube.GVRProjects, "KusoProject", "e2e", &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e", Namespace: "kuso"},
		Spec:       kube.KusoProjectSpec{Namespace: "kuso-e2e"},
	})
	k, home := fakeKube(t, proj, inNS(seedFullService("e2e", "api")), inNS(seedFullAddon("e2e", "db")))
	ctx := context.Background()
	f, err := Export(ctx, k, home, "e2e")
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	plan, err := PlanFor(ctx, k, ExecNamespace(ctx, k, home, "e2e"), f)
	if err != nil {
		t.Fatalf("PlanFor: %v", err)
	}
	if len(plan.ServicesToCreate)+len(plan.AddonsToCreate) != 0 {
		t.Errorf("re-applying an export would create existing resources: services %v addons %v",
			plan.ServicesToCreate, plan.AddonsToCreate)
	}
}
