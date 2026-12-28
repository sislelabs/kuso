package projects

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func sortedVarNames(vars []kube.KusoEnvVar) []string {
	out := make([]string, 0, len(vars))
	for _, v := range vars {
		out = append(out, v.Name)
	}
	slices.Sort(out)
	return out
}

func connSecret(name string, keys ...string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Data: map[string][]byte{}}
	for _, k := range keys {
		s.Data[k] = []byte("x")
	}
	return s
}

func pgConns(context.Context, string) ([]string, error) { return []string{"alpha-pg-conn"}, nil }

// CON-01: another replica's save lands while SetEnvValue resolves its ref.
func TestSetEnvValue_RefKeepsConcurrentSave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, []runtime.Object{connSecret("alpha-pg-conn", "URL")},
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", EnvVars: []kube.KusoEnvVar{
			{Name: "KEEP", Value: "1"}, {Name: "LEAKED_TOKEN", Value: "t"},
		}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	var once atomic.Bool
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		if once.CompareAndSwap(false, true) {
			if _, err := s.updateOwnedServiceWithRetry(ctx, "kuso", "alpha", "web", func(svc *kube.KusoService) error {
				svc.Spec.EnvVars = []kube.KusoEnvVar{{Name: "KEEP", Value: "1"}, {Name: "REDIS_URL", Value: "r"}}
				return nil
			}); err != nil {
				t.Error(err)
			}
		}
		return []string{"alpha-pg-conn"}, nil
	}
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "DATABASE_URL", "${{ pg.URL }}"); err != nil {
		t.Fatal(err)
	}
	want := []string{"DATABASE_URL", "KEEP", "REDIS_URL"}
	svc, _ := s.GetService(ctx, "alpha", "web")
	if got := sortedVarNames(svc.Spec.EnvVars); !slices.Equal(got, want) {
		t.Errorf("service env = %v, want %v", got, want)
	}
	env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if got := sortedVarNames(env.Spec.EnvVars); !slices.Equal(got, want) {
		t.Errorf("env CR env = %v, want %v", got, want)
	}
}

// CON-04: a rejected write must leave the previous storage alone.
func TestSetEnvValue_RejectedRefKeepsStoredSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, []runtime.Object{connSecret(kube.ServiceSecretName("alpha", "web"), "API_KEY", "OTHER")},
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "API_KEY", "${{ my-typo.KEY }}"); err == nil {
		t.Fatal("expected the ref to be rejected")
	}
	if _, ok := getSecret(t, s, "kuso", kube.ServiceSecretName("alpha", "web")).Data["API_KEY"]; !ok {
		t.Error("stored secret value deleted by a rejected write")
	}
}

func TestSetEnvValue_FailedSecretWriteKeepsCRVar(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", EnvVars: []kube.KusoEnvVar{{Name: "API_KEY", Value: "old"}}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	s.Kube.Clientset.(*k8sfake.Clientset).PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("apiserver down")
	})
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "API_KEY", "new"); err == nil {
		t.Fatal("expected the secret write to fail")
	}
	svc, _ := s.GetService(ctx, "alpha", "web")
	if got := sortedVarNames(svc.Spec.EnvVars); !slices.Equal(got, []string{"API_KEY"}) {
		t.Errorf("service env = %v: the old value was cleared by a failed write", got)
	}
}

// A ref that replaces a stored secret still clears it, once the ref is in.
func TestSetEnvValue_RefClearsSupersededSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, []runtime.Object{
		connSecret(kube.ServiceSecretName("alpha", "web"), "DATABASE_URL", "OTHER"), connSecret("alpha-pg-conn", "URL")},
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	s.AddonConnSecrets = pgConns
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "DATABASE_URL", "${{ pg.URL }}"); err != nil {
		t.Fatal(err)
	}
	data := getSecret(t, s, "kuso", kube.ServiceSecretName("alpha", "web")).Data
	if _, ok := data["DATABASE_URL"]; ok || len(data) != 1 {
		t.Errorf("managed secret keys = %v, want only OTHER", data)
	}
}

