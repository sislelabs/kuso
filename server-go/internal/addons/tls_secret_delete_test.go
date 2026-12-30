package addons

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"kuso/server/internal/kube"
)

func TestDelete_CloneRemovesTLSSecret(t *testing.T) {
	ctx := context.Background()
	s := fakeService(t, seedProj("alpha"), typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-db-pr-7", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: "preview-pr-7", "kuso.sislelabs.com/preview-pr": "7"},
		},
		Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", TLS: "require", AppRole: true},
	}))
	chart := map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": "alpha-db-pr-7"}
	admin := map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": "alpha-db-pr-7", "kuso.sislelabs.com/role": "db-admin"}
	keep := map[string]string{"helm.sh/resource-policy": "keep"}
	cs := kubefake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-pr-7-conn", Namespace: "kuso", Labels: chart, Annotations: keep}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-pr-7-admin", Namespace: "kuso", Labels: admin, Annotations: keep}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-pr-7-tls", Namespace: "kuso", Labels: chart, Annotations: keep}, Type: corev1.SecretTypeTLS},
	)
	s.Kube.Clientset = cs
	if err := s.Delete(ctx, "alpha", "db-pr-7"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	left, _ := cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
	for _, sec := range left.Items {
		t.Errorf("left behind after the clone was deleted: Secret %s", sec.Name)
	}
}

// The same after a purge of a project's own addon ("delete the data too").
func TestDelete_PurgeRemovesTLSSecret(t *testing.T) {
	ctx := context.Background()
	s := fakeService(t, seedProj("alpha"), typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
		Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", TLS: "require"},
	}))
	chart := map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": "alpha-db"}
	keep := map[string]string{"helm.sh/resource-policy": "keep"}
	cs := kubefake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-conn", Namespace: "kuso", Labels: chart, Annotations: keep}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-tls", Namespace: "kuso", Labels: chart, Annotations: keep}, Type: corev1.SecretTypeTLS},
	)
	s.Kube.Clientset = cs
	if err := s.DeleteWith(ctx, "alpha", "db", DeleteOptions{PurgeData: true, Force: true}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	left, _ := cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
	for _, sec := range left.Items {
		t.Errorf("left behind after the purge: Secret %s", sec.Name)
	}
}
