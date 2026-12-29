package projects

import (
	"context"
	"errors"
	"testing"
	"time"

	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// envWrites counts update/patch calls against KusoEnvironment CRs; each
// one is a helm-operator reconcile and, for podspec fields, a rollout.
func envWrites(s *Service) map[string]int {
	out := map[string]int{}
	for _, a := range s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).Actions() {
		if a.GetResource() != kube.GVREnvironments {
			continue
		}
		switch act := a.(type) {
		case k8stesting.UpdateAction:
			out[act.GetObject().(interface{ GetName() string }).GetName()]++
		case k8stesting.PatchAction:
			out[act.GetName()]++
		}
	}
	return out
}

func stagedFixture(t *testing.T) *Service {
	t.Helper()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "staging", "main", "alpha-web-staging"),
	)
	// Steady state: the managed Secret is already mounted (heal sweep /
	// first write), so attaching it is a no-op during the batch.
	ns := "kuso"
	if _, err := s.upsertManagedSecretKey(context.Background(), ns, "alpha", "web", "SEED", "x", false); err != nil {
		t.Fatal(err)
	}
	if err := s.attachServiceSecretToEnvs(context.Background(), ns, "alpha", "web"); err != nil {
		t.Fatal(err)
	}
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).ClearActions()
	return s
}

func TestApplyServiceChanges_WritesEachEnvOnce(t *testing.T) {
	t.Parallel()
	s := stagedFixture(t)
	port := int32(9090)
	res, err := s.ApplyServiceChanges(context.Background(), "alpha", "web", ServiceChangesRequest{
		EnvSet:   []ServiceChangeEnvSet{{Name: "API_KEY", Value: "a"}, {Name: "OTHER", Value: "b"}},
		EnvUnset: []string{"SEED"},
		Patch:    &PatchServiceRequest{Port: &port},
	})
	if err != nil {
		t.Fatalf("ApplyServiceChanges: %v", err)
	}
	for _, r := range res.Results {
		if !r.OK {
			t.Fatalf("item %s %s failed: %s", r.Kind, r.Name, r.Error)
		}
	}
	if !res.RolledOut || res.FlushError != "" {
		t.Fatalf("rolledOut=%v flushError=%q", res.RolledOut, res.FlushError)
	}
	writes := envWrites(s)
	for _, env := range []string{"alpha-web-production", "alpha-web-staging"} {
		if writes[env] != 1 {
			t.Errorf("%s written %d times, want exactly 1 (writes: %v)", env, writes[env], writes)
		}
		got, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", env)
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Port != 9090 {
			t.Errorf("%s port = %d, want 9090", env, got.Spec.Port)
		}
		if got.Spec.SecretsRev == "" {
			t.Errorf("%s secretsRev not stamped: secret edits would never reach the pods", env)
		}
	}
	sec := getSecret(t, s, "kuso", kube.ServiceSecretName("alpha", "web"))
	if string(sec.Data["API_KEY"]) != "a" || string(sec.Data["OTHER"]) != "b" {
		t.Errorf("managed secret = %v", sec.Data)
	}
	if _, ok := sec.Data["SEED"]; ok {
		t.Error("SEED should have been removed")
	}
}

// A failing item leaves the rest applied and still rolls them out once.
func TestApplyServiceChanges_PartialFailure(t *testing.T) {
	t.Parallel()
	s := stagedFixture(t)
	res, err := s.ApplyServiceChanges(context.Background(), "alpha", "web", ServiceChangesRequest{
		EnvSet: []ServiceChangeEnvSet{{Name: "1BAD", Value: "x"}, {Name: "GOOD", Value: "y"}},
	})
	if err != nil {
		t.Fatalf("ApplyServiceChanges: %v", err)
	}
	if len(res.Results) != 2 || res.Results[0].OK || !res.Results[1].OK {
		t.Fatalf("results = %+v, want first failed, second ok", res.Results)
	}
	if !res.RolledOut {
		t.Fatal("the good write should still roll out")
	}
	if w := envWrites(s)["alpha-web-production"]; w != 1 {
		t.Errorf("production written %d times, want 1", w)
	}
}

func TestApplyServiceChanges_Empty(t *testing.T) {
	t.Parallel()
	s := stagedFixture(t)
	if _, err := s.ApplyServiceChanges(context.Background(), "alpha", "web", ServiceChangesRequest{}); err == nil {
		t.Fatal("want an error for an empty batch")
	}
}

// Unsetting a variable that isn't there is OK but flagged, so the CLI can
// say "not set" instead of claiming a removal.
func TestApplyServiceChanges_UnsetMissingIsNotFound(t *testing.T) {
	t.Parallel()
	s := stagedFixture(t)
	res, err := s.ApplyServiceChanges(context.Background(), "alpha", "web", ServiceChangesRequest{
		EnvUnset: []string{"SEED", "NEVER_SET"},
	})
	if err != nil {
		t.Fatalf("ApplyServiceChanges: %v", err)
	}
	if len(res.Results) != 2 {
		t.Fatalf("results = %+v, want 2", res.Results)
	}
	if r := res.Results[0]; !r.OK || r.NotFound {
		t.Errorf("SEED result = %+v, want ok and found", r)
	}
	if r := res.Results[1]; !r.OK || !r.NotFound {
		t.Errorf("NEVER_SET result = %+v, want ok with notFound", r)
	}
}

