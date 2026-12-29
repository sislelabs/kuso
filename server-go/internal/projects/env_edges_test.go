package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// A new environment that can't read the shared secret must not mount all of it.
func TestAddEnvironmentRefusesWhenSharedKeysCannotBeRead(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, []runtime.Object{&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-shared", Namespace: "kuso"},
		Data:       map[string][]byte{"PUBLIC_KEY": []byte("p"), "STRIPE_SECRET": []byte("s")}}},
		seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "ex.com"}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000, SharedEnvKeys: []string{"PUBLIC_KEY"}, SubscribedAddons: []string{}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"))
	s.Kube.Clientset.(*k8sfake.Clientset).PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.GetAction).GetName() == "alpha-shared" {
			return true, nil, errors.New("etcdserver: request timed out")
		}
		return false, nil, nil
	})
	env, err := s.AddEnvironment(context.Background(), "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging", ShareAddons: true})
	if err == nil {
		t.Fatalf("created with envFromSecrets=%v", env.Spec.EnvFromSecrets)
	}
}

func TestImagePatchWaitsForAnEnvironmentsOwnReleaseHook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	old := &kube.KusoImage{Repository: "ghcr.io/x/app", Tag: "v1"}
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000, Runtime: "image", Image: old}),
		seedEnvSpec("alpha", "web", "production", "alpha-web-production", kube.KusoEnvironmentSpec{Kind: "production", Image: old}),
		seedEnvSpec("alpha", "web", "staging", "alpha-web-staging", kube.KusoEnvironmentSpec{Kind: "custom", Image: old,
			Release:   &kube.KusoReleaseSpec{Command: []string{"npm", "run", "migrate"}},
			Overrides: &kube.KusoEnvOverrides{Fields: []string{OverrideRelease}}}))
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Image: &ServiceImageSpec{Repository: "ghcr.io/x/app", Tag: "v2"}}); err != nil {
		t.Fatal(err)
	}
	e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	if e.Spec.Image.Tag != "v1" || e.Spec.PendingImage == nil || e.Spec.PendingImage.Tag != "v2" {
		t.Errorf("staging image=%+v pending=%+v, want v2 waiting for the hook", e.Spec.Image, e.Spec.PendingImage)
	}
}

func TestRetriedEnvironmentDeleteTakesItsDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct{ name, svc, env string }{
		{"environment", "web", "alpha-web-staging"},
		{"environment group copy", "web-staging", "alpha-web-staging-production"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addon := typedSeed(kube.GVRAddons, "KusoAddon", "alpha-pg-staging", &kube.KusoAddon{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg-staging", Namespace: "kuso", Labels: map[string]string{labelProject: "alpha", labelEnv: "staging"}},
				Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}})
			s, dyn, _ := newCascadeFixture(t, []seed{seedProject("alpha", kube.KusoProjectSpec{}),
				seedService("alpha", tc.svc, kube.KusoServiceSpec{Project: "alpha"}),
				seedEnv("alpha", tc.svc, "staging", "main", tc.env), addon})
			fail := true
			dyn.PrependReactor("delete", "kusoaddons", func(k8stesting.Action) (bool, runtime.Object, error) {
				if fail {
					fail = false
					return true, nil, errors.New("etcdserver: request timed out")
				}
				return false, nil, nil
			})
			if err := s.DeleteEnvironment(ctx, "alpha", tc.env); err == nil {
				t.Fatal("first delete hid the failure")
			}
			if err := s.DeleteEnvironment(ctx, "alpha", tc.env); err != nil {
				t.Fatal(err)
			}
			if _, err := dyn.Resource(kube.GVRAddons).Namespace("kuso").Get(ctx, "alpha-pg-staging", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Errorf("staging's database is still there: %v", err)
			}
		})
	}
}

func TestPublicEnvIsNotDrift(t *testing.T) {
	t.Parallel()
	spec := kube.KusoEnvironmentSpec{Kind: "production", Port: 3000, PublicEnv: []string{"NEXT_PUBLIC_X"},
		EnvVars: []kube.KusoEnvVar{{Name: "NEXT_PUBLIC_X", Value: "1"}}, Image: &kube.KusoImage{Repository: "r/a", Tag: "1"}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/instance": "alpha-web-production"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "r/a:1", Env: []corev1.EnvVar{
			{Name: "PORT", Value: "3000"}, {Name: "KUSO_PUBLIC_ENV", Value: "NEXT_PUBLIC_X"}, {Name: "NEXT_PUBLIC_X", Value: "1"}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	s := fakeServiceWithSecrets(t, []runtime.Object{pod}, seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000, PublicEnv: spec.PublicEnv, EnvVars: spec.EnvVars}),
		seedEnvSpec("alpha", "web", "production", "alpha-web-production", spec))
	d, err := s.GetDrift(context.Background(), "alpha", "web", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.PodsStale) > 0 {
		t.Errorf("an up-to-date pod reads as stale: %v", d.PodsStale)
	}
}

// Another project claims the host while the new environment's addon copies
// are being made.
func TestAddEnvironmentChecksItsHostAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}), seedProject("beta", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedService("beta", "shop", kube.KusoServiceSpec{Project: "beta", Port: 3000}),
		seedEnv("beta", "shop", "production", "main", "beta-shop-production"))
	s.EnvAddons = func(context.Context, string, string, []string, bool) ([]string, map[string]string, error) {
		_, err := s.AddEnvDomain(ctx, "beta", "shop", "production", "shop.example.com", "")
		return nil, nil, err
	}
	_, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging", HostOverride: "shop.example.com"})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("err = %v, want a conflict: beta serves the host already", err)
	}
}

