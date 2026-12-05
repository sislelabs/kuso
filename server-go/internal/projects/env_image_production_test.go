package projects

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func mountsServiceSecret(e *kube.KusoEnvironment) {
	e.Spec.EnvFromSecrets = []string{"alpha-web-secrets"}
}

// S9h-1: an editor picks no code that runs with production's secrets.
func TestDeployEnvImage_EditorTagRunsWithProductionSecrets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	prod := func(e *kube.KusoEnvironment) {
		mountsServiceSecret(e)
		liveOn("ghcr.io/acme/web:v0", "ghcr.io/acme/web:v1")(e)
	}
	mk := func() *Service {
		s := imageDeployService(t, prod, mountsServiceSecret)
		s.Images = &fakeRegistry{digests: map[string]string{"ghcr.io/acme/web:v0": digestA, "ghcr.io/acme/web:v9": digestB}}
		return s
	}

	s := mk()
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v9"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("editor, tag production never ran: %v", err)
	}
	if got := envByName(t, s, "alpha", "web")["alpha-web-staging"].Spec.Image.Tag; got != "v1" {
		t.Errorf("refused deploy left staging on %s", got)
	}
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v0@" + digestB}); !errors.Is(err, ErrForbidden) {
		t.Errorf("editor, production's tag pinned to another manifest: %v", err)
	}
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v0"}); err != nil {
		t.Errorf("editor, tag production ran: %v", err)
	}
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v9", AllowExec: true}); err != nil {
		t.Errorf("admin: %v", err)
	}
	if _, err := mk().DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v9", DeployHook: true}); err != nil {
		t.Errorf("deploy hook: %v", err)
	}

	// Without production's secrets, staging takes any tag.
	s = imageDeployService(t, prod, nil)
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v9"}); err != nil {
		t.Errorf("editor, staging without production's secrets: %v", err)
	}
	for _, shared := range []string{"alpha-shared", "kuso-instance-shared"} {
		s = imageDeployService(t, prod, func(e *kube.KusoEnvironment) {
			e.Spec.EnvVars = []kube.KusoEnvVar{{Name: "X", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": shared, "key": "X"}}}}
		})
		if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v9"}); !errors.Is(err, ErrForbidden) {
			t.Errorf("editor, staging reading %s: %v", shared, err)
		}
	}
}

func TestPromoteImage_EditorIntoProductionNeedsARunTag(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	prod := liveOn("ghcr.io/acme/web:v0")
	staging := func(tag string) func(*kube.KusoEnvironment) {
		return func(e *kube.KusoEnvironment) {
			e.Spec.Image.Tag = tag
			liveOn("ghcr.io/acme/web:" + tag)(e)
		}
	}
	s := imageDeployService(t, prod, staging("v9"))
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("editor, tag production never ran: %v", err)
	}
	if got := envByName(t, s, "alpha", "web")["alpha-web-production"].Spec.Image.Tag; got != "v1" {
		t.Errorf("refused promotion left production on %s", got)
	}
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", AllowExec: true}); err != nil {
		t.Errorf("admin: %v", err)
	}
	s = imageDeployService(t, prod, staging("v0"))
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging"}); err != nil {
		t.Errorf("editor, tag production ran: %v", err)
	}
}

// An env group's copy runs with production's values when a project admin
// made it with them; an editor's copy starts empty.
func TestDeployEnvImage_EditorEnvGroupCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		value   string
		refused bool
	}{
		{"copied production's value", "prod-token", true},
		{"left empty", "", false},
	} {
		s := fakeService(t,
			seedProject("alpha", kube.KusoProjectSpec{}),
			seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "image", Image: &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: "v1"}}),
			typedSeed(kube.GVRServices, "KusoService", "alpha-web-staging", &kube.KusoService{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-staging", Namespace: "kuso", Labels: map[string]string{labelProject: "alpha", labelService: "web-staging", labelEnv: "staging"}},
				Spec:       kube.KusoServiceSpec{Project: "alpha", Runtime: "image", Image: &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: "v1"}},
			}),
			imageEnv("alpha-web-production", "production", "v1", mountsServiceSecret),
			imageEnv("alpha-web-staging-production", "staging", "v1", func(e *kube.KusoEnvironment) {
				e.Spec.Service = "alpha-web-staging"
				e.Labels[labelService] = "web-staging"
				e.Annotations[annEnvGroupSource] = "alpha-web"
				e.Spec.EnvFromSecrets = []string{"alpha-web-staging-secrets"}
			}),
		)
		sec := func(name, v string) *corev1.Secret {
			return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Data: map[string][]byte{"TOKEN": []byte(v)}}
		}
		s.Kube.Clientset = k8sfake.NewSimpleClientset(sec("alpha-web-secrets", "prod-token"), sec("alpha-web-staging-secrets", tc.value))
		_, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v9"})
		if refused := errors.Is(err, ErrForbidden); refused != tc.refused {
			t.Errorf("%s: %v, want refused=%v", tc.name, err, tc.refused)
		}
	}
}