// ux-3: a value saved while a review is being applied waits for it, instead
// of landing between the check of what was reviewed and the write.
func TestApplyServiceChanges_ChecksWhatWasSeenUnderTheLock(t *testing.T) {
	t.Parallel()
	s := stagedFixture(t)
	ctx := context.Background()
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "MODE", "old"); err != nil {
		t.Fatal(err)
	}
	saved := make(chan error, 1)
	res, err := s.ApplyServiceChanges(ctx, "alpha", "web", ServiceChangesRequest{
		EnvSet:  []ServiceChangeEnvSet{{Name: "MODE", Value: "mine"}},
		EnvSeen: map[string]*EnvVar{"MODE": {Name: "MODE", Value: "old"}},
		EnvNow: func(context.Context) ([]EnvVar, error) {
			go func() {
				_, err := s.SetEnvValue(ctx, "alpha", "web", "MODE", "teammate")
				saved <- err
			}()
			time.Sleep(100 * time.Millisecond)
			return []EnvVar{{Name: "MODE", Value: "old"}}, nil
		},
	})
	if err != nil || !res.Results[0].OK {
		t.Fatalf("apply: %+v %v", res, err)
	}
	if err := <-saved; err != nil {
		t.Fatal(err)
	}
	vars, err := s.GetEnvRevealed(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vars {
		if v.Name == "MODE" && v.Value != "teammate" {
			t.Fatalf("MODE = %q: the value saved meanwhile was replaced unseen", v.Value)
		}
	}
}

// ux-3 across replicas: the service lock is per process, so a value another
// server saves after the check must be caught by the write itself.
func TestApplyServiceChanges_KeepsAnotherReplicasSave(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, key, old, mine string
		unset                bool
	}{
		{name: "on the service", key: "NODE_ENV", old: "production", mine: "staging"},
		{name: "in the secret", key: "API_KEY", old: "sk-1", mine: "sk-2"},
		{name: "new in the secret", key: "API_KEY", mine: "sk-2"},
		{name: "unset on the service", key: "NODE_ENV", old: "production", unset: true},
		{name: "unset in the secret", key: "API_KEY", old: "sk-1", unset: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := stagedFixture(t)
			ctx := context.Background()
			value := func() string {
				vars, err := s.GetEnvRevealed(ctx, "alpha", "web")
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range vars {
					if v.Name == c.key {
						return v.Value
					}
				}
				return ""
			}
			other := New(s.Kube, s.Namespace)
			var seen *EnvVar
			var now []EnvVar
			if c.old != "" {
				if _, err := s.SetEnvValue(ctx, "alpha", "web", c.key, c.old); err != nil {
					t.Fatal(err)
				}
				seen = &EnvVar{Name: c.key, Value: c.old}
				now = []EnvVar{*seen}
			}
			req := ServiceChangesRequest{EnvSeen: map[string]*EnvVar{c.key: seen}}
			if c.unset {
				req.EnvUnset = []string{c.key}
			} else {
				// Twice: the request's own first write is not a conflict.
				req.EnvSet = []ServiceChangeEnvSet{{Name: c.key, Value: "first"}, {Name: c.key, Value: c.mine}}
			}
			req.EnvNow = func(context.Context) ([]EnvVar, error) {
				_, err := other.SetEnvValue(ctx, "alpha", "web", c.key, "teammate")
				return now, err
			}
			res, err := s.ApplyServiceChanges(ctx, "alpha", "web", req)
			if err != nil {
				t.Fatal(err)
			}
			if r := res.Results[0]; r.OK || !errors.Is(r.Err, ErrConflict) {
				t.Errorf("result = %+v, want a conflict", r)
			}
			if v := value(); v != "teammate" {
				t.Errorf("%s = %q, want the other replica's value kept", c.key, v)
			}

			req.EnvSeen[c.key] = &EnvVar{Name: c.key, Value: "teammate"}
			req.EnvNow = func(context.Context) ([]EnvVar, error) { return []EnvVar{{Name: c.key, Value: "teammate"}}, nil }
			if res, err = s.ApplyServiceChanges(ctx, "alpha", "web", req); err != nil {
				t.Fatal(err)
			}
			for _, r := range res.Results {
				if !r.OK {
					t.Errorf("nothing changed meanwhile: %+v", r)
				}
			}
			if v := value(); v != c.mine {
				t.Errorf("%s = %q, want %q", c.key, v, c.mine)
			}
		})
	}
}