// CON-05: a key set just before the emptied Secret is deleted must survive.
// The fake clientset ignores delete preconditions, so a reactor plays the
// apiserver's part.
func TestRemoveManagedSecretKey_LastKeyDeleteRace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	name := kube.ServiceSecretName("alpha", "web")
	s := fakeServiceWithSecrets(t, []runtime.Object{connSecret(name, "OLD")})
	cs := s.Kube.Clientset.(*k8sfake.Clientset)
	var raced atomic.Bool
	cs.PrependReactor("delete", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if !raced.CompareAndSwap(false, true) {
			return false, nil, nil
		}
		if err := cs.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), connSecret(name, "NEW"), "kuso"); err != nil {
			t.Error(err)
		}
		if a.(k8stesting.DeleteActionImpl).DeleteOptions.Preconditions == nil {
			return false, nil, nil
		}
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, name, errors.New("rv changed"))
	})
	roll, err := s.removeManagedSecretKey(ctx, "kuso", "alpha", "web", "OLD")
	if err != nil || !roll.Owed() {
		t.Fatalf("remove = %v, %v", roll, err)
	}
	s.settleSecretRolls(ctx, "kuso", "alpha", "web", roll)
	if !raced.Load() {
		t.Fatal("the empty Secret was not deleted")
	}
	sec, err := cs.CoreV1().Secrets("kuso").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("secret destroyed with another replica's key in it: %v", err)
	}
	if _, ok := sec.Data["NEW"]; !ok || len(sec.Data) != 1 {
		t.Errorf("keys = %v, want only NEW", sec.Data)
	}
}

// CON-02: replica A's propagation lands last, holding its older service.
func TestPropagate_StaleSnapshotDoesNotRevertNewerSave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080, SharedEnvKeys: []string{}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	stale, err := s.GetService(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	stale.Spec.EnvVars = []kube.KusoEnvVar{{Name: "A", Value: "1"}}
	other := New(s.Kube, "kuso")
	if err := other.SetEnv(ctx, "alpha", "web", []EnvVar{{Name: "A", Value: "1"}, {Name: "B", Value: "2"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.updateOwnedServiceWithRetry(ctx, "kuso", "alpha", "web", func(svc *kube.KusoService) error {
		svc.Spec.TCPLiveness = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.propagateChangedToEnvs(ctx, "kuso", "alpha", "web", stale, changedFields{EnvVars: true, Port: true}); err != nil {
		t.Fatal(err)
	}
	env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if got := sortedVarNames(env.Spec.EnvVars); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("env = %v, want [A B]", got)
	}
	if !env.Spec.TCPLiveness {
		t.Error("tcpLiveness reverted by an unrelated save")
	}
}

// failEnvWrites makes every update of the named env CR conflict while on.
func failEnvWrites(s *Service, on *atomic.Bool, env string) {
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "kusoenvironments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if !on.Load() || a.(k8stesting.UpdateAction).GetObject().(interface{ GetName() string }).GetName() != env {
			return false, nil, nil
		}
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "kusoenvironments"}, env, errors.New("operator patched"))
	})
}

