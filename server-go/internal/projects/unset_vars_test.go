package projects

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

func secretOf(name string, data map[string]string) *corev1.Secret {
	out := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Data: map[string][]byte{}}
	for k, v := range data {
		out.Data[k] = []byte(v)
	}
	return out
}

// storedPodEnv is what a container of the env CR as the chart reads it gets,
// taken from the raw CR and the Secrets it names.
func storedPodEnv(t *testing.T, s *Service, env string) (vals map[string]string, from []string) {
	t.Helper()
	ctx := context.Background()
	u, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Get(ctx, env, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var e kube.KusoEnvironment
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &e); err != nil {
		t.Fatal(err)
	}
	return podEnvOf(t, s, e.Spec.EnvVars, e.Spec.EnvFromSecrets), e.Spec.EnvFromSecrets
}

func podEnvOf(t *testing.T, s *Service, vars []kube.KusoEnvVar, from []string) map[string]string {
	t.Helper()
	vals := map[string]string{}
	read := func(name string) map[string][]byte {
		sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(context.Background(), name, metav1.GetOptions{})
		if err != nil {
			return nil
		}
		return sec.Data
	}
	for _, n := range from {
		for k, v := range read(n) {
			vals[k] = string(v)
		}
	}
	for _, v := range vars {
		if ref := secretKeyRefOf(v); ref != nil {
			b, ok := read(ref.name)[ref.key]
			if !ok {
				t.Fatalf("%s reads the missing key %s of %s: the pod can't start", v.Name, ref.key, ref.name)
			}
			vals[v.Name] = string(b)
			continue
		}
		vals[v.Name] = v.Value
	}
	return vals
}

func unsetFixture(t *testing.T, secrets ...runtime.Object) *Service {
	t.Helper()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, secrets, seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com", DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/o/p", DefaultBranch: "main"}}))
	if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "dockerfile", Port: 8080}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func unsetVars(t *testing.T, s *Service, names ...string) {
	t.Helper()
	if _, err := s.PatchEnvOverrides(context.Background(), "alpha", "web", "staging", PatchEnvOverridesRequest{VarsUnset: &names}); err != nil {
		t.Fatal(err)
	}
}

func TestUnsetVars_ServiceSecretKeyNeverReachesThePod(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := unsetFixture(t)
	set := func(k, v string) {
		t.Helper()
		if _, err := s.SetEnvValue(ctx, "alpha", "web", k, v); err != nil {
			t.Fatal(err)
		}
	}
	set("STRIPE_LIVE_KEY", "sk_live_1")
	set("KEEP", "1")
	check := func(when, keep string) {
		t.Helper()
		got, from := storedPodEnv(t, s, "alpha-web-staging")
		if v, ok := got["STRIPE_LIVE_KEY"]; ok {
			t.Errorf("%s: staging's container gets STRIPE_LIVE_KEY=%q from %v", when, v, from)
		}
		if got["KEEP"] != keep {
			t.Errorf("%s: KEEP = %q, want %q", when, got["KEEP"], keep)
		}
		prod, _ := storedPodEnv(t, s, "alpha-web-production")
		if prod["STRIPE_LIVE_KEY"] == "" {
			t.Errorf("%s: production lost STRIPE_LIVE_KEY", when)
		}
	}
	unsetVars(t, s, "STRIPE_LIVE_KEY")
	check("after unset", "1")
	first, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	set("STRIPE_LIVE_KEY", "sk_live_2")
	set("KEEP", "2")
	check("after a rotation", "2")
	next, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if !slices.Contains(next.Spec.EnvFromSecrets, "alpha-web-secrets") || !slices.Equal(first.Spec.EnvFromSecrets, next.Spec.EnvFromSecrets) {
		t.Errorf("the env's mounts read %v then %v, want the original names", first.Spec.EnvFromSecrets, next.Spec.EnvFromSecrets)
	}
	r, err := s.ResolveEnv(ctx, "alpha", "web", "staging", nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.Vars, func(v ResolvedEnvVar) bool { return v.Name == "STRIPE_LIVE_KEY" }) {
		t.Error("the resolved view still lists STRIPE_LIVE_KEY")
	}

	unsetVars(t, s)
	got, from := storedPodEnv(t, s, "alpha-web-staging")
	if got["STRIPE_LIVE_KEY"] != "sk_live_2" || !slices.Contains(from, "alpha-web-secrets") {
		t.Errorf("after clearing the list: STRIPE_LIVE_KEY=%q from %v", got["STRIPE_LIVE_KEY"], from)
	}
}

