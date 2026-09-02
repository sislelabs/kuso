package addons

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// gadgets-api-staging mounted its own clone (gadgets-db-staging-conn) AND the
// project-level external addon (gadgets-psdb-conn). Both publish DIRECT_URL;
// envFrom is last-source-wins; the list was alphabetical; "psdb" came last.
// The staging migration release hook ran against production's admin DSN.
//
// After a refresh the env's own clone must be ordered after every
// project-level conn so it wins.
func TestRefreshEnvSecrets_OwnCloneIsOrderedLast(t *testing.T) {
	t.Parallel()

	s := fakeService(t,
		seedProj("gadgets"),
		typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "gadgets-db", Namespace: "kuso",
				Labels: map[string]string{"kuso.sislelabs.com/project": "gadgets"}},
			Spec: kube.KusoAddonSpec{Project: "gadgets", Kind: "postgres"},
		}),
		typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "gadgets-psdb", Namespace: "kuso",
				Labels: map[string]string{"kuso.sislelabs.com/project": "gadgets"}},
			Spec: kube.KusoAddonSpec{Project: "gadgets", Kind: "postgres",
				External: &kube.KusoAddonExternal{SecretName: "gadgets-psdb-external"}},
		}),
		typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "gadgets-db-staging", Namespace: "kuso",
				Labels: map[string]string{"kuso.sislelabs.com/project": "gadgets", kube.LabelEnv: "staging"}},
			Spec: kube.KusoAddonSpec{Project: "gadgets", Kind: "postgres"},
		}),
		seedEnv("gadgets", "api", "staging", "gadgets-api-staging"),
	)
	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-api-staging")
	if err != nil {
		t.Fatal(err)
	}
	envCR.Spec.SubscribedAddons = []string{"db", "psdb"}
	if _, err := s.Kube.UpdateKusoEnvironment(context.Background(), "kuso", envCR); err != nil {
		t.Fatal(err)
	}

	if err := s.RefreshEnvSecrets(context.Background(), "gadgets"); err != nil {
		t.Fatalf("RefreshEnvSecrets: %v", err)
	}
	after, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-api-staging")
	if err != nil {
		t.Fatal(err)
	}
	got := after.Spec.EnvFromSecrets
	ci := slices.Index(got, "gadgets-db-staging-conn")
	pi := slices.Index(got, "gadgets-psdb-conn")
	if ci < 0 || pi < 0 {
		t.Fatalf("expected both the clone and the external conn to be mounted, got %v", got)
	}
	if ci < pi {
		t.Errorf("the env's own clone is listed BEFORE the project-level addon; last-source-wins hands "+
			"DIRECT_URL/POSTGRES_* to psdb, i.e. production.\nenvFromSecrets = %v", got)
	}
	if slices.Contains(got, "gadgets-db-conn") {
		t.Errorf("staging mounted the production source of its clone: %v", got)
	}
}
