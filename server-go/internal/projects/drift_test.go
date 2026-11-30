package projects

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/scaledown"
)

// helm-operator lists Initialized before Deployed; a first-match read
// reported every healthy release as Pending.
func TestExtractHelmStatus_DeployedWinsOverInitialized(t *testing.T) {
	t.Parallel()
	status := map[string]any{"conditions": []any{
		map[string]any{"type": "Initialized", "status": "True"},
		map[string]any{"type": "Deployed", "status": "True", "reason": "UpgradeSuccessful"},
	}}
	if phase, _ := extractHelmStatus(status); phase != "Deployed" {
		t.Errorf("phase = %q, want Deployed", phase)
	}
	onlyInit := map[string]any{"conditions": []any{
		map[string]any{"type": "Initialized", "status": "True"},
	}}
	if phase, _ := extractHelmStatus(onlyInit); phase != "Pending" {
		t.Errorf("initialized-only phase = %q, want Pending", phase)
	}
	failed := map[string]any{"conditions": []any{
		map[string]any{"type": "Initialized", "status": "True"},
		map[string]any{"type": "Deployed", "status": "True"},
		map[string]any{"type": "ReleaseFailed", "status": "True", "message": "boom"},
	}}
	if phase, msg := extractHelmStatus(failed); phase != "Failed" || msg != "boom" {
		t.Errorf("failed = %q/%q, want Failed/boom", phase, msg)
	}
}

func envWithManagedTimes(kusoServer, helmOperator time.Time) kube.KusoEnvironment {
	return kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{
		{Manager: "helm-operator", Time: &metav1.Time{Time: helmOperator}},
		{Manager: "kuso-server", Time: &metav1.Time{Time: kusoServer}},
	}}}
}

// A spec edit that renders an identical release (sleep-only) gets no
// helm-operator write, which used to pin rolloutPending=true forever.
func TestReconcilePending_ExpiresForNoOpEdits(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 8, 20, 0, 0, 0, time.UTC)
	reconciled := now.Add(-30 * time.Minute)
	if !reconcilePending(envWithManagedTimes(now.Add(-10*time.Second), reconciled), now) {
		t.Error("fresh edit after the last reconcile should be pending")
	}
	if reconcilePending(envWithManagedTimes(now.Add(-10*time.Minute), reconciled), now) {
		t.Error("edit 10m ago with no operator write must not stay pending")
	}
	if reconcilePending(envWithManagedTimes(now.Add(-10*time.Second), now.Add(-5*time.Second)), now) {
		t.Error("edit already reconciled must not be pending")
	}
}

// A worker saved without a port gets the chart default (8080) on its env;
// drift reported a permanent "port" change nothing could reconcile.
func TestGetDrift_PortlessWorkerIsNotPending(t *testing.T) {
	t.Parallel()
	env := typedSeed(kube.GVREnvironments, "KusoEnvironment", "alpha-jobs-production",
		&kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "alpha-jobs-production",
				Namespace: "kuso",
				Labels:    map[string]string{labelProject: "alpha", labelService: "jobs", labelEnv: "production"},
			},
			Spec: kube.KusoEnvironmentSpec{
				Project: "alpha", Service: serviceCRName("alpha", "jobs"), Kind: "production",
				Branch: "main", Port: 8080, Runtime: "worker", SharedEnvKeys: []string{},
			},
		})
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "jobs", kube.KusoServiceSpec{
			Project: "alpha", Runtime: "worker", FromService: "api", SharedEnvKeys: []string{},
		}),
		env,
	)
	d, err := s.GetDrift(context.Background(), "alpha", "jobs", "")
	if err != nil {
		t.Fatalf("GetDrift: %v", err)
	}
	for _, f := range d.SpecPending {
		if f == "port" {
			t.Fatalf("SpecPending = %v, port must not drift for a portless worker", d.SpecPending)
		}
	}
}

