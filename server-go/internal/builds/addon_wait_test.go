package builds

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// The first deploy next to a new database waits until the database is up;
// one that never comes up stops holding it after a while, and an env that
// already serves a version never waits.
func TestPromote_FirstDeployWaitsForANewAddon(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		age      time.Duration
		ready    int32
		deployed bool
		waits    bool
	}{
		"image still pulling": {age: 40 * time.Second, waits: true},
		"up":                  {age: 40 * time.Second, ready: 1},
		"never came up":       {age: time.Hour},
		"already deployed":    {age: 40 * time.Second, deployed: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			b := &kube.KusoBuild{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-abc", Namespace: "kuso", CreationTimestamp: metav1.Now()},
				Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-api", Branch: "main", Ref: "abc",
					Image: &kube.KusoImage{Repository: "registry/alpha/api", Tag: "abc"}},
			}
			env := &kube.KusoEnvironment{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-production", Namespace: "kuso",
					Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "api", kube.LabelEnv: "production"}},
				Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-api", Branch: "main", EnvFromSecrets: []string{"alpha-api-secrets", "alpha-db-conn"}},
			}
			if tc.deployed {
				env.Spec.Image = &kube.KusoImage{Repository: "registry/alpha/api", Tag: "old"}
			}
			s := fakeService(t, seedBuild(b), seedService("alpha", "api"), typedSeed(kube.GVREnvironments, "KusoEnvironment", env))
			if _, err := s.Kube.Clientset.AppsV1().StatefulSets("kuso").Create(ctx, &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", CreationTimestamp: metav1.NewTime(time.Now().Add(-tc.age))},
				Status:     appsv1.StatefulSetStatus{ReadyReplicas: tc.ready},
			}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			p := &Poller{Svc: s, Interval: time.Hour}
			_, err := p.promoteImageCount(ctx, "kuso", b)
			if waits := errors.Is(err, errAddonStarting); waits != tc.waits || (err != nil && !waits) {
				t.Fatalf("err = %v, want waiting = %v", err, tc.waits)
			}
			wantReason := ""
			if tc.waits {
				wantReason = "db to start"
			}
			if got := WaitingFor(b); got != wantReason {
				t.Errorf("waiting for %q, want %q", got, wantReason)
			}
			got, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-production")
			if err != nil {
				t.Fatal(err)
			}
			if live := got.Spec.Image != nil && got.Spec.Image.Tag == "abc"; live == tc.waits {
				t.Errorf("image = %+v, want promoted = %v", got.Spec.Image, !tc.waits)
			}
		})
	}
}
