package projects

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// Every write addressed to one env says the env doesn't exist (or is going
// away) instead of failing as a server error or reporting success.
func TestEnvWritesRefuseAMissingOrDeletedEnv(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := metav1.NewTime(time.Now())
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		typedSeed(kube.GVREnvironments, "KusoEnvironment", "alpha-web-old", &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-old", Namespace: "kuso", DeletionTimestamp: &now, Finalizers: []string{"x"},
				Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "old"}},
			Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", EnvVars: []kube.KusoEnvVar{{Name: "A", Value: "1"}}},
		}),
	)
	for name, write := range map[string]func(env string) error{
		"set var": func(e string) error {
			_, err := s.SetEnvScopedVar(ctx, "alpha", "web", e, "A", SetEnvVarRequest{Value: "2"})
			return err
		},
		"unset var": func(e string) error { _, err := s.UnsetEnvScopedVar(ctx, "alpha", "web", e, "A"); return err },
		"add host": func(e string) error {
			_, err := s.AddEnvDomain(ctx, "alpha", "web", e, "a.example.com", "")
			return err
		},
		"remove host": func(e string) error { _, err := s.RemoveEnvDomain(ctx, "alpha", "web", e, "a.example.com"); return err },
		"set hosts": func(e string) error {
			_, err := s.SetEnvDomains(ctx, "alpha", "web", e, []string{"a.example.com"})
			return err
		},
		"maintenance": func(e string) error {
			_, err := s.SetEnvMaintenance(ctx, "alpha", "web", e, EnvMaintenance{})
			return err
		},
	} {
		if err := write("nope"); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s on a missing env: %v, want ErrNotFound", name, err)
		}
		if err := write("old"); !errors.Is(err, ErrConflict) {
			t.Errorf("%s on an env being deleted: %v, want ErrConflict", name, err)
		}
	}
}
