package kube

import (
	"reflect"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestFoldRolloutMounts_ReadsAnOlderRolloutByItsOriginalSecrets(t *testing.T) {
	t.Parallel()
	env := &KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-staging"}, Spec: KusoEnvironmentSpec{
		EnvFromSecrets: []string{"alpha-db-conn", "alpha-web-secrets", "alpha-shared"},
		EnvVars:        []KusoEnvVar{{Name: "A", Value: "1"}},
	}}
	older := &KusoEnvironment{ObjectMeta: env.ObjectMeta, Spec: env.Spec}
	older.Annotations = map[string]string{annUnsetMounts: `{"alpha-db-conn":{"copy":"` + copyName(env.Name, "alpha-db-conn", []string{"X"}) + `","anchor":"PGHOST"},"alpha-web-secrets":{"copy":"` + copyName(env.Name, "alpha-web-secrets", []string{"X"}) + `"}}`}
	var ran KusoEnvironmentSpec
	ran.EnvVars, ran.EnvFromSecrets = PodMounts(older)
	if slices.Contains(ran.EnvFromSecrets, "alpha-web-secrets") || len(ran.EnvVars) != 2 {
		t.Fatalf("the rollout ran %v with %v, want copies and an anchor", ran.EnvFromSecrets, ran.EnvVars)
	}
	FoldRolloutMounts(env, &ran)
	if !reflect.DeepEqual(ran.EnvFromSecrets, env.Spec.EnvFromSecrets) || !reflect.DeepEqual(ran.EnvVars, env.Spec.EnvVars) {
		t.Errorf("folded = %v %v, want %v %v", ran.EnvFromSecrets, ran.EnvVars, env.Spec.EnvFromSecrets, env.Spec.EnvVars)
	}
}
