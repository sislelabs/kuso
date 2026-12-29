package projects

import (
	"context"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func TestDeleteEnvironment_ReportsAPreviewRemoved(t *testing.T) {
	t.Parallel()
	env := func(name, scope, kind string) seed {
		return typedSeed(kube.GVREnvironments, "KusoEnvironment", name, &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{labelProject: "shop", labelEnv: scope}},
			Spec:       kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web", Kind: kind},
		})
	}
	s, _, _ := newCascadeFixture(t, []seed{seedProject("shop", kube.KusoProjectSpec{}),
		env("shop-web-pr-7", "preview-pr-7", "preview"), env("shop-web-staging", "staging", "production")})
	var got []string
	s.PreviewRemoved = func(_ context.Context, project, env string, services []string) error {
		got = append(got, project+" "+env+" "+strings.Join(services, ","))
		return nil
	}
	for _, name := range []string{"shop-web-pr-7", "shop-web-staging"} {
		if err := s.DeleteEnvironment(context.Background(), "shop", name); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"shop preview-pr-7 web"}; !slices.Equal(got, want) {
		t.Errorf("removed = %q, want %q", got, want)
	}
}
