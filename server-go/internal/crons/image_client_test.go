package crons

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func commandCron() *kube.KusoCron {
	return &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-old", Namespace: "kuso",
			Labels: map[string]string{"kuso.sislelabs.com/project": "alpha"}},
		Spec: kube.KusoCronSpec{Project: "alpha", Kind: "command", Schedule: "0 * * * *",
			Image: &kube.KusoImage{Repository: "alpine", Tag: "3"}},
	}
}

// A digest is stamped by build promotion and rendered by the chart; one the
// client chose reached the manifest raw (ISO-01).
func TestProjectCron_ClientCannotSetDigest(t *testing.T) {
	t.Parallel()
	const image = `{"repository":"alpine","tag":"3","digestRef":"alpine:3","digest":"sha256:0\"\n---\nkind: Pod"}`
	s := cronFakeService(t, commandCron())
	var create CreateProjectCronRequest
	if err := json.Unmarshal([]byte(`{"name":"job","kind":"command","schedule":"0 * * * *","command":["true"],"image":`+image+`}`), &create); err != nil {
		t.Fatal(err)
	}
	created, err := s.AddProject(context.Background(), "alpha", create)
	if err != nil {
		t.Fatal(err)
	}
	var patch UpdateProjectCronRequest
	if err := json.Unmarshal([]byte(`{"image":`+image+`}`), &patch); err != nil {
		t.Fatal(err)
	}
	updated, err := s.UpdateProject(context.Background(), "alpha", "old", patch)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*kube.KusoCron{created, updated} {
		if c.Spec.Image.Digest != "" || c.Spec.Image.DigestRef != "" {
			t.Errorf("%s stored a client-supplied digest: %+v", c.Name, c.Spec.Image)
		}
	}
}

// SEC-R2-3 / ISO-05: projects share the home namespace, so a pull secret is
// the caller's only when it is a registry credential of that project.
func TestProjectCron_PullSecretMustBelongToProject(t *testing.T) {
	t.Parallel()
	cred := func(project string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: project + "-regcred-ghcr-io", Namespace: "kuso", Labels: map[string]string{
				"kuso.sislelabs.com/project": project, "kuso.sislelabs.com/registry-credential": "true",
			}},
			Type: corev1.SecretTypeDockerConfigJson,
		}
	}
	for ref, want := range map[string]string{
		"beta-regcred-ghcr-io":  "",
		"kuso-registry-pull":    "",
		"alpha-regcred-ghcr-io": "alpha-regcred-ghcr-io",
		"ghcr.io":               "alpha-regcred-ghcr-io",
	} {
		img := &ImageRef{Repository: "ghcr.io/b/private", Tag: "1", PullSecret: ref}
		s := cronFakeService(t, commandCron())
		s.Kube.Clientset = k8sfake.NewSimpleClientset(cred("alpha"), cred("beta"),
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-registry-pull", Namespace: "kuso"}})
		created, err := s.AddProject(context.Background(), "alpha", CreateProjectCronRequest{
			Name: "job", Kind: "command", Schedule: "0 * * * *", Command: []string{"true"}, Image: img})
		updated, uerr := s.UpdateProject(context.Background(), "alpha", "old", UpdateProjectCronRequest{Image: img})
		if want == "" {
			if !errors.Is(err, ErrInvalid) || !errors.Is(uerr, ErrInvalid) {
				t.Errorf("pullSecret %q: create %v, update %v; want both ErrInvalid", ref, err, uerr)
			}
			continue
		}
		if err != nil || uerr != nil {
			t.Fatalf("pullSecret %q: create %v, update %v", ref, err, uerr)
		}
		if created.Spec.Image.PullSecret != want || updated.Spec.Image.PullSecret != want {
			t.Errorf("pullSecret %q stored as %q / %q, want %q", ref, created.Spec.Image.PullSecret, updated.Spec.Image.PullSecret, want)
		}
	}
}
