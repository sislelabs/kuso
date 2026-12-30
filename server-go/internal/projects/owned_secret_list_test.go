package projects

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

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
	got, _ := s.copiedSecrets(ctx, "kuso", "alpha", e)
	if !slices.Equal(got, []string{"alpha-web-staging-own"}) {
		t.Errorf("copied secrets = %v, want only alpha-web-staging-own", got)
	}
}