func TestUnsetVars_ConnAndSharedSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := unsetFixture(t,
		secretOf("alpha-db-conn", map[string]string{"DATABASE_URL": "postgres://a", "PGHOST": "db"}),
		secretOf("alpha-shared", map[string]string{"TOKEN": "t"}))
	mount := func(names ...string) {
		t.Helper()
		if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-staging", func(e *kube.KusoEnvironment) error {
			e.Spec.EnvFromSecrets = append(names, e.Spec.EnvFromSecrets...)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	mount("alpha-db-conn", "alpha-shared", "alpha-late-conn")
	unset := []string{"DATABASE_URL", "TOKEN", "LATE_URL"}
	unsetVars(t, s, unset...)
	got, from := storedPodEnv(t, s, "alpha-web-staging")
	for _, k := range unset {
		if _, ok := got[k]; ok {
			t.Errorf("the container gets %s", k)
		}
	}
	if got["PGHOST"] != "db" {
		t.Errorf("PGHOST = %q, want the addon's other keys", got["PGHOST"])
	}
	raw, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Get(ctx, "alpha-web-staging", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var stored kube.KusoEnvironment
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Object, &stored); err != nil {
		t.Fatal(err)
	}
	if labels := kube.EnvIsolationLabels("staging", kube.PodSecretNames(kube.CoreEnvVars(stored.Spec.EnvVars), from)); labels[kube.SubscriberLabelKey("alpha-db-conn")] == "" {
		t.Errorf("nothing in the CR names alpha-db-conn, so the addon's network policy blocks the pod: %v", from)
	}

	// The addon chart writes conn Secrets by itself: the first values and
	// every later rotation reach the env through the repair loop.
	rev := stored.Spec.SecretsRev
	secs := s.Kube.Clientset.CoreV1().Secrets("kuso")
	if _, err := secs.Create(ctx, secretOf("alpha-late-conn", map[string]string{"LATE_URL": "x", "LATE_HOST": "h"}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := secs.Update(ctx, secretOf("alpha-db-conn", map[string]string{"DATABASE_URL": "postgres://b", "PGHOST": "db2"}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	s.renewUnsetMounts(ctx)
	got, _ = storedPodEnv(t, s, "alpha-web-staging")
	if got["LATE_HOST"] != "h" || got["PGHOST"] != "db2" || got["LATE_URL"] != "" || got["DATABASE_URL"] != "" {
		t.Errorf("after the addons wrote their Secrets: %v", got)
	}
	env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if env.Spec.SecretsRev == rev {
		t.Error("pods that started before the late Secret aren't rolled")
	}
	before := env.ResourceVersion + env.Spec.SecretsRev
	s.renewUnsetMounts(ctx)
	if env, _ = s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging"); env.ResourceVersion+env.Spec.SecretsRev != before {
		t.Error("a renewal with nothing new writes the env")
	}
}

func TestUnsetVars_CronsFollowTheEnv(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := unsetFixture(t)
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "STRIPE_LIVE_KEY", "sk_live_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Kube.CreateKusoCron(ctx, "kuso", &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-nightly", Namespace: "kuso", Labels: map[string]string{labelProject: "alpha", labelService: "alpha-web"}},
		Spec:       kube.KusoCronSpec{Project: "alpha", Service: "alpha-web", EnvScope: "staging", EnvFromSecrets: []string{"alpha-web-secrets"}},
	}); err != nil {
		t.Fatal(err)
	}
	unsetVars(t, s, "STRIPE_LIVE_KEY")
	u, err := s.Kube.Dynamic.Resource(kube.GVRCrons).Namespace("kuso").Get(ctx, "alpha-web-nightly", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	from, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "envFromSecrets")
	if got := podEnvOf(t, s, nil, from); len(from) == 0 || got["STRIPE_LIVE_KEY"] != "" {
		t.Errorf("staging's cron still gets STRIPE_LIVE_KEY from %v", from)
	}
	// What decides who may read the cron compares its mounts with production's.
	c, err := s.Kube.GetKusoCron(ctx, "kuso", "alpha-web-nightly")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(c.Spec.EnvFromSecrets, "alpha-web-secrets") {
		t.Errorf("the cron reads as mounting %v, want the original Secret", c.Spec.EnvFromSecrets)
	}
}

func TestUnsetVars_ValueSetForTheEnvStays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := unsetFixture(t, secretOf("alpha-web-staging-secrets", map[string]string{"STRIPE_LIVE_KEY": "sk_test"}))
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "STRIPE_LIVE_KEY", "sk_live_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-staging", func(e *kube.KusoEnvironment) error {
		if !slices.Contains(e.Spec.EnvFromSecrets, "alpha-web-staging-secrets") {
			e.Spec.EnvFromSecrets = append(e.Spec.EnvFromSecrets, "alpha-web-staging-secrets")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	unsetVars(t, s, "STRIPE_LIVE_KEY")
	if got, from := storedPodEnv(t, s, "alpha-web-staging"); got["STRIPE_LIVE_KEY"] != "sk_test" {
		t.Errorf("STRIPE_LIVE_KEY = %q from %v, want staging's own value", got["STRIPE_LIVE_KEY"], from)
	}
}

func TestUnsetVars_RefusesWhatKusoSets(t *testing.T) {
	t.Parallel()
	s := unsetFixture(t)
	_, err := s.PatchEnvOverrides(context.Background(), "alpha", "web", "staging", PatchEnvOverridesRequest{VarsUnset: &[]string{"PORT"}})
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "PORT") {
		t.Errorf("unsetting PORT = %v, want a refusal that names it", err)
	}
}
