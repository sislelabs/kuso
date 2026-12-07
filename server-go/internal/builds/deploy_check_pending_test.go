package builds

import (
	"context"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

type fakeDeployVerdicts struct {
	mu   sync.Mutex
	rows map[string][]db.DeployVerdict
}

func (f *fakeDeployVerdicts) DeployVerdictsByBuild(_ context.Context, _, _ string, builds []string) (map[string][]db.DeployVerdict, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]db.DeployVerdict{}
	for _, b := range builds {
		if vs, ok := f.rows[b]; ok {
			out[b] = vs
		}
	}
	return out, nil
}

func seedPRPreviewEnv(project, service, branch string) seed {
	e := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      project + "-" + service + "-pr-7",
			Namespace: "kuso",
			Labels: map[string]string{
				kube.LabelProject: project,
				kube.LabelService: service,
				kube.LabelEnv:     "preview-pr-7",
			},
		},
		Spec: kube.KusoEnvironmentSpec{Project: project, Service: project + "-" + service, Branch: branch, Kind: "preview",
			PullRequest: &kube.KusoPullRequest{Number: 7, HeadRef: branch}},
	}
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", e)
}

func deployCheckPosts(posts []CommitStatus) []CommitStatus {
	var out []CommitStatus
	for _, s := range posts {
		if s.Context == "kuso/web deploy check" {
			out = append(out, s)
		}
	}
	return out
}

func TestDesiredDeployCheck_PendingForBumpPreview(t *testing.T) {
	svc := fakeService(t,
		seedProject("shop", "main", "https://github.com/acme/shop", 42),
		seedProductionEnv("shop", "web"),
		seedPRPreviewEnv("shop", "web", "renovate/next-15.x"),
		seedBuild(githubBuild("b1", "renovate/next-15.x", "succeeded", nil)),
	)
	rep := &fakeStatusReporter{}
	p := &Poller{Svc: svc, CommitStatuses: rep, DeployVerdicts: &fakeDeployVerdicts{}}
	syncOnce(t, p)
	syncOnce(t, p)

	got := deployCheckPosts(rep.snapshot())
	if len(got) != 1 {
		t.Fatalf("deploy check posts = %+v, want exactly one", got)
	}
	if got[0].State != "pending" || got[0].Description != "Waiting for the deploy check" {
		t.Errorf("post = %+v", got[0])
	}
	if got[0].Owner != "acme" || got[0].Repo != "shop" || got[0].SHA != testSHA || got[0].InstallationID != 42 {
		t.Errorf("target %s/%s@%s inst=%d", got[0].Owner, got[0].Repo, got[0].SHA, got[0].InstallationID)
	}
	b, _ := svc.Kube.GetKusoBuild(context.Background(), "kuso", "b1")
	if b.Annotations[annDeployCheckPending] != "posted" {
		t.Errorf("annotation = %q, want posted", b.Annotations[annDeployCheckPending])
	}
}

func TestDesiredDeployCheck_SkipsWhenDecided(t *testing.T) {
	svc := fakeService(t,
		seedProject("shop", "main", "https://github.com/acme/shop", 42),
		seedProductionEnv("shop", "web"),
		seedPRPreviewEnv("shop", "web", "renovate/next-15.x"),
		seedBuild(githubBuild("b1", "renovate/next-15.x", "succeeded", nil)),
	)
	rep := &fakeStatusReporter{}
	verdicts := &fakeDeployVerdicts{rows: map[string][]db.DeployVerdict{"b1": {{Build: "b1", State: "healthy"}}}}
	p := &Poller{Svc: svc, CommitStatuses: rep, DeployVerdicts: verdicts}
	syncOnce(t, p)
	if got := deployCheckPosts(rep.snapshot()); len(got) != 0 {
		t.Fatalf("posted over a decided verdict: %+v", got)
	}
}

func TestDesiredDeployCheck_SkipsNonBump(t *testing.T) {
	svc := fakeService(t,
		seedProject("shop", "main", "https://github.com/acme/shop", 42),
		seedProductionEnv("shop", "web"),
		seedPRPreviewEnv("shop", "web", "feature/x"),
		seedBuild(githubBuild("b1", "feature/x", "succeeded", nil)),
	)
	rep := &fakeStatusReporter{}
	p := &Poller{Svc: svc, CommitStatuses: rep, DeployVerdicts: &fakeDeployVerdicts{}}
	syncOnce(t, p)
	if got := deployCheckPosts(rep.snapshot()); len(got) != 0 {
		t.Fatalf("posted for a non-bump branch: %+v", got)
	}
}

func TestDesiredDeployCheck_DecidedStamp(t *testing.T) {
	for state, want := range map[string]string{
		"healthy": "decided", "inconclusive": "decided", "regressed": "decided",
		"watching": "posted", "baseline": "posted",
	} {
		t.Run(state, func(t *testing.T) {
			svc := fakeService(t,
				seedProject("shop", "main", "https://github.com/acme/shop", 42),
				seedProductionEnv("shop", "web"),
				seedPRPreviewEnv("shop", "web", "renovate/next-15.x"),
				seedBuild(githubBuild("b1", "renovate/next-15.x", "succeeded", nil)),
			)
			rep := &fakeStatusReporter{}
			verdicts := &fakeDeployVerdicts{rows: map[string][]db.DeployVerdict{"b1": {{Build: "b1", State: state}}}}
			p := &Poller{Svc: svc, CommitStatuses: rep, DeployVerdicts: verdicts}
			syncOnce(t, p)
			b, _ := svc.Kube.GetKusoBuild(context.Background(), "kuso", "b1")
			if got := b.Annotations[annDeployCheckPending]; got != want {
				t.Errorf("annotation = %q, want %q", got, want)
			}
			posts := deployCheckPosts(rep.snapshot())
			if wantPost := want == "posted"; (len(posts) == 1 && posts[0].State == "pending") != wantPost {
				t.Errorf("deploy check posts = %+v, want pending posted: %v", posts, wantPost)
			}
		})
	}
}
