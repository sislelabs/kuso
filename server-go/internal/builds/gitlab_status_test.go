package builds

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

const glRepoURL = "https://gitlab.example.com/acme/shop.git"

func gitlabBuild(name, phase string, extra map[string]string) *kube.KusoBuild {
	b := githubBuild(name, "main", phase, extra)
	b.Spec.GithubInstallationID = 0
	b.Spec.Repo = &kube.KusoRepoRef{URL: glRepoURL, Provider: "gitlab", TokenSecret: "shop-web-repo-token"}
	return b
}

func seedRepoToken(t *testing.T, svc *Service) {
	t.Helper()
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web-repo-token", Namespace: "kuso"},
		Data:       map[string][]byte{kube.RepoTokenSecretKey: []byte("glpat-123")},
	}
	if _, err := svc.Kube.Clientset.CoreV1().Secrets("kuso").Create(context.Background(), sec, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestCommitStatus_GitLabBuildPostsWithTheStoredToken(t *testing.T) {
	t.Parallel()
	svc := fakeService(t,
		seedProject("shop", "main", glRepoURL, 0),
		seedProductionEnv("shop", "web"),
		seedBuild(gitlabBuild("b1", "running", nil)),
	)
	seedRepoToken(t, svc)
	rep := &fakeStatusReporter{}
	syncOnce(t, &Poller{Svc: svc, CommitStatuses: rep})
	posts := rep.snapshot()
	if len(posts) != 1 {
		t.Fatalf("posts = %+v", posts)
	}
	got := posts[0]
	if got.Provider != kube.ProviderGitLab || got.RepoURL != glRepoURL || got.Token != "glpat-123" ||
		got.SHA != testSHA || got.State != "pending" || got.Context != "kuso/web" {
		t.Fatalf("post = %+v", got)
	}
}

type fakeGitLabCI struct {
	fakeCIChecker
	verdict CIVerdict
	err     error
	token   string
}

func (f *fakeGitLabCI) CheckGitLabCI(_ context.Context, repoURL, token, sha string) (CIVerdict, error) {
	f.token = token
	return f.verdict, f.err
}

func TestCreate_WaitForCI_GitLabWebhookBuildIsHeld(t *testing.T) {
	t.Parallel()
	s := &kube.KusoService{}
	s.Name, s.Namespace = "shop-web", "kuso"
	s.Spec = kube.KusoServiceSpec{Project: "shop", WaitForCI: true,
		Repo: &kube.KusoRepoRef{URL: glRepoURL, Path: ".", TokenSecret: "shop-web-repo-token"}}
	svc := fakeService(t, seedProject("shop", "main", glRepoURL, 0), typedSeed(kube.GVRServices, "KusoService", s))
	seedRepoToken(t, svc)
	svc.CI = &fakeGitLabCI{}
	b, err := svc.Create(context.Background(), "shop", "web", CreateBuildRequest{Branch: "main", Ref: testSHA, TriggeredBy: "webhook"})
	if err != nil {
		t.Fatal(err)
	}
	if b.Annotations[annCIGate] != ciGateWaiting {
		t.Fatalf("GitLab webhook build not held for CI: gate=%q", b.Annotations[annCIGate])
	}
}

func TestCIGate_GitLab(t *testing.T) {
	t.Parallel()
	cases := []struct {
		verdict   CIVerdict
		err       error
		wantGate  string
		wantPhase string
	}{
		{CIVerdict{State: CIPending}, nil, ciGateWaiting, "queued"},
		{CIVerdict{State: CISuccess}, nil, ciGatePassed, "queued"},
		{CIVerdict{State: CIFailure, Failed: "test"}, nil, ciGateFailed, "cancelled"},
		{CIVerdict{}, fmt.Errorf("%w: 401", ErrCIUnreadable), ciGatePassed, "queued"},
		{CIVerdict{}, errors.New("timeout"), ciGateWaiting, "queued"},
	}
	for i, c := range cases {
		b := gitlabBuild("b1", "queued", map[string]string{annCIGate: ciGateWaiting, annCIGateSince: time.Now().UTC().Format(time.RFC3339)})
		svc := fakeService(t, seedProject("shop", "main", glRepoURL, 0), seedBuild(b))
		seedRepoToken(t, svc)
		ci := &fakeGitLabCI{verdict: c.verdict, err: c.err}
		svc.CI = ci
		got := evalGate(t, &Poller{Svc: svc}, "b1")
		if got.Annotations[annCIGate] != c.wantGate || buildPhase(got) != c.wantPhase {
			t.Errorf("case %d: gate=%q phase=%q, want %q/%q", i, got.Annotations[annCIGate], buildPhase(got), c.wantGate, c.wantPhase)
		}
		if ci.token != "glpat-123" {
			t.Errorf("case %d: checked with token %q", i, ci.token)
		}
	}
}
