package builds

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

type fakeArchs map[string][]string

func (f fakeArchs) Archs(_ context.Context, repository, tag string, _ []byte) []string {
	return f[repository+":"+tag]
}

func TestImageArchs_FollowPromoteAndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedService("alpha", "web"), seedProductionEnv("alpha", "web"),
		seedSucceededBuild("alpha", "web", "alpha-web-old", "reg/alpha/web", "old"))
	s.Archs = fakeArchs{"reg/alpha/web:old": {"amd64"}}
	p := &Poller{Svc: s, Logger: slog.Default()}
	runsOn := func() []string {
		t.Helper()
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
		if err != nil {
			t.Fatal(err)
		}
		return e.Spec.Image.RunsOn()
	}

	// The registry doesn't know this one; the build Job says where it ran.
	b := &kube.KusoBuild{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-new"}, Spec: kube.KusoBuildSpec{Image: &kube.KusoImage{Repository: "reg/alpha/web", Tag: "new"}}}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: b.Name, Annotations: map[string]string{AnnBuildArch: "arm64"}}}
	if _, err := s.Kube.Clientset.BatchV1().Jobs("kuso").Create(ctx, job, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.promoteEnvImageCAS(ctx, "kuso", "alpha-web-production", b.Name, "2026-12-29T10:00:00Z", p.pinnedImage(ctx, "kuso", b)); err != nil {
		t.Fatal(err)
	}
	if got := runsOn(); !slices.Equal(got, []string{"arm64"}) {
		t.Fatalf("after promote: %v", got)
	}
	if _, err := s.Rollback(ctx, "alpha", "web", "production", "alpha-web-old", RollbackOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := runsOn(); !slices.Equal(got, []string{"amd64"}) {
		t.Fatalf("after rollback: %v, want the old image's", got)
	}
}