func TestBuildOfImageFindsTheServicesBuild(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, nil, seedProject("alpha", kube.KusoProjectSpec{}),
		typedSeed(kube.GVRBuilds, "KusoBuild", "alpha-web-1", &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-1", Namespace: "kuso", Labels: map[string]string{labelProject: "alpha", labelService: "alpha-web"}},
			Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Image: &kube.KusoImage{Repository: "reg/alpha/web", Tag: "1"}}}))
	st := &servingState{ns: "kuso", project: "alpha", service: "web", svc: &kube.KusoService{}}
	if got := s.buildOfImage(context.Background(), st, &kube.KusoImage{Repository: "reg/alpha/web", Tag: "1"}); got != "alpha-web-1" {
		t.Errorf("build of the image = %q, want alpha-web-1", got)
	}
}

func TestCheckNoCopiesNamesTheDatabaseThatGoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil, seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedGroupService("alpha", "web-qa", "qa", "web"), seedGroupEnv("alpha", "web-qa", "qa", ""),
		typedSeed(kube.GVRAddons, "KusoAddon", "alpha-pg-qa", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg-qa", Namespace: "kuso", Labels: map[string]string{labelProject: "alpha", labelEnv: "qa"}},
			Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"}}))
	err := s.CheckNoCopies(ctx, "alpha", "web", false)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "qa environment") || !strings.Contains(err.Error(), "pg-qa") {
		t.Errorf("err = %v, want a refusal naming qa and pg-qa", err)
	}
	if err := s.CheckNoCopies(ctx, "alpha", "web-qa", false); err != nil {
		t.Errorf("a copy itself: %v", err)
	}
}

func TestSettingTheSameVariableDoesNotRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil, seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"))
	set := func(value string, batch bool) string {
		t.Helper()
		if batch {
			res, err := s.ApplyServiceChanges(ctx, "alpha", "web", ServiceChangesRequest{EnvSet: []ServiceChangeEnvSet{{Name: "GREETING", Value: value}}})
			if err != nil || res.FlushError != "" || !res.Results[0].OK {
				t.Fatalf("changes: %+v %v", res, err)
			}
		} else if _, err := s.SetEnvValue(ctx, "alpha", "web", "GREETING", value); err != nil {
			t.Fatal(err)
		}
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
		if err != nil {
			t.Fatal(err)
		}
		return e.Spec.SecretsRev
	}
	for _, batch := range []bool{false, true} {
		first := set(fmt.Sprint("hi ", batch), batch)
		time.Sleep(2 * time.Millisecond)
		if again := set(fmt.Sprint("hi ", batch), batch); again != first {
			t.Errorf("batch=%v: the same value again restarted the pods", batch)
		}
		if other := set("other", batch); other == first {
			t.Errorf("batch=%v: a new value did not restart the pods", batch)
		}
	}
}

func TestCreateProjectSaysWhoseFaultTheNamespaceIs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err     error
		invalid bool
	}{
		{errors.New("etcdserver: request timed out"), false},
		{apierrors.NewForbidden(corev1.Resource("namespaces"), "ns1", errors.New("no")), true},
	} {
		s := fakeServiceWithSecrets(t, nil)
		s.Kube.Clientset.(*k8sfake.Clientset).PrependReactor("create", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, tc.err
		})
		_, err := s.Create(context.Background(), CreateProjectRequest{Name: "alpha", Namespace: "ns1"})
		if err == nil || errors.Is(err, ErrInvalid) != tc.invalid {
			t.Errorf("%v: err = %v, want ErrInvalid: %v", tc.err, err, tc.invalid)
		}
	}
}

// Read as "no addons", a failed list mounts nothing, or unsubscribes a
// service from everything it uses.
func TestAFailedAddonListIsNotAnEmptyOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "ex.com"}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"))
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		return nil, errors.New("etcdserver: request timed out")
	}
	for name, run := range map[string]func() error{
		"create service": func() error {
			_, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "api", Port: 3000})
			return err
		},
		"create environment": func() error {
			_, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "qa", Branch: "qa", ShareAddons: true})
			return err
		},
		"create env group": func() error {
			_, err := s.CreateEnvGroup(ctx, "alpha", CreateEnvGroupRequest{Name: "staging"})
			return err
		},
		"list subscriptions": func() error { _, err := s.ListSubscribableAddons(ctx, "alpha", "web"); return err },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Errorf("%s: err = %v, want the failed list", name, err)
		}
	}
}

func TestEmptyExcludePathsClearsTheList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000, Sleep: &kube.KusoServiceSleep{
			WakeOn: &kube.KusoServiceWake{ExcludePaths: []string{"/hook"}}}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"))
	var req PatchServiceRequest
	if err := json.Unmarshal([]byte(`{"sleep":{"wakeOn":{"excludePaths":[]}}}`), &req); err != nil {
		t.Fatal(err)
	}
	svc, err := s.PatchService(ctx, "alpha", "web", req)
	if err != nil || svc.Spec.Sleep.WakeOn != nil {
		t.Fatalf("wakeOn = %+v, %v; want it cleared", svc.Spec.Sleep.WakeOn, err)
	}
}
