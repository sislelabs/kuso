package builds

import (
	"context"
	"errors"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
)

// Promoting staging into production runs the build of web's env-group copy
// (web-staging) there. web's history has to find it, and the copy builds
// production served before (H2).
func TestPromotionIndex_ServedCopyImages(t *testing.T) {
	t.Parallel()
	copyRepo := ServiceRepo("alpha", "web-staging")
	prod := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-web-production", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "production"},
			Annotations: map[string]string{
				annPromotedBuild:           "alpha-web-staging-b2",
				imagerelease.AnnLiveImages: `{"since":"2026-11-01T00:00:00Z","refs":["` + copyRepo + `:t1"]}`,
			},
		},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Image: &kube.KusoImage{Repository: copyRepo, Tag: "t2"}},
	}
	copySvc := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-staging", Namespace: "kuso",
			Labels:      map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: "staging"},
			Annotations: map[string]string{"kuso.sislelabs.com/env-group-source-service": "alpha-web"}},
		Spec: kube.KusoServiceSpec{Project: "alpha"},
	}
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		typedSeed(kube.GVRServices, "KusoService", copySvc),
		typedSeed(kube.GVREnvironments, "KusoEnvironment", prod),
	)
	ctx := context.Background()
	copies, err := s.Copies(ctx, "alpha", "web")
	if err != nil || !slices.Equal(copies, []string{"web-staging"}) {
		t.Fatalf("Copies = %v, %v", copies, err)
	}
	idx, err := s.PromotionIndex(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	for tag, want := range map[string]bool{"t2": true, "t1": true, "t9": false} {
		if got := idx.Served(copyRepo, tag); got != want {
			t.Errorf("Served(%s) = %v, want %v", tag, got, want)
		}
	}
}

// Production can go back to a copy's build it served before, without
// force; one it never ran stays behind a promotion.
func TestRollback_ToACopysBuildProductionServed(t *testing.T) {
	t.Parallel()
	copyRepo := ServiceRepo("alpha", "web-staging")
	prod := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "alpha-web-production", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "production"},
			Annotations: map[string]string{
				imagerelease.AnnLiveImages: `{"since":"2026-11-01T00:00:00Z","refs":["` + copyRepo + `:t1"]}`,
			},
		},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production", Branch: "main",
			Image: &kube.KusoImage{Repository: copyRepo, Tag: "t2"}},
	}
	copySvc := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-staging", Namespace: "kuso",
			Labels:      map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: "staging"},
			Annotations: map[string]string{"kuso.sislelabs.com/env-group-source-service": "alpha-web"}},
		Spec: kube.KusoServiceSpec{Project: "alpha"},
	}
	staging := func(name, tag string) seed {
		b := &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Annotations: map[string]string{annPhase: "succeeded"}},
			Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web-staging", Branch: "develop", Image: &kube.KusoImage{Repository: copyRepo, Tag: tag}},
		}
		return seedBuild(b)
	}
	other := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-b1", Namespace: "kuso", Annotations: map[string]string{annPhase: "succeeded"}},
		Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-api", Branch: "main", Image: &kube.KusoImage{Repository: ServiceRepo("alpha", "api"), Tag: "a1"}},
	}
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"),
		seedService("alpha", "api"),
		typedSeed(kube.GVRServices, "KusoService", copySvc),
		typedSeed(kube.GVREnvironments, "KusoEnvironment", prod),
		staging("alpha-web-staging-b1", "t1"),
		staging("alpha-web-staging-b9", "t9"),
		seedBuild(other),
	)
	ctx := context.Background()
	if _, err := s.Rollback(ctx, "alpha", "web", "production", "alpha-web-staging-b9", RollbackOptions{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a copy build production never ran: %v", err)
	}
	if _, err := s.Rollback(ctx, "alpha", "web", "production", "alpha-api-b1", RollbackOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another service's build: %v", err)
	}
	env, err := s.Rollback(ctx, "alpha", "web", "production", "alpha-web-staging-b1", RollbackOptions{})
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if env.Spec.Image.TagRef() != copyRepo+":t1" || env.Annotations[annPromotedBuild] != "alpha-web-staging-b1" {
		t.Errorf("env = %s, promoted %q", env.Spec.Image.TagRef(), env.Annotations[annPromotedBuild])
	}
}
