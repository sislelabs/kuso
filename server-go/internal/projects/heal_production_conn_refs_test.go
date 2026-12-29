package projects

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// ISO-R6-1: a variable an isolated environment holds into a production
// addon it doesn't mount, from before the rule, is dropped the way the mount
// would be. Environments that share production keep theirs.
func TestHealProductionConnRefs(t *testing.T) {
	t.Parallel()
	ref := []kube.KusoEnvVar{
		{Name: "CH_URL", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "alpha-ch-conn", "key": "URL"}}},
		{Name: "PLAIN", Value: "x"},
	}
	env := func(name, scope string, owns bool, from ...string) seed {
		e := &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{
				kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: scope}},
			Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", EnvVars: ref, EnvFromSecrets: from},
		}
		if owns {
			e.Annotations = map[string]string{addons.AnnotationOwnAddons: "true"}
		}
		return typedSeed(kube.GVREnvironments, "KusoEnvironment", name, e)
	}
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		typedSeed(kube.GVRAddons, "KusoAddon", "alpha-ch", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-ch", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
			Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "clickhouse"}}),
		env("alpha-web-production", "production", false),
		env("alpha-web-uat", "uat", true),
		env("alpha-web-uat2", "uat2", true, "alpha-ch-conn"),
		env("alpha-web-staging", "staging", false),
	)
	s.HealProductionConnRefs(context.Background(), nil)
	for name, want := range map[string]int{"alpha-web-production": 2, "alpha-web-uat": 1, "alpha-web-uat2": 2, "alpha-web-staging": 2} {
		e, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		if len(e.Spec.EnvVars) != want {
			t.Errorf("%s: vars = %+v, want %d", name, e.Spec.EnvVars, want)
		}
	}
}
