package handlers

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/nodejoin"
	"kuso/server/internal/registryauth"
)

func TestJoinRegistry(t *testing.T) {
	t.Parallel()
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kuso-registry", Namespace: "kuso"}, Spec: corev1.ServiceSpec{ClusterIP: "10.43.9.9"}}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: registryauth.SecretName, Namespace: "kuso"}, Data: map[string][]byte{"username": []byte("kuso"), "password": []byte("abc123")}}
	k := &kube.Client{Clientset: kubefake.NewSimpleClientset(svc, sec)}
	got := joinRegistry(context.Background(), k, "", &registryauth.Store{Kube: k}, quietLogger())
	if want := (nodejoin.Registry{Host: builds.RegistryHost, IP: "10.43.9.9", Username: "kuso", Password: "abc123"}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	bare := &kube.Client{Clientset: kubefake.NewSimpleClientset()}
	if got := joinRegistry(context.Background(), bare, "", nil, quietLogger()); got != (nodejoin.Registry{}) {
		t.Errorf("no registry Service: got %+v", got)
	}
}
