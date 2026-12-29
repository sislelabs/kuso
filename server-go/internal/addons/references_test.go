package addons

import (
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func refTo(name, secret, key string) kube.KusoEnvVar {
	return kube.KusoEnvVar{Name: name, ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": secret, "key": key}}}
}

// Deleting an addon that ${{ psdb.KEY }} still reads removes its Secret, and
// the reference isn't optional: the next pod can't start.
func TestDelete_RefusesWhileReferenced(t *testing.T) {
	t.Parallel()
	labels := map[string]string{kube.LabelProject: "alpha"}
	svc := func(name string, ann map[string]string, vars ...kube.KusoEnvVar) seed {
		return typedSeed(kube.GVRServices, "KusoService", &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, Annotations: ann},
			Spec:       kube.KusoServiceSpec{Project: "alpha", EnvVars: vars},
		})
	}
	env := func(name, service string, vars ...kube.KusoEnvVar) seed {
		return typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
			Spec:       kube.KusoEnvironmentSpec{Project: "alpha", Service: service, EnvVars: vars},
		})
	}
	db := refTo("DB", "alpha-psdb-conn", "DATABASE_URL")
	s := fakeServiceWithSecrets(t, seedProj("alpha"),
		svc("alpha-api", nil, db),
		env("alpha-api-production", "alpha-api", db),
		env("alpha-api-staging", "alpha-api", db, refTo("DIRECT", "alpha-psdb-conn", "DIRECT_URL")),
		svc("alpha-web", nil, refTo("OTHER", "alpha-other-conn", "URL")),
		svc("alpha-old", map[string]string{kube.AnnInBin: "x"}, db),
		env("alpha-old-production", "alpha-old", db),
	)
	addExternalPSDB(t, s)
	err := s.Delete(t.Context(), "alpha", "psdb")
	if !errors.Is(err, ErrReferenced) || !strings.Contains(err.Error(), "used by service api (DB), environment api-staging (DIRECT).") {
		t.Fatalf("Delete err = %v, want ErrReferenced naming api and staging only", err)
	}
	if connKey(t, s, "DATABASE_URL") == "" {
		t.Fatal("a refused delete removed the credentials")
	}
	if err := s.DeleteWith(t.Context(), "alpha", "psdb", DeleteOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.Kube.Clientset.CoreV1().Secrets("kuso").List(t.Context(), metav1.ListOptions{}); len(left.Items) != 0 {
		t.Fatalf("left behind: %v", secretNames(left.Items))
	}
}

func secretNames(in []corev1.Secret) (out []string) {
	for i := range in {
		out = append(out, in[i].Name)
	}
	return out
}
