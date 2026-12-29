package addons

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func addonPVC(name, instance string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
		Name: name, Namespace: "kuso",
		Labels: map[string]string{
			"app.kubernetes.io/name":     "kusoaddon",
			"app.kubernetes.io/instance": instance,
		},
	}}
}

// A PR preview clone must never inherit an earlier PR's data, and refusing
// would leave the preview without a database. Its leftovers are stale by
// definition, so the create purges them and proceeds.
func TestAdd_PreviewClonePurgesLeftoverData(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	stale := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg-pr-7-conn", Namespace: "kuso"}}
	s.Kube.Clientset = kubefake.NewSimpleClientset(addonPVC("data-alpha-pg-pr-7-0", "alpha-pg-pr-7"), stale)

	_, err := s.Add(context.Background(), "alpha", CreateAddonRequest{
		Name: "pg-pr-7", Kind: "postgres",
		ExtraLabels: map[string]string{"kuso.sislelabs.com/preview-pr": "7"},
	})
	if err != nil {
		t.Fatalf("Add preview clone: %v", err)
	}
	cs := s.Kube.Clientset.CoreV1()
	if _, err := cs.PersistentVolumeClaims("kuso").Get(context.Background(), "data-alpha-pg-pr-7-0", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("stale preview PVC survived: err=%v", err)
	}
	if _, err := cs.Secrets("kuso").Get(context.Background(), "alpha-pg-pr-7-conn", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("stale preview conn secret survived: err=%v", err)
	}
}

// A PVC already being deleted (preview teardown racing a re-create) is on
// its way out and must not block.
func TestAdd_TerminatingPVCDoesNotBlock(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	p := addonPVC("data-alpha-pg-0", "alpha-pg")
	now := metav1.Now()
	p.DeletionTimestamp = &now
	p.Finalizers = []string{"kubernetes.io/pvc-protection"}
	s.Kube.Clientset = kubefake.NewSimpleClientset(p)

	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
}

func seedPlainAddon(project, short string) seed {
	return typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name: project + "-" + short, Namespace: "kuso",
			Labels: map[string]string{"kuso.sislelabs.com/project": project},
		},
		Spec: kube.KusoAddonSpec{Project: project, Kind: "postgres"},
	})
}

func connSecret(name string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}}
}

func TestDeleteWith_PurgeDataRemovesPVCAndConn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("alpha"), seedPlainAddon("alpha", "pg"))
	cs := kubefake.NewSimpleClientset(
		addonPVC("data-alpha-pg-0", "alpha-pg"),
		addonPVC("data-alpha-pg2-0", "alpha-pg2"),
		connSecret("alpha-pg-conn"),
	)
	s.Kube.Clientset = cs

	if err := s.DeleteWith(ctx, "alpha", "pg", DeleteOptions{PurgeData: true}); err != nil {
		t.Fatalf("DeleteWith: %v", err)
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims("kuso").Get(ctx, "data-alpha-pg-0", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("PVC should be purged, get err = %v", err)
	}
	if _, err := cs.CoreV1().Secrets("kuso").Get(ctx, "alpha-pg-conn", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("conn secret should be purged, get err = %v", err)
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims("kuso").Get(ctx, "data-alpha-pg2-0", metav1.GetOptions{}); err != nil {
		t.Errorf("another addon's PVC was touched: %v", err)
	}
	// And the name is reusable afterwards.
	if _, err := s.Add(ctx, "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres"}); err != nil {
		t.Errorf("re-Add after purge: %v", err)
	}
}

func TestUpdate_VersionErrorPointsAtNewName(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"), typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg", Namespace: "kuso",
			Labels: map[string]string{"kuso.sislelabs.com/project": "alpha"}},
		Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", Version: "16"},
	}))
	v := "17"
	_, err := s.Update(context.Background(), "alpha", "pg", UpdateAddonRequest{Version: &v})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), "addon upgrade <project> <addon> --to 17 --into <new-name>") {
		t.Errorf("message = %q", err.Error())
	}
}

// The retained-data check is the only thing between a re-add and a
// silent mount of stale data, so an apiserver error must refuse the add
// rather than read as "no PVCs".
func TestAdd_RefusesWhenRetainedPVCListFails(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	cs := kubefake.NewSimpleClientset()
	cs.PrependReactor("list", "persistentvolumeclaims", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewServiceUnavailable("apiserver blip")
	})
	s.Kube.Clientset = cs
	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres"}); err == nil {
		t.Fatal("Add succeeded although the retained-data check couldn't run")
	}
}
