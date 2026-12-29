package kube

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// A copy written next to the deleted mark (by a replica that predates the
// mark) is not offered for a restore.
func TestLiveSecret_SkipsSecretKusoDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const name = "alpha-web-secrets"
	c := &Client{Clientset: fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", UID: "uid-1", Labels: map[string]string{LabelProject: "alpha"}},
		Data:       map[string][]byte{"API_KEY": []byte("k")},
	})}
	sec, err := c.Clientset.CoreV1().Secrets("kuso").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.KeepLiveSecret(ctx, "kuso", "alpha", "web", name, sec); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteManagedSecret(ctx, "kuso", "alpha", "web", name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	err = c.editConfigHistory(ctx, "kuso", "alpha", "web", func(raw map[string][]byte, _ *configMeta) (bool, error) {
		return true, putPacked(raw, liveSecretsKey, map[string]map[string][]byte{name: {"API_KEY": []byte("k")}})
	})
	if err != nil {
		t.Fatal(err)
	}
	hist, err := c.LoadConfigHistory(ctx, "kuso", "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hist.LiveSecret(name); ok {
		t.Fatal("a Secret kuso deleted is offered for a restore")
	}
}