// CON-03: every save path reports that the envs lag, and the repair loop
// brings them level without touching an env that is already correct.
func TestPropagationFailure_SurfacesAndConverges(t *testing.T) {
	t.Parallel()
	port := int32(9999)
	for name, save := range map[string]func(context.Context, *Service) error{
		"SetEnv": func(ctx context.Context, s *Service) error {
			return s.SetEnv(ctx, "alpha", "web", []EnvVar{{Name: "A", Value: "1"}})
		},
		"SetEnvValue ref": func(ctx context.Context, s *Service) error {
			_, err := s.SetEnvValue(ctx, "alpha", "web", "DATABASE_URL", "${{ pg.URL }}")
			return err
		},
		"SetEnvVar": func(ctx context.Context, s *Service) error {
			_, err := s.SetEnvVar(ctx, "alpha", "web", "A", SetEnvVarRequest{Value: "1"})
			return err
		},
		"PatchService": func(ctx context.Context, s *Service) error {
			_, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port})
			return err
		},
		"SetSubscribedAddons": func(ctx context.Context, s *Service) error {
			_, err := s.SetSubscribedAddons(ctx, "alpha", "web", nil, nil)
			return err
		},
		"SetSharedEnvKeys": func(ctx context.Context, s *Service) error {
			_, err := s.SetSharedEnvKeys(ctx, "alpha", "web", nil, nil)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := fakeServiceWithSecrets(t, []runtime.Object{connSecret("alpha-pg-conn", "URL"), connSecret("alpha-shared", "K")},
				seedProject("alpha", kube.KusoProjectSpec{}),
				seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080, SharedEnvKeys: []string{"K"}}),
				seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
				seedEnv("alpha", "web", "staging", "main", "alpha-web-staging"),
			)
			s.AddonConnSecrets = pgConns
			for _, e := range []string{"alpha-web-production", "alpha-web-staging"} {
				if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", e, func(env *kube.KusoEnvironment) error {
					env.Spec.EnvFromSecrets = []string{"alpha-pg-conn"}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			var failing atomic.Bool
			failing.Store(true)
			failEnvWrites(s, &failing, "alpha-web-production")
			if err := save(ctx, s); !errors.Is(err, ErrPropagationPending) {
				t.Fatalf("save err = %v, want ErrPropagationPending", err)
			}

			now := time.Now()
			s.repairPropagation(ctx, now.Add(time.Minute))
			failing.Store(false)
			s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).ClearActions()
			s.repairPropagation(ctx, now.Add(time.Hour))
			if w := envWrites(s); w["alpha-web-production"] != 1 || w["alpha-web-staging"] != 0 {
				t.Errorf("repair env writes = %v, want production once, staging untouched", w)
			}
			svc, _ := s.GetService(ctx, "alpha", "web")
			if v := svc.Annotations[annPropagation]; v != "" {
				t.Errorf("marker left after repair: %s", v)
			}
			prod, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
			stag, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
			shape := func(e *kube.KusoEnvironment) string {
				return fmt.Sprint(e.Spec.EnvVars, e.Spec.EnvFromSecrets, e.Spec.Port, e.Spec.SubscribedAddons, e.Spec.SharedEnvKeys)
			}
			if shape(prod) != shape(stag) {
				t.Errorf("production did not converge:\n prod %s\n stag %s", shape(prod), shape(stag))
			}

			s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).ClearActions()
			s.repairPropagation(ctx, now.Add(2*time.Hour))
			for _, a := range s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).Actions() {
				if a.GetVerb() != "list" {
					t.Errorf("settled service caused %s %s", a.GetVerb(), a.GetResource().Resource)
				}
			}
		})
	}
}

