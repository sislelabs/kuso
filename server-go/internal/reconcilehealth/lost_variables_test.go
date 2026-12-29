package reconcilehealth

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// r5 M2: a variables Secret kuso knows held values and that is gone is a
// critical health issue; one that never held any (a fresh service mounts its
// name before the first variable) is not.
func TestDetectLostVariableSecrets(t *testing.T) {
	t.Parallel()
	env := func(name string, from ...string) kube.KusoEnvironment {
		return kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "rel", kube.LabelService: "api"}},
			Spec:       kube.KusoEnvironmentSpec{EnvFromSecrets: from},
		}
	}
	hist := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: kube.ConfigHistorySecretName("rel", "api"), Namespace: "kuso",
		Annotations: map[string]string{kube.AnnLiveSecretKeys: `{"rel-api-secrets":["MIGRATE_ON_BOOT"]}`},
	}}
	envs := []kube.KusoEnvironment{env("rel-api-production", "rel-api-secrets"), env("rel-api-staging", "rel-api-secrets")}

	got := detectLostVariableSecrets(envs, []*corev1.Secret{hist})
	if len(got) != 1 || got[0].Kind != KindVariablesSecretMissing || got[0].Severity != SeverityCritical || !strings.Contains(got[0].Summary, "MIGRATE_ON_BOOT") {
		t.Fatalf("issues = %+v", got)
	}
	present := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "rel-api-secrets", Namespace: "kuso"}}
	if got := detectLostVariableSecrets(envs, []*corev1.Secret{hist, present}); len(got) != 0 {
		t.Errorf("present Secret reported: %+v", got)
	}
	if got := detectLostVariableSecrets(envs, nil); len(got) != 0 {
		t.Errorf("never-known Secret reported: %+v", got)
	}
}
