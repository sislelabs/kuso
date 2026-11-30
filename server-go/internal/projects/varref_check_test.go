package projects

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

func refFixture(t *testing.T, env ...kube.KusoEnvVar) *Service {
	t.Helper()
	conn := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-conn", Namespace: "kuso"},
		Data: map[string][]byte{"DATABASE_URL": []byte("x"), "POSTGRES_DB": []byte("x")}}
	s := fakeServiceWithSecrets(t, []runtime.Object{conn},
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080, EnvVars: env}),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedAddon("alpha", "db", "postgres"),
		seedAddon("alpha", "fresh", "redis"),
	)
	// "fresh" was added a moment ago: the informer doesn't list it yet.
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"alpha-db-conn"}, nil }
	return s
}

var badRefs = map[string]string{
	"${{ db.URL }}":                   "addon \"db\" has no key URL; it offers DATABASE_URL, POSTGRES_DB",
	"${{ nope.DATABASE_URL }}":        "addons: db; services: api, web",
	"x-${{ db.DATABASE_URL }}":        "must be the entire value",
	"${{ api.DATABASE_URL }}":         "service \"api\" has no key DATABASE_URL",
	"${{ db.DATABASE_URL }}/${{ a }}": "must be the entire value",
}

// AG-M1: bad refs were stored and broke the next rollout (or ended up as a
// literal in the pod).
func TestSetEnv_RefusesRefsThatCannotWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for value, want := range badRefs {
		for path, set := range map[string]func(*Service) error{
			"env set": func(s *Service) error { _, err := s.SetEnvValue(ctx, "alpha", "web", "BAD", value); return err },
			"put value": func(s *Service) error {
				_, err := s.SetEnvVar(ctx, "alpha", "web", "BAD", SetEnvVarRequest{Value: value})
				return err
			},
			"bulk": func(s *Service) error {
				return s.SetEnvWithOpts(ctx, "alpha", "web", []EnvVar{{Name: "BAD", Value: value}}, SetEnvOpts{AllowPending: true, CheckRefs: true})
			},
			"one env": func(s *Service) error {
				_, err := s.SetEnvScopedVar(ctx, "alpha", "web", "production", "BAD", SetEnvVarRequest{Value: value})
				return err
			},
		} {
			err := set(refFixture(t))
			if err == nil || !(errors.Is(err, ErrUnknownVarRef) || errors.Is(err, ErrCompositeVarRef)) {
				t.Errorf("%s %s: err = %v", path, value, err)
				continue
			}
			if path == "env set" && !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %v does not say %q", value, err, want)
			}
		}
	}
}

func TestSetEnv_AcceptsWorkingRefs(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"${{ db.DATABASE_URL }}", "${{ api.URL }}", "${{ fresh.REDIS_URL }}", "plain"} {
		if _, err := refFixture(t).SetEnvValue(context.Background(), "alpha", "web", "OK", value); err != nil {
			t.Errorf("%s: %v", value, err)
		}
	}
}

// An old broken ref must not block saving the variables next to it.
func TestSetEnv_StoredBrokenRefDoesNotBlockOtherSaves(t *testing.T) {
	t.Parallel()
	s := refFixture(t, kube.KusoEnvVar{Name: "OLD", ValueFrom: map[string]any{
		"secretKeyRef": map[string]any{"name": "alpha-gone-conn", "key": "URL"}}})
	err := s.SetEnvWithOpts(context.Background(), "alpha", "web", []EnvVar{
		{Name: "OLD", Value: "${{ gone.URL }}"}, {Name: "NEW", Value: "${{ db.DATABASE_URL }}"},
	}, SetEnvOpts{AllowPending: true, CheckRefs: true})
	if err != nil {
		t.Fatal(err)
	}
}
