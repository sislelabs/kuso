package releaserun

import (
	"testing"

	"kuso/server/internal/kube"
)

func TestBuildJob_MountsWhatTheEnvMounts(t *testing.T) {
	t.Parallel()
	env := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{
		EnvFromSecrets: []string{"alpha-web-secrets"},
		Release:        &kube.KusoReleaseSpec{Command: []string{"migrate"}},
	}}
	env.Name = "alpha-web-staging"
	env.Annotations = map[string]string{"kuso.sislelabs.com/unset-mounts": `{"alpha-web-secrets":{"copy":"alpha-web-staging-1-2-secrets"}}`}
	job := (&Runner{}).buildJob(env, &kube.KusoImage{Repository: "r", Tag: "t"}, "j", 60)
	for _, c := range job.Spec.Template.Spec.Containers {
		for _, f := range c.EnvFrom {
			if f.SecretRef.Name != "alpha-web-staging-1-2-secrets" {
				t.Errorf("container %s mounts %s, want the env's filtered copy", c.Name, f.SecretRef.Name)
			}
		}
	}
}
