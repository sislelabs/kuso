package projects

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func seedIsolationAddon(short, kind, envScope string, external bool) seed {
	labels := map[string]string{labelProject: "gadgets"}
	if envScope != "" {
		labels[labelEnv] = envScope
	}
	spec := kube.KusoAddonSpec{Project: "gadgets", Kind: kind}
	if external {
		spec.External = &kube.KusoAddonExternal{SecretName: short + "-src"}
	}
	return typedSeed(kube.GVRAddons, "KusoAddon", "gadgets-"+short, &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "gadgets-" + short, Namespace: "kuso", Labels: labels},
		Spec:       spec,
	})
}

// DATA-03/DATA-04: subscribing a service to an addon must not mount the
// PRODUCTION conn on its preview (no clone) or add a new postgres conn to an
// isolated staging env.
func TestSetSubscribedAddons_IsolatedEnvsDoNotGainProductionConns(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("gadgets", kube.KusoProjectSpec{}),
		seedService("gadgets", "api", kube.KusoServiceSpec{SubscribedAddons: []string{"db"}}),
		seedEnv("gadgets", "api", "preview-pr-52", "flow/x", "gadgets-api-pr-52"),
		seedEnv("gadgets", "api", "staging", "dev", "gadgets-api-staging"),
		seedIsolationAddon("db", "postgres", "", false),
		seedGroupAddon("gadgets", "db-pr-52", "postgres", "preview-pr-52", "db"),
		seedGroupAddon("gadgets", "db-staging", "postgres", "staging", "db"),
		seedIsolationAddon("psdb", "postgres", "", true),
		seedIsolationAddon("analytics", "postgres", "", false),
		seedIsolationAddon("storage", "s3", "", false),
	)
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"gadgets-analytics-conn", "gadgets-db-conn", "gadgets-psdb-conn", "gadgets-storage-conn"}, nil
	}
	s.ReferenceableConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"gadgets-analytics-conn", "gadgets-db-conn", "gadgets-psdb-conn", "gadgets-storage-conn",
			"gadgets-db-pr-52-conn", "gadgets-db-staging-conn"}, nil
	}
	if _, err := s.SetSubscribedAddons(context.Background(), "gadgets", "api", []string{"db", "psdb", "analytics", "storage"}, nil); err != nil {
		t.Fatalf("SetSubscribedAddons: %v", err)
	}
	get := func(name string) []string {
		env, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		return env.Spec.EnvFromSecrets
	}
	preview := get("gadgets-api-pr-52")
	for _, leak := range []string{"gadgets-db-conn", "gadgets-psdb-conn", "gadgets-analytics-conn"} {
		if slices.Contains(preview, leak) {
			t.Errorf("preview mounts production %s: %v", leak, preview)
		}
	}
	if !slices.Contains(preview, "gadgets-db-pr-52-conn") || !slices.Contains(preview, "gadgets-storage-readonly") || slices.Contains(preview, "gadgets-storage-conn") {
		t.Errorf("preview lost its clone or read-only s3 (BLOB-2): %v", preview)
	}
	staging := get("gadgets-api-staging")
	if slices.Contains(staging, "gadgets-analytics-conn") || slices.Contains(staging, "gadgets-db-conn") {
		t.Errorf("isolated staging gained a production postgres conn: %v", staging)
	}
	if !slices.Contains(staging, "gadgets-psdb-conn") {
		t.Errorf("external addons stay shared with named envs: %v", staging)
	}
}
