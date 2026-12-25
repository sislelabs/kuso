package releaserun

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"kuso/server/internal/kube"
)

func TestReleaseJob_AnyImageTagMakesAValidJob(t *testing.T) {
	t.Parallel()
	for _, tag := range []string{"1.2.3", "_nightly", "v1.2.3-", "build-" + strings.Repeat("a", 64)} {
		env := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso"},
			Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Release: &kube.KusoReleaseSpec{Command: []string{"migrate"}}}}
		job := New(nil).buildJob(env, &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: tag}, "j", 60)
		for k, v := range job.Labels {
			if errs := validation.IsValidLabelValue(v); len(errs) > 0 {
				t.Errorf("tag %q: label %s=%q: %v", tag, k, v, errs)
			}
		}
		if got := job.Annotations["kuso.sislelabs.com/release-tag"]; got != tag {
			t.Errorf("tag annotation = %q, want %q", got, tag)
		}
	}
}
