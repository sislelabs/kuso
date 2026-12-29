package secrets

import (
	"context"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// R1, writing: a value set for a staging env that lists its own Secrets goes
// to the last of them, and never into the Secret production reads.
func TestMigratedEnvSecretWrites(t *testing.T) {
	ctx := context.Background()
	own := []string{"alpha-web-staging-secrets", "alpha-web-staging-staging-secrets"}
	stg := seedEnvKindLabel("alpha-web-staging-production", "alpha", "web", "custom", "staging")
	stg.env.Annotations = map[string]string{kube.AnnManagedSecrets: own[0] + "," + own[1]}
	stg.env.Spec.EnvFromSecrets = own
	prod := seedEnvKindLabel("alpha-web-production", "alpha", "web", "production", "production")
	prod.env.Spec.EnvFromSecrets = []string{"alpha-web-secrets"}
	s := fakeService(t, prod, stg)
	for name, data := range map[string]map[string][]byte{
		"alpha-web-secrets": {"KEY": []byte("live")},
		own[0]:              {"KEY": []byte("copied")},
	} {
		if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}}, Data: data,
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	value := func(name string) string {
		sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return ""
		}
		return string(sec.Data["KEY"])
	}

	if err := s.SetKey(ctx, "alpha", "web", "staging", "KEY", "mine"); err != nil {
		t.Fatal(err)
	}
	if value(own[1]) != "mine" || value("alpha-web-secrets") != "live" || value("alpha-web-staging-secrets") != "copied" {
		t.Fatalf("after set: last=%q production=%q copy=%q", value(own[1]), value("alpha-web-secrets"), value(own[0]))
	}
	if keys, err := s.ListKeys(ctx, "alpha", "web", "staging"); err != nil || !slices.Equal(keys, []string{"KEY"}) {
		t.Errorf("keys = %v, %v", keys, err)
	}
	if err := s.UnsetKey(ctx, "alpha", "web", "staging", "KEY"); err != nil {
		t.Fatal(err)
	}
	if value(own[0]) != "" || value(own[1]) != "" || value("alpha-web-secrets") != "live" {
		t.Errorf("after unset: copy=%q last=%q production=%q", value(own[0]), value(own[1]), value("alpha-web-secrets"))
	}
	e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging-production")
	if err != nil || !slices.Equal(e.Spec.EnvFromSecrets, own) {
		t.Errorf("staging mounts %v, %v; want %v", e.Spec.EnvFromSecrets, err, own)
	}
}

// The list is only as good as who wrote it: a name on it that is another
// project's Secret is neither read nor changed.
func TestListedSecretOfAnotherProject(t *testing.T) {
	ctx := context.Background()
	const foreign, own = "beta-web-secrets", "alpha-web-staging-secrets"
	stg := seedEnvKindLabel("alpha-web-staging", "alpha", "web", "custom", "staging")
	stg.env.Annotations = map[string]string{kube.AnnManagedSecrets: foreign + "," + own}
	stg.env.Spec.EnvFromSecrets = []string{own}
	s := fakeService(t, stg)
	for name, project := range map[string]string{foreign: "beta", own: "alpha"} {
		if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: project}},
			Data:       map[string][]byte{"KEY": []byte(project), "OF_" + project: nil},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := s.ListKeys(ctx, "alpha", "web", "staging")
	if err != nil || slices.Contains(keys, "OF_beta") || !slices.Contains(keys, "OF_alpha") {
		t.Errorf("keys = %v, %v", keys, err)
	}
	if err := s.UnsetKey(ctx, "alpha", "web", "staging", "KEY"); err != nil {
		t.Fatal(err)
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, foreign, metav1.GetOptions{})
	if err != nil || string(sec.Data["KEY"]) != "beta" {
		t.Errorf("the other project's Secret holds %v, %v", sec, err)
	}
}
