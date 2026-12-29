package handlers

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func TestRestartMessageNamesAGroupCopyByItsGroup(t *testing.T) {
	t.Parallel()
	copyEnv := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web-staging-production", Labels: map[string]string{kube.LabelEnv: "staging"},
			Annotations: map[string]string{kube.AnnEnvGroupSource: "shop-web"}},
		Spec: kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web-staging"},
	}
	if got, want := restartMessage("shop", copyEnv), "restarted staging (deployment shop-web-staging-production) without a build"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	prod := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "shop-web-production"}, Spec: kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web"}}
	if got := restartMessage("shop", prod); got != "restarted production (deployment shop-web-production) without a build" {
		t.Errorf("unlabelled production: %q", got)
	}
}
