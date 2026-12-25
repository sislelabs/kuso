package projects

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func cronFrom(t *testing.T, s *Service) ([]string, map[string]string) {
	t.Helper()
	u, err := s.Kube.Dynamic.Resource(kube.GVRCrons).Namespace("kuso").Get(context.Background(), "alpha-web-nightly", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	from, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "envFromSecrets")
	return from, podEnvOf(t, s, nil, from)
}

// The cron write fails once; does the repair loop ever fix the cron?
func TestUnsetVar_CronIsRepairedAfterAFailedWrite(t *testing.T) {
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
	var failed atomic.Bool
	s.Kube.Dynamic.(*dynfake.FakeDynamicClient).PrependReactor("update", "kusocrons", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failed.CompareAndSwap(false, true) {
			return true, nil, errors.New("etcdserver: request timed out")
		}
		return false, nil, nil
	})
	_, err := s.PatchEnvOverrides(ctx, "alpha", "web", "staging", PatchEnvOverridesRequest{VarsUnset: &[]string{"STRIPE_LIVE_KEY"}})
	if err == nil {
		t.Fatal("the failed cron write went unreported")
	}
	for i := range 40 {
		s.repairPropagation(ctx, time.Now().Add(time.Duration(i)*30*time.Second))
		s.renewUnsetMounts(ctx)
	}
	from, got := cronFrom(t, s)
	if v, ok := got["STRIPE_LIVE_KEY"]; ok {
		t.Errorf("after 40 repair passes (20 min) staging's cron still gets STRIPE_LIVE_KEY=%s from %v", v, from)
	}
}

// The leader's renewal read the Secret before another replica's `env set`.
func TestUnsetVar_RenewalKeepsAValueSavedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := unsetFixture(t)
	for k, v := range map[string]string{"STRIPE_LIVE_KEY": "x", "API_TOKEN": "v1"} {
		if _, err := s.SetEnvValue(ctx, "alpha", "web", k, v); err != nil {
			t.Fatal(err)
		}
	}
	unsetVars(t, s, "STRIPE_LIVE_KEY")
	cs := s.Kube.Clientset.(*fake.Clientset)
	gvr := corev1.SchemeGroupVersion.WithResource("secrets")
	_, from := storedPodEnv(t, s, "alpha-web-staging")
	set := func(name, v string) {
		o, err := cs.Tracker().Get(gvr, "kuso", name)
		if err != nil {
			t.Error(err)
			return
		}
		c := o.(*corev1.Secret).DeepCopy()
		if c.Data["API_TOKEN"] != nil {
			c.Data["API_TOKEN"] = []byte(v)
			if err := cs.Tracker().Update(gvr, c, "kuso"); err != nil {
				t.Error(err)
			}
		}
	}
	var armed atomic.Bool
	var rev string
	cs.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.GetAction).GetName() != "alpha-web-secrets" || !armed.CompareAndSwap(true, false) {
			return false, nil, nil
		}
		obj, err := cs.Tracker().Get(gvr, "kuso", "alpha-web-secrets")
		old := obj.(*corev1.Secret).DeepCopy()
		// What the other replica's `env set API_TOKEN=v2` leaves: Secret, copy, bumped rev.
		set("alpha-web-secrets", "v2")
		for _, f := range from {
			set(f, "v2")
		}
		return true, old, err
	})
	armed.Store(true)
	s.renewUnsetMounts(ctx)
	// The other replica's own write: its copies were settled before the leader's.
	u, _ := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Get(ctx, "alpha-web-staging", metav1.GetOptions{})
	_ = unstructured.SetNestedField(u.Object, "rev-of-v2", "spec", "secretsRev")
	if _, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Update(ctx, u, metav1.UpdateOptions{}); err != nil {
		t.Error(err)
	}
	e, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	rev = e.Spec.SecretsRev
	vals, _ := storedPodEnv(t, s, "alpha-web-staging")
	if vals["API_TOKEN"] != "v2" {
		t.Errorf("pods the save is rolling (rev %s) start with API_TOKEN=%s", rev, vals["API_TOKEN"])
	}
}

