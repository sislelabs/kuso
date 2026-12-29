package secrets

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func webRev(t *testing.T, s *Service) string {
	t.Helper()
	env, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatal(err)
	}
	return env.Spec.SecretsRev
}

// The pods didn't restart the first time, so the same command again must
// restart them, and not answer "not found".
func TestUnsetKey_RetryRestartsThePods(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, other := range []string{"", "KEEP"} {
		s := fakeService(t, seedEnv("alpha-web-production", "alpha", "web", "production", nil))
		for _, k := range []string{"LEAKED", other} {
			if k == "" {
				continue
			}
			if err := s.SetKey(ctx, "alpha", "web", "", k, "v"); err != nil {
				t.Fatal(err)
			}
		}
		before, fail := webRev(t, s), true
		s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
			if fail {
				fail = false
				return true, nil, errors.New("etcdserver: request timed out")
			}
			return false, nil, nil
		})
		if err := s.UnsetKey(ctx, "alpha", "web", "", "LEAKED"); err == nil {
			t.Fatal("the failed restart was not reported")
		}
		// The revision is a millisecond clock; this can all happen within one.
		for strconv.FormatInt(time.Now().UnixMilli(), 10) == before {
		}
		if err := s.UnsetKey(ctx, "alpha", "web", "", "LEAKED"); err != nil {
			t.Fatalf("the same again: %v", err)
		}
		if webRev(t, s) == before {
			t.Error("the pods still run with the removed value")
		}
		if err := s.UnsetKey(ctx, "alpha", "web", "", "LEAKED"); !errors.Is(err, ErrNotFound) {
			t.Errorf("a third time: %v, want ErrNotFound", err)
		}
		if other == "" {
			if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, "alpha-web-secrets", metav1.GetOptions{}); err == nil {
				t.Error("the empty Secret was left behind")
			}
		}
	}
}

func TestSetKey_SameValueDoesNotRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedEnv("alpha-web-production", "alpha", "web", "production", nil))
	if err := s.SetKey(ctx, "alpha", "web", "", "K", "v"); err != nil {
		t.Fatal(err)
	}
	if err := s.Kube.BumpSecretsRev(ctx, "kuso", &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production"}}); err != nil {
		t.Fatal(err)
	}
	bumps := 0
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		bumps++
		return false, nil, nil
	})
	for _, step := range []struct {
		value string
		want  int
	}{{"v", 0}, {"new", 1}, {"new", 1}} {
		if err := s.SetKey(ctx, "alpha", "web", "", "K", step.value); err != nil {
			t.Fatal(err)
		}
		if bumps != step.want {
			t.Errorf("after setting %q: %d restarts, want %d", step.value, bumps, step.want)
		}
	}
}

// Exported as {generate: hex32}, a real key would come back as a random one.
func TestGeneratedMarkGoesWithTheValue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, change := range []func(*Service) error{
		func(s *Service) error { return s.SetKey(ctx, "alpha", "web", "", "STRIPE_KEY", "sk_live") },
		func(s *Service) error { return s.UnsetKey(ctx, "alpha", "web", "", "STRIPE_KEY") },
	} {
		s := fakeService(t, seedEnv("alpha-web-production", "alpha", "web", "production", nil))
		for _, k := range []string{"STRIPE_KEY", "OTHER"} {
			if err := s.SetKey(ctx, "alpha", "web", "", k, "random"); err != nil {
				t.Fatal(err)
			}
			if err := s.MarkGenerated(ctx, "alpha", "web", k, "hex32"); err != nil {
				t.Fatal(err)
			}
		}
		if err := change(s); err != nil {
			t.Fatal(err)
		}
		got, err := s.GeneratedKinds(ctx, "alpha", "web")
		if err != nil || len(got) != 1 || got["OTHER"] != "hex32" {
			t.Errorf("generated = %v (%v), want only OTHER", got, err)
		}
	}
}
