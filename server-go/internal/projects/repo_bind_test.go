package projects

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

// Sending the repo again is how a user accepts a new repository that took
// the name of the one kuso knew.
func TestSavingTheRepoAcceptsWhatHasTheNameNow(t *testing.T) {
	t.Parallel()
	const url = "https://github.com/acme/web"
	bound := map[string]string{kube.AnnotationGithubRepo: "acme/web#7", "other": "kept"}
	proj := seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: url, DefaultBranch: "main"}})
	proj.obj.SetAnnotations(bound)
	svc := seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Repo: &kube.KusoRepoRef{URL: url}, Runtime: "dockerfile", Port: 8080})
	svc.obj.SetAnnotations(bound)
	s := fakeService(t, proj, svc, seedEnv("alpha", "web", "production", "main", "alpha-web-production"))
	ctx := context.Background()

	port := int32(8081)
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Port: &port}); err != nil {
		t.Fatal(err)
	}
	cur, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-web")
	if err != nil {
		t.Fatal(err)
	}
	if kube.BoundGithubRepoID(cur.Annotations, url) != 7 {
		t.Fatalf("an unrelated edit dropped the recorded repository: %v", cur.Annotations)
	}

	// A branch change, which a kuso.yml can bring too, accepts nothing.
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Repo: &PatchRepoRequest{URL: url, Branch: "next"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{DefaultRepo: &CreateProjectRepoSpec{URL: url, DefaultBranch: "next"}}); err != nil {
		t.Fatal(err)
	}
	// Nor does a new credential or installation.
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Repo: &PatchRepoRequest{URL: url, Branch: "next", InstallationID: 42}}); err != nil {
		t.Fatal(err)
	}
	if cur, err = s.Kube.GetKusoService(ctx, "kuso", "alpha-web"); err != nil {
		t.Fatal(err)
	}
	p, err := s.Kube.GetKusoProject(ctx, "kuso", "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if kube.BoundGithubRepoID(cur.Annotations, url) != 7 || kube.BoundGithubRepoID(p.Annotations, url) != 7 {
		t.Fatalf("a branch change dropped the recorded repository: %v, %v", cur.Annotations, p.Annotations)
	}

	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Repo: &PatchRepoRequest{URL: url, Branch: "next"}}); err != nil {
		t.Fatal(err)
	}
	if cur, err = s.Kube.GetKusoService(ctx, "kuso", "alpha-web"); err != nil {
		t.Fatal(err)
	}
	if id := kube.BoundGithubRepoID(cur.Annotations, url); id != 0 || cur.Annotations["other"] != "kept" {
		t.Errorf("service annotations = %v", cur.Annotations)
	}

	if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{DefaultRepo: &CreateProjectRepoSpec{URL: url}}); err != nil {
		t.Fatal(err)
	}
	if p, err = s.Kube.GetKusoProject(ctx, "kuso", "alpha"); err != nil {
		t.Fatal(err)
	}
	if id := kube.BoundGithubRepoID(p.Annotations, url); id != 0 || p.Annotations["other"] != "kept" {
		t.Errorf("project annotations = %v", p.Annotations)
	}
}