// A slept env sits at replicaCount 0 with its pre-sleep count stashed;
// that is the sleep feature working, not a scale edit waiting to apply.
// A real scale change made while asleep must still show.
func TestGetDrift_SleepingEnvIsNotScalePending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		min      int
		preSleep string
		want     bool
	}{
		{"asleep at its normal scale", 1, "1", false},
		{"scale raised while asleep", 3, "1", true},
		{"zero replicas without the sleep marker", 1, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			min := tc.min
			ann := map[string]string{}
			if tc.preSleep != "" {
				ann[scaledown.PreSleepReplicasAnnotation] = tc.preSleep
			}
			spec := kube.KusoEnvironmentSpec{
				Project: "alpha", Service: serviceCRName("alpha", "web"), Kind: "production",
				Branch: "main", Port: 8080, Runtime: "worker", SharedEnvKeys: []string{},
				Sleep: envSleepFrom(&kube.KusoServiceSleep{Enabled: true, AfterMinutes: 30}),
			}
			spec.SetReplicaCount(0)
			env := typedSeed(kube.GVREnvironments, "KusoEnvironment", "alpha-web-production",
				&kube.KusoEnvironment{
					ObjectMeta: metav1.ObjectMeta{
						Name: "alpha-web-production", Namespace: "kuso", Annotations: ann,
						Labels: map[string]string{labelProject: "alpha", labelService: "web", labelEnv: "production"},
					},
					Spec: spec,
				})
			s := fakeService(t,
				seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
				seedService("alpha", "web", kube.KusoServiceSpec{
					Project: "alpha", Runtime: "worker", Port: 8080, SharedEnvKeys: []string{},
					Scale: &kube.KusoScaleSpec{Min: &min, Max: tc.min},
					Sleep: &kube.KusoServiceSleep{Enabled: true, AfterMinutes: 30},
				}),
				env,
			)
			d, err := s.GetDrift(context.Background(), "alpha", "web", "")
			if err != nil {
				t.Fatalf("GetDrift: %v", err)
			}
			if got := slices.Contains(d.SpecPending, "scale"); got != tc.want {
				t.Fatalf("scale pending = %v, want %v (SpecPending=%v)", got, tc.want, d.SpecPending)
			}
		})
	}
}

// An old ReplicaSet's pod that exited 0 on SIGTERM lingers as Succeeded
// with the previous image; it must not read as image drift (the sticky
// "Restart to apply" after a rollback).
func TestCompareDeploymentToEnv_IgnoresFinishedPods(t *testing.T) {
	t.Parallel()
	pod := func(name, image string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/instance": "shop-web-production"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image}}},
			Status:     corev1.PodStatus{Phase: phase},
		}
	}
	cs := kubefake.NewSimpleClientset(
		pod("new", "nginx:1.28", corev1.PodRunning),
		pod("old", "nginx:1.27", corev1.PodSucceeded),
	)
	s := New(&kube.Client{Clientset: cs}, "kuso")
	env := kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web-production"},
		Spec:       kube.KusoEnvironmentSpec{Image: &kube.KusoImage{Repository: "nginx", Tag: "1.28"}},
	}
	if got := compareDeploymentToEnv(context.Background(), s, "kuso", env); len(got) != 0 {
		t.Fatalf("podsStale = %v, want none", got)
	}
	env.Spec.Image.Tag = "1.29"
	if got := compareDeploymentToEnv(context.Background(), s, "kuso", env); len(got) != 1 || got[0] != "image" {
		t.Fatalf("podsStale = %v, want [image] when the running pod lags the spec", got)
	}
}

func TestGetDrift_ReadsTheNamedEnvironment(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Port: 9000}),
		seedEnvWithVars("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnvWithVars("alpha", "web", "staging", "dev", "alpha-web-staging"),
	)
	for env, want := range map[string]string{"": "alpha-web-production", "staging": "alpha-web-staging"} {
		d, err := s.GetDrift(context.Background(), "alpha", "web", env)
		if err != nil || d.EnvName != want {
			t.Errorf("%q: %+v, %v; want %s", env, d, err, want)
		}
		if env == "staging" && len(d.SpecPending) != 0 {
			t.Errorf("staging reports production-only drift: %v", d.SpecPending)
		}
	}
}