// Creating an env with unset variables fails after the copies are written.
func TestUnsetVar_FailedCreateLeavesNoCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := unsetFixture(t)
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "STRIPE_LIVE_KEY", "x"); err != nil {
		t.Fatal(err)
	}
	s.Kube.Dynamic.(*dynfake.FakeDynamicClient).PrependReactor("create", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("exceeded quota")
	})
	_, err := s.Kube.CreateKusoEnvironment(ctx, "kuso", &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-pr-1"},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", EnvFromSecrets: []string{"alpha-web-secrets"}, Overrides: &kube.KusoEnvOverrides{VarsUnset: []string{"STRIPE_LIVE_KEY"}}}})
	if err == nil {
		t.Fatal("the create went through")
	}
	l, _ := s.Kube.Clientset.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{})
	for _, x := range l.Items {
		if strings.HasPrefix(x.Name, "alpha-web-pr-1-") {
			t.Errorf("%s is left behind", x.Name)
		}
	}
}

// A replica of the previous release appends the Secret it doesn't see mounted.
func TestUnsetVar_OriginalNextToItsCopyIsRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := unsetFixture(t, secretOf("alpha-db-conn", map[string]string{"DATABASE_URL": "postgres://addon"}))
	for k, v := range map[string]string{"STRIPE_LIVE_KEY": "x", "DATABASE_URL": "postgres://service"} {
		if _, err := s.SetEnvValue(ctx, "alpha", "web", k, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-staging", func(e *kube.KusoEnvironment) error {
		e.Spec.EnvFromSecrets = []string{"alpha-web-secrets", "alpha-db-conn"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	unsetVars(t, s, "STRIPE_LIVE_KEY")
	u, _ := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Get(ctx, "alpha-web-staging", metav1.GetOptions{})
	l, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "envFromSecrets")
	_ = unstructured.SetNestedStringSlice(u.Object, append(l, "alpha-web-secrets"), "spec", "envFromSecrets")
	_, _ = s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Update(ctx, u, metav1.UpdateOptions{})
	s.renewUnsetMounts(ctx)
	v, from := storedPodEnv(t, s, "alpha-web-staging")
	if v["STRIPE_LIVE_KEY"] != "" || slices.Contains(from, "alpha-web-secrets") || v["DATABASE_URL"] != "postgres://addon" {
		t.Errorf("the pod gets %v from %v", v, from)
	}
}

// Anything that puts the original back in the stored list (an older
// replica's addon refresh, kubectl): does the 30 s repair or a user's save see it?
func TestUnsetVar_OriginalInPlaceOfItsCopyIsReplaced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := unsetFixture(t)
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "STRIPE_LIVE_KEY", "sk_live"); err != nil {
		t.Fatal(err)
	}
	unsetVars(t, s, "STRIPE_LIVE_KEY")
	c := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso")
	u, _ := c.Get(ctx, "alpha-web-staging", metav1.GetOptions{})
	_ = unstructured.SetNestedStringSlice(u.Object, []string{"alpha-web-secrets"}, "spec", "envFromSecrets")
	_, _ = c.Update(ctx, u, metav1.UpdateOptions{})
	leak := func(when string) {
		v, from := storedPodEnv(t, s, "alpha-web-staging")
		if v["STRIPE_LIVE_KEY"] != "" {
			t.Errorf("%s: pod gets the unset STRIPE_LIVE_KEY from %v", when, from)
		} else {
			t.Logf("%s: fixed, %v", when, from)
		}
	}
	for range 5 {
		s.renewUnsetMounts(ctx)
	}
	leak("5 repair passes")
	unsetVars(t, s, "STRIPE_LIVE_KEY")
	leak("the user unsets it again")
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "OTHER", "1"); err != nil {
		t.Fatal(err)
	}
	leak("env set of another variable")
}

func TestUnsetVar_CronMountingTheOriginalIsRepaired(t *testing.T) {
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
	c := s.Kube.Dynamic.Resource(kube.GVRCrons).Namespace("kuso")
	u, err := c.Get(ctx, "alpha-web-nightly", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedStringSlice(u.Object, []string{"alpha-web-secrets"}, "spec", "envFromSecrets"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Update(ctx, u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	s.renewUnsetMounts(ctx)
	if from, got := cronFrom(t, s); got["STRIPE_LIVE_KEY"] != "" {
		t.Errorf("staging's cron still gets STRIPE_LIVE_KEY from %v", from)
	}
}
