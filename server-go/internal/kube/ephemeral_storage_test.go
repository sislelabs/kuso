package kube

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// An env CR from before the field must render the same pod template, or the
// operator upgrade rolls every app.
func TestEphemeralStorageLimit_NewEnvsOnly(t *testing.T) {
	t.Parallel()
	render := func(sets ...string) string {
		args := []string{"--show-only", "templates/deployment.yaml",
			"--set", "project=p", "--set", "service=p-web", "--set", "image.repository=r/p/web", "--set", "image.tag=1"}
		for _, s := range sets {
			args = append(args, "--set", s)
		}
		return renderChart(t, "kusoenvironment", "p-web-production", args...)
	}
	if out := render("resources.limits.memory=256Mi"); strings.Contains(out, "ephemeral-storage") {
		t.Fatalf("existing env got a limit:\n%s", out)
	}
	out := render("ephemeralStorageLimit=10Gi", "resources.limits.memory=256Mi")
	if !strings.Contains(out, "limits:\n              ephemeral-storage: 10Gi\n              memory: 256Mi") ||
		!strings.Contains(out, "requests:\n              ephemeral-storage: 100Mi") {
		t.Fatalf("new env lacks the limit or its small request:\n%s", out)
	}
	if out := render("ephemeralStorageLimit=10Gi", "resources.limits.ephemeral-storage=50Gi"); strings.Contains(out, "10Gi") || strings.Contains(out, "100Mi") {
		t.Fatalf("the user's own limit must win:\n%s", out)
	}
}

func TestCreateKusoEnvironment_StampsEphemeralStorageLimit(t *testing.T) {
	t.Parallel()
	c := fakeClient(t)
	got, err := c.CreateKusoEnvironment(context.Background(), "kuso", &KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "p-web-production", Namespace: "kuso"},
		Spec:       KusoEnvironmentSpec{Project: "p", Service: "p-web"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.EphemeralStorageLimit != DefaultEphemeralStorageLimit {
		t.Fatalf("limit = %q", got.Spec.EphemeralStorageLimit)
	}
}
