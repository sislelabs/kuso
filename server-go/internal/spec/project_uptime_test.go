package spec

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// A project re-created from `kuso export` must keep its uptime opt-out.
func TestProjectUptime_ExportAndApply(t *testing.T) {
	t.Parallel()
	k, ns := fakeKube(t, typedPlanSeed(kube.GVRProjects, "KusoProject", "shop", &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "kuso"},
		Spec:       kube.KusoProjectSpec{Uptime: &kube.KusoProjectUptime{Disabled: true}},
	}))
	f, err := Export(context.Background(), k, ns, "shop")
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if f.Uptime == nil || !f.Uptime.Disabled {
		t.Fatalf("export dropped project uptime: %+v", f.Uptime)
	}

	fp := &fakeProjects{}
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}}
	if _, err := r.Apply(context.Background(), &Plan{}, f, ApplyOpts{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fp.projectUpdates) != 1 || fp.projectUpdates[0].Uptime == nil || !*fp.projectUpdates[0].Uptime.Disabled {
		t.Fatalf("project updates = %+v", fp.projectUpdates)
	}

	// No block: leave the live setting alone.
	fp = &fakeProjects{}
	r.Projects = fp
	if _, err := r.Apply(context.Background(), &Plan{}, &File{Project: "shop"}, ApplyOpts{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fp.projectUpdates) != 0 {
		t.Fatalf("absent uptime block wrote the project: %+v", fp.projectUpdates)
	}
}

// The preview gates round-trip through export and apply.
func TestProjectPreviews_ExportAndApply(t *testing.T) {
	t.Parallel()
	k, ns := fakeKube(t, typedPlanSeed(kube.GVRProjects, "KusoProject", "shop", &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "kuso"},
		Spec:       kube.KusoProjectSpec{Previews: &kube.KusoPreviewsSpec{Enabled: true, SkipDrafts: true, RequireLabel: "preview"}},
	}))
	f, err := Export(context.Background(), k, ns, "shop")
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if f.Previews == nil || !f.Previews.SkipDrafts || f.Previews.RequireLabel != "preview" {
		t.Fatalf("export dropped preview gates: %+v", f.Previews)
	}
	parsed, err := Parse([]byte("project: shop\npreviews:\n  skipDrafts: true\n  requireLabel: preview\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	fp := &fakeProjects{}
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}}
	if _, err := r.Apply(context.Background(), &Plan{}, parsed, ApplyOpts{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(fp.projectUpdates) != 1 || fp.projectUpdates[0].Previews == nil ||
		!*fp.projectUpdates[0].Previews.SkipDrafts || *fp.projectUpdates[0].Previews.RequireLabel != "preview" ||
		fp.projectUpdates[0].Previews.Enabled != nil {
		t.Fatalf("project updates = %+v", fp.projectUpdates)
	}
	if fp.projectUpdates[0].Previews.BranchEnvs != nil || fp.projectUpdates[0].Previews.ReclaimAfterDays != nil {
		t.Fatalf("a block without branchEnvs/reclaimAfterDays must leave them alone: %+v", fp.projectUpdates[0].Previews)
	}
}

func TestProjectBranchEnvs_ExportAndApply(t *testing.T) {
	t.Parallel()
	off := 0
	k, ns := fakeKube(t, typedPlanSeed(kube.GVRProjects, "KusoProject", "shop", &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "kuso"},
		Spec: kube.KusoProjectSpec{Previews: &kube.KusoPreviewsSpec{
			BranchEnvs:       &kube.KusoBranchEnvsSpec{Pattern: "agent/*", TTL: "48h"},
			ReclaimAfterDays: &off,
		}},
	}))
	f, err := Export(context.Background(), k, ns, "shop")
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if f.Previews == nil || f.Previews.BranchEnvs == nil || f.Previews.BranchEnvs.Pattern != "agent/*" ||
		f.Previews.BranchEnvs.TTL != "48h" || f.Previews.ReclaimAfterDays == nil || *f.Previews.ReclaimAfterDays != 0 {
		t.Fatalf("export dropped branch envs / reclaim: %+v", f.Previews)
	}
	parsed, err := Parse([]byte("project: shop\npreviews:\n  branchEnvs:\n    pattern: agent/*\n    ttl: 48h\n  reclaimAfterDays: 0\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	fp := &fakeProjects{}
	r := &Reconciler{Projects: fp, Addons: &fakeAddons{}, Crons: &fakeCrons{}}
	if _, err := r.Apply(context.Background(), &Plan{}, parsed, ApplyOpts{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	pv := fp.projectUpdates[0].Previews
	if pv.BranchEnvs == nil || pv.BranchEnvs.Pattern != "agent/*" || pv.BranchEnvs.TTL != "48h" ||
		pv.ReclaimAfterDays == nil || *pv.ReclaimAfterDays != 0 {
		t.Fatalf("apply sent %+v", pv)
	}
}
