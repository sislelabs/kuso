package handlers

import (
	"context"
	"log/slog"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// An instance-shared tenant re-created after a rebuild: adopting hands it
// the older dumps of its own database and of no other, and an addon that
// carries its original's identity owns them without one.
func TestTenantOwnership_AdoptAndInherit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	backing := &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "kuso-instance-pg", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "kuso-instance"}},
		Spec:       kube.KusoAddonSpec{Project: "kuso-instance", Kind: "postgres"},
	}
	h := backupsHandlerWithAddons(t, backing)
	h.Logger = slog.New(slog.DiscardHandler)
	h.Kube.Clientset = fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "shop-db-conn", Namespace: "kuso"}, Data: map[string][]byte{"POSTGRES_DB": []byte("shop_db")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "blog-db-conn", Namespace: "kuso"}, Data: map[string][]byte{"POSTGRES_DB": []byte("blog_db")}})
	tenant := func(name, uid string) *kube.KusoAddon {
		cr := addonCR("x", name, uid, day5)
		cr.Spec.UseInstanceAddon = "pg"
		return &cr
	}
	locOf := func(cr *kube.KusoAddon) *instanceTenantBackupLoc {
		t.Helper()
		loc, err := h.instanceTenantBackups(ctx, "kuso", cr)
		if err != nil || loc == nil {
			t.Fatalf("%v %v", loc, err)
		}
		return loc
	}
	cli := newMemS3()
	shop, blog := tenant("shop-db", "s2"), tenant("blog-db", "b2")
	owns := func(cr *kube.KusoAddon) bool { return h.tenantOwnership(ctx, cli, "b", locOf(cr)).owns(day1) }
	if owns(shop) {
		t.Fatal("a dump older than the addon is owned without any proof")
	}
	if _, err := adoptBackupPrefix(ctx, cli, "b", locOf(shop).markerPrefix(), "shop", shop, day9); err != nil {
		t.Fatal(err)
	}
	if !owns(shop) || owns(blog) {
		t.Errorf("after adopt: shop owns %t, blog owns %t", owns(shop), owns(blog))
	}
	for key := range cli.objs {
		if !isOwnerMarkerKey(key) {
			t.Errorf("marker %s would be listed as a backup", key)
		}
	}
	if own := h.addonBackupOwnership(ctx, cli, "b", "kuso-instance/kuso-instance-pg/", backing); own.claimed {
		t.Error("a tenant's marker claimed the whole server's dumps")
	}

	blog.Annotations = map[string]string{kube.AnnotationBackupOwner: kube.BackupOwner{Since: day1}.Annotation()}
	if !owns(blog) {
		t.Error("an addon that replaced an earlier one lost its dumps")
	}
	if h.tenantOwnership(ctx, cli, "b", locOf(blog)).owns(day1.AddDate(0, 0, -1)) {
		t.Error("it owns dumps from before the original existed")
	}
}
