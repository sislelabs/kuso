package addons

import (
	"context"
	"errors"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func keptConn(project, fqn, kind string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: fqn + "-conn", Namespace: "kuso", Labels: map[string]string{
		"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": fqn,
		kube.LabelProject: project, "kuso.sislelabs.com/addon-kind": kind,
	}}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

func seedProjUID(name string, uid types.UID) seed {
	return typedSeed(kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", UID: uid}})
}

// Delete, then reattach: the addon comes back exactly as it was, over the
// same volume and Secrets.
func TestReattach_RestoresDeletedAddon(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	want := kube.KusoAddonSpec{
		Project: "alpha", Kind: "postgres", Version: "16", Size: "medium", StorageSize: "40Gi", Database: "orders", TLS: "require",
		PodHardening: true, Backup: &kube.KusoBackup{Schedule: "0 3 * * *", RetentionDays: 30, PITR: &kube.KusoBackupPITR{Enabled: true}},
		Placement: &kube.KusoPlacement{Nodes: []string{"n1"}},
	}
	had := want
	had.PublicTCP = &kube.KusoAddonPublicTCP{Enabled: true, Port: 30001}
	had.ImagePin = &kube.KusoAddonImagePin{Image: "postgres:16"}
	s := fakeService(t, seedProjUID("alpha", "u1"), typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}}, Spec: had,
	}), seedEnv("alpha", "web", "production", "alpha-web-production"))
	s.Kube.Clientset = kubefake.NewSimpleClientset(addonPVC("data-alpha-pg-0", "alpha-pg"), keptConn("alpha", "alpha-pg", "postgres", map[string]string{"POSTGRES_PASSWORD": "pw"}))

	if l, err := s.ListRetained(ctx, "alpha"); err != nil || len(l) != 0 {
		t.Fatalf("a live addon is listed as deleted: %+v %v", l, err)
	}
	if err := s.Delete(ctx, "alpha", "pg"); err != nil {
		t.Fatal(err)
	}
	l, err := s.ListRetained(ctx, "alpha")
	if err != nil || len(l) != 1 || l[0].Name != "pg" || l[0].Version != "16" || l[0].NeedsAdmin || l[0].NeedsVersion || l[0].DeletedAt == "" {
		t.Fatalf("retained = %+v %v", l, err)
	}
	if _, err := s.Reattach(ctx, "alpha", "pg", ReattachRequest{Version: "18"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("another version over the old data: %v", err)
	}
	if _, err := s.Reattach(ctx, "alpha", "pg", ReattachRequest{Kind: "mysql"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("another kind over the old data: %v", err)
	}
	a, err := s.Reattach(ctx, "alpha", "pg", ReattachRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.Spec, want) {
		t.Errorf("spec = %+v\nwant %+v", a.Spec, want)
	}
	if l, _ := s.ListRetained(ctx, "alpha"); len(l) != 0 {
		t.Errorf("still listed: %+v", l)
	}
	env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if len(env.Spec.EnvFromSecrets) == 0 {
		t.Errorf("not mounted like a new addon: %v", env.Spec.EnvFromSecrets)
	}
	sec, _ := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, "alpha-pg-conn", metav1.GetOptions{})
	if sec.Annotations[retainedSpecAnnotation] != "" || string(sec.Data["POSTGRES_PASSWORD"]) != "pw" {
		t.Errorf("conn secret = %+v", sec)
	}
}

// Deleted before the settings were recorded, or with another project's
// record: an instance admin only, and the version must be given.
func TestReattach_Unproven(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pvc := addonPVC("data-alpha-pg-0", "alpha-pg")
	pvc.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("20Gi")}
	foreign := keptConn("alpha", "alpha-old", "redis", nil)
	foreign.Annotations = map[string]string{retainedSpecAnnotation: `{"spec":{"kind":"redis","version":"7","project":"alpha"},"projectUID":"somebody-else"}`}
	s := fakeService(t, seedProjUID("alpha", "u1"))
	s.Kube.Clientset = kubefake.NewSimpleClientset(pvc, addonPVC("data-alpha-old-0", "alpha-old"), addonPVC("data-alpha-nosec-0", "alpha-nosec"), foreign,
		keptConn("alpha", "alpha-pg", "postgres", map[string]string{"POSTGRES_DB": "orders", "DATABASE_URL": "postgres://x?sslmode=require"}),
		connSecret("alpha-pg-admin"),
		addonPVC("data-alpha-b-pg-0", "alpha-b-pg"), keptConn("alpha-b", "alpha-b-pg", "postgres", nil))

	for _, n := range []string{"pg", "old"} {
		if _, err := s.Reattach(ctx, "alpha", n, ReattachRequest{Version: "7"}); !errors.Is(err, ErrNeedsAdmin) {
			t.Errorf("%s as a project admin: %v", n, err)
		}
	}
	if _, err := s.Reattach(ctx, "alpha", "b-pg", ReattachRequest{Admin: true, Version: "16"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another project's data: %v", err)
	}
	if _, err := s.Reattach(ctx, "alpha", "gone", ReattachRequest{Admin: true}); !errors.Is(err, ErrNotFound) {
		t.Errorf("nothing kept: %v", err)
	}
	if _, err := s.Reattach(ctx, "alpha", "nosec", ReattachRequest{Admin: true, Kind: "postgres", Version: "16"}); !errors.Is(err, ErrConflict) {
		t.Errorf("data without its Secret: %v", err)
	}
	if _, err := s.Reattach(ctx, "alpha", "pg", ReattachRequest{Admin: true}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no version: %v", err)
	}
	a, err := s.Reattach(ctx, "alpha", "pg", ReattachRequest{Admin: true, Version: "16"})
	if err != nil {
		t.Fatal(err)
	}
	if sp := a.Spec; sp.Version != "16" || sp.StorageSize != "20Gi" || sp.Database != "orders" || sp.TLS != "require" || !sp.AppRole || sp.Kind != "postgres" {
		t.Errorf("spec = %+v", sp)
	}
	if a, err = s.Reattach(ctx, "alpha", "old", ReattachRequest{Admin: true}); err != nil || a.Spec.Version != "7" {
		t.Errorf("recorded by a same-name predecessor: %+v %v", a, err)
	}
}
