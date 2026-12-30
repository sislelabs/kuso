package projects

import (
	"context"
	"errors"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// An environment's list of its own Secrets is an annotation: a name on it
// that is another project's Secret must not be read as this environment's.
func TestCopiedSecrets_SkipsAnotherProjectsSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	secret := func(name, project string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: project}}}
	}
	env := seedEnvSpec("alpha", "web", "staging", "alpha-web-staging", kube.KusoEnvironmentSpec{Kind: "custom"})
	s := fakeServiceWithSecrets(t, []runtime.Object{secret("alpha-web-staging-own", "alpha"), secret("beta-api-secrets", "beta")},
		seedProject("alpha", kube.KusoProjectSpec{}), seedService("alpha", "web", kube.KusoServiceSpec{}), env)
	e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	e.Annotations = map[string]string{kube.AnnManagedSecrets: "alpha-web-staging-own,beta-api-secrets"}
	got, _, err := s.copiedSecrets(ctx, "kuso", "alpha", e)
	if err != nil || !slices.Equal(got, []string{"alpha-web-staging-own"}) {
		t.Errorf("copied secrets = %v, %v, want only alpha-web-staging-own", got, err)
	}
}

// A Secret that can't be read leaves the question open: answering "no
// copies" would show an environment-limited user production's values.
func TestProductionCopies_FailsWhenASecretCantBeRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	secret := func(name string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
			Data: map[string][]byte{"API_KEY": []byte("prod-value")}}
	}
	env := seedEnvSpec("alpha", "web", "staging", "alpha-web-staging", kube.KusoEnvironmentSpec{Kind: "custom"})
	s := fakeServiceWithSecrets(t, []runtime.Object{secret("alpha-web-staging-own"), secret("alpha-web-secrets")},
		seedProject("alpha", kube.KusoProjectSpec{}), seedService("alpha", "web", kube.KusoServiceSpec{}), env)
	e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	e.Annotations = map[string]string{kube.AnnManagedSecrets: "alpha-web-staging-own"}
	if _, keys, err := s.productionCopies(ctx, "kuso", "alpha", e); err != nil || !keys["API_KEY"] {
		t.Fatalf("copies = %v, %v, want API_KEY", keys, err)
	}
	cs, ok := s.Kube.Clientset.(*k8sfake.Clientset)
	if !ok {
		t.Fatal("test wants the fake clientset")
	}
	cs.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver timeout")
	})
	if _, keys, err := s.productionCopies(ctx, "kuso", "alpha", e); err == nil {
		t.Errorf("copies = %v with no error, want the failed read reported", keys)
	}
}