func TestDrift_ShowsOwedPropagation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	if err := s.SetEnv(ctx, "alpha", "web", []EnvVar{{Name: "A", Value: "1"}}); err != nil {
		t.Fatal(err)
	}
	// A changed value of an existing variable is invisible to the field
	// compare; only the marker tells.
	if _, err := s.updateOwnedServiceWithRetry(ctx, "kuso", "alpha", "web", func(svc *kube.KusoService) error {
		svc.Spec.EnvVars[0].Value = "2"
		p := pendingPropagation{ID: "x", At: time.Now().Add(-time.Minute), Envs: []string{"alpha-web-production"}}
		p.set(svc, changedFields{EnvVars: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d, err := s.GetDrift(ctx, "alpha", "web", "")
	if err != nil || !slices.Contains(d.SpecPending, "envVars") {
		t.Errorf("drift = %+v, %v", d, err)
	}
}

// A server killed between the service save and the propagation leaves only
// the marker the save itself wrote.
func TestPropagationRepair_AfterCrash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	if _, err := s.updateOwnedServiceWithRetry(ctx, "kuso", "alpha", "web", func(svc *kube.KusoService) error {
		svc.Spec.Port = 9999
		markPropagation(svc, changedFields{Port: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.repairPropagation(ctx, time.Now())
	if env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production"); env.Spec.Port == 9999 {
		t.Error("repair raced a save that is still in flight")
	}
	s.repairPropagation(ctx, time.Now().Add(time.Minute))
	if env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production"); env.Spec.Port != 9999 {
		t.Errorf("port = %d after repair", env.Spec.Port)
	}
}

// Every save path must write the marker with the spec, or a crash right
// after the save is never repaired.
func TestSavesMarkPropagationWithTheSpecWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", SharedEnvKeys: []string{}, EnvVars: []kube.KusoEnvVar{{Name: "OLD", Value: "1"}}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	var marked []string
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "kusoservices", func(a k8stesting.Action) (bool, runtime.Object, error) {
		marked = append(marked, a.(k8stesting.UpdateAction).GetObject().(metav1.Object).GetAnnotations()[annPropagation])
		return false, nil, nil
	})
	port := int32(9999)
	for name, save := range map[string]func() error{
		"SetEnv": func() error { return s.SetEnv(ctx, "alpha", "web", []EnvVar{{Name: "OLD", Value: "2"}}) },
		"SetEnvVar": func() error {
			_, err := s.SetEnvVar(ctx, "alpha", "web", "B", SetEnvVarRequest{Value: "1"})
			return err
		},
		"UnsetEnvVar":     func() error { _, err := s.UnsetEnvVar(ctx, "alpha", "web", "OLD"); return err },
		"SetEnvValue ref": func() error { _, err := s.SetEnvValue(ctx, "alpha", "web", "URL", "${{ web.URL }}"); return err },
		"PatchService": func() error {
			_, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port})
			return err
		},
		"SetSubscribedAddons": func() error { _, err := s.SetSubscribedAddons(ctx, "alpha", "web", nil, nil); return err },
		"SetSharedEnvKeys":    func() error { _, err := s.SetSharedEnvKeys(ctx, "alpha", "web", nil, nil); return err },
	} {
		marked = nil
		if err := save(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(marked) != 2 || marked[0] == "" || marked[1] != "" {
			t.Errorf("%s: markers per service write = %q, want set then cleared", name, marked)
		}
	}
}

// A branch edit can't be replayed by saving again (old and new are already
// equal), so a failed restamp has to converge on its own.
func TestPropagationRepair_BranchMove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "staging", "dev", "alpha-web-staging"),
	)
	var failing atomic.Bool
	failing.Store(true)
	failEnvWrites(s, &failing, "alpha-web-production")
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Repo: &PatchRepoRequest{URL: "https://github.com/a/b", Branch: "release"}}); !errors.Is(err, ErrPropagationPending) {
		t.Fatalf("err = %v", err)
	}
	failing.Store(false)
	s.repairPropagation(ctx, time.Now().Add(time.Minute))
	prod, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	stag, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if prod.Spec.Branch != "release" || stag.Spec.Branch != "dev" {
		t.Errorf("branches = %s / %s, want release / dev", prod.Spec.Branch, stag.Spec.Branch)
	}
}

// Replaying an image change must not re-arm a release that already ran.
func TestPropagationRepair_ImageReplayLeavesReleaseAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	img := &kube.KusoImage{Repository: "reg/web", Tag: "v2"}
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "image", Image: img,
			Release: &kube.KusoReleaseSpec{Command: []string{"migrate"}}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error {
		e.Spec.Image = img
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.updateOwnedServiceWithRetry(ctx, "kuso", "alpha", "web", func(svc *kube.KusoService) error {
		markPropagation(svc, changedFields{Image: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.repairPropagation(ctx, time.Now().Add(time.Minute))
	if e, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production"); e.Spec.PendingImage != nil {
		t.Errorf("pendingImage re-armed: %v", e.Spec.PendingImage)
	}
}
