package projects

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// A project delete treats each addon's data the way an addon delete does:
// kept data is readied for a reattach, purged data includes the database on
// the shared server, and one that stayed there is reported.
func TestDeleteProject_AddonDataHooks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, purge := range []bool{false, true} {
		f := newDeleteNSFixture(t, "kuso", nil)
		var kept, dropped []string
		f.s.KeepAddonData = func(_ context.Context, ns, project string, a *kube.KusoAddon) {
			if !f.crExists(t, kube.GVRAddons, ns, a.Name) {
				t.Error("the addon was deleted first")
			}
			kept = append(kept, project+"/"+a.Name)
		}
		f.s.DropInstanceDatabase = func(_ context.Context, _, project string, a *kube.KusoAddon) error {
			dropped = append(dropped, project+"/"+a.Name)
			return errors.New("server is down")
		}
		f.s.PurgeRetainedDatabases = func(context.Context, string, string) error { return errors.New("and so is the other") }
		err := f.s.DeleteWithOptions(ctx, "e2e", DeleteProjectOptions{PurgeData: purge})
		if !purge {
			if err != nil || len(kept) != 1 || kept[0] != "e2e/e2e-db" || len(dropped) != 0 {
				t.Errorf("plain delete: %v kept=%v dropped=%v", err, kept, dropped)
			}
			continue
		}
		if len(kept) != 0 || len(dropped) != 1 || !errors.Is(err, ErrCleanupOrphans) ||
			!strings.Contains(err.Error(), "server is down") || !strings.Contains(err.Error(), "so is the other") {
			t.Errorf("purge: %v kept=%v dropped=%v", err, kept, dropped)
		}
		if !f.secretExists(t, "kuso", "e2e-db-conn") {
			t.Error("the Secret that leads to the database left behind is gone")
		}
	}
}

// D8: a failed env-group create leaves no volume or Secret of its clones.
func TestCreateEnvGroup_RollbackReclaimsCloneData(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
		typedSeed(kube.GVRAddons, "KusoAddon", "acme-db", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "acme-db", Namespace: "kuso", Labels: map[string]string{labelProject: "acme"}},
			Spec:       kube.KusoAddonSpec{Project: "acme", Kind: "postgres"},
		}),
	)
	lbl := map[string]string{"app.kubernetes.io/instance": "acme-db-staging"}
	cs := kubefake.NewSimpleClientset()
	s.Kube.Clientset = cs
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "kusoservices", func(k8stesting.Action) (bool, runtime.Object, error) {
		// The operator has rendered the clone by now.
		_, _ = cs.CoreV1().PersistentVolumeClaims("kuso").Create(context.Background(), &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-acme-db-staging-0", Labels: lbl}}, metav1.CreateOptions{})
		_, _ = cs.CoreV1().Secrets("kuso").Create(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "acme-db-staging-conn"}}, metav1.CreateOptions{})
		_, _ = cs.CoreV1().PersistentVolumeClaims("kuso").Create(context.Background(), &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-acme-db-0", Labels: map[string]string{"app.kubernetes.io/instance": "acme-db"}}}, metav1.CreateOptions{})
		return true, nil, errors.New("injected")
	})
	if _, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"}); err == nil {
		t.Fatal("want the injected failure")
	}
	pvcs, _ := cs.CoreV1().PersistentVolumeClaims("kuso").List(context.Background(), metav1.ListOptions{})
	if len(pvcs.Items) != 1 || pvcs.Items[0].Name != "data-acme-db-0" {
		t.Errorf("volumes left: %d", len(pvcs.Items))
	}
	if _, err := cs.CoreV1().Secrets("kuso").Get(context.Background(), "acme-db-staging-conn", metav1.GetOptions{}); err == nil {
		t.Error("conn Secret left")
	}
}
