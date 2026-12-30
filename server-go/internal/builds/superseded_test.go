package builds

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// lineage is a GitHub whose commits sit on one line: commits[i] is the
// parent of commits[i+1]. Short SHAs resolve like on the compare API.
type lineage struct {
	head    string
	commits []string
	err     error
}

func (l *lineage) CheckRepoAccess(context.Context, int64, string, string) error { return nil }
func (l *lineage) ResolveBranchSHA(context.Context, int64, string, string, string) (string, error) {
	return l.head, l.err
}
func (l *lineage) at(c string) int {
	for i := range l.commits {
		if strings.HasPrefix(l.commits[i], c) {
			return i
		}
	}
	return -1
}
func (l *lineage) CommitOnBranch(_ context.Context, _ int64, _, _, branch, sha string) (bool, error) {
	b, s := l.at(branch), l.at(sha)
	return b >= 0 && s >= 0 && s <= b, nil
}

// CON-08: a late or redelivered push must not build over a newer commit of
// the same branch, and nothing else may be dropped.
func TestCreate_LatePushDoesNotReplaceNewerCommit(t *testing.T) {
	t.Parallel()
	older, newer := strings.Repeat("a", 40), strings.Repeat("b", 40)
	line := []string{older, newer}
	built := func(phase string) *kube.KusoBuild {
		return &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-new", Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "alpha-web", LabelBuildState: "done"},
				Annotations: map[string]string{annPhase: phase,
					annTriggeredAt: time.Now().UTC().Format(time.RFC3339Nano)}},
			Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Ref: newer, Branch: "main", Done: true},
		}
	}
	liveEnv := func(tag string) seed {
		return typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "production"}},
			Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production", Branch: "main",
				Image: &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: tag}},
		})
	}
	push := CreateBuildRequest{Branch: "main", Ref: older, TriggeredBy: "webhook"}
	with := func(mut func(*CreateBuildRequest)) CreateBuildRequest { r := push; mut(&r); return r }
	cases := []struct {
		name string
		gh   *lineage
		seed seed
		req  CreateBuildRequest
		skip bool
	}{
		{"newer commit built", &lineage{head: newer, commits: line}, seedBuild(built("succeeded")), push, true},
		{"newer commit building", &lineage{head: newer, commits: line}, seedBuild(built("running")), push, true},
		{"newer commit live, its build swept", &lineage{head: newer, commits: line}, liveEnv(newer[:12] + "-x1"), push, true},
		{"newer commit failed", &lineage{head: newer, commits: line}, seedBuild(built("failed")), push, false},
		{"newer push built nothing here (watch paths)", &lineage{head: newer, commits: line}, liveEnv(strings.Repeat("c", 12)), push, false},
		{"branch moved back to this commit", &lineage{head: older, commits: line}, seedBuild(built("succeeded")), push, false},
		{"force push", &lineage{head: newer, commits: line}, seedBuild(built("succeeded")), with(func(r *CreateBuildRequest) { r.Forced = true }), false},
		{"unrelated histories", &lineage{head: newer, commits: []string{newer}}, seedBuild(built("succeeded")), push, false},
		{"GitHub unreachable", &lineage{err: errors.New("502"), commits: line}, seedBuild(built("succeeded")), push, false},
		{"someone rebuilds the old commit", &lineage{head: newer, commits: line}, seedBuild(built("succeeded")), with(func(r *CreateBuildRequest) { r.TriggeredBy = "user" }), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 42), seedService("alpha", "web"), tc.seed)
			s.RepoAccess = tc.gh
			_, err := s.Create(context.Background(), "alpha", "web", tc.req)
			if tc.skip && !errors.Is(err, ErrConflict) {
				t.Errorf("err = %v, want the older push refused", err)
			}
			if !tc.skip && err != nil {
				t.Errorf("err = %v, want a build", err)
			}
		})
	}
}

// lineRemote is a git host reached without the GitHub App; its commits sit
// on one line like lineage's.
type lineRemote struct {
	lineage
	noAPI bool
}

func (r *lineRemote) HeadSHA(context.Context, string, string, string) (string, error) {
	return r.head, r.err
}

func (r *lineRemote) IsAncestor(_ context.Context, _, _, _, ancestor, descendant string) (bool, error) {
	if r.noAPI {
		return false, errors.New("no API")
	}
	return r.CommitOnBranch(context.Background(), 0, "", "", descendant, ancestor)
}

// deploy-1: the same late push through a deploy hook, where no GitHub App
// can be asked.
func TestCreate_LatePushOnDeployHookDoesNotReplaceNewerCommit(t *testing.T) {
	t.Parallel()
	older, newer, head := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	line := []string{older, newer, head}
	built := func(phase string) seed {
		return seedBuild(&kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-new", Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "alpha-web", LabelBuildState: "done"},
				Annotations: map[string]string{annPhase: phase,
					annTriggeredAt: time.Now().UTC().Format(time.RFC3339Nano)}},
			Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Ref: newer, Branch: "main", Done: true},
		})
	}
	cases := []struct {
		name   string
		remote *lineRemote
		seed   seed
		skip   bool
	}{
		{"the head is built", &lineRemote{lineage: lineage{head: newer, commits: line}, noAPI: true}, built("succeeded"), true},
		{"a newer commit is built, the head is not", &lineRemote{lineage: lineage{head: head, commits: line}}, built("succeeded"), true},
		{"the same, on a host with no API", &lineRemote{lineage: lineage{head: head, commits: line}, noAPI: true}, built("succeeded"), false},
		{"the newer build failed", &lineRemote{lineage: lineage{head: newer, commits: line}}, built("failed"), false},
		{"the branch moved back to this commit", &lineRemote{lineage: lineage{head: older, commits: line}}, built("succeeded"), false},
		{"the built commit is not a descendant", &lineRemote{lineage: lineage{head: head, commits: []string{newer, older, head}}}, built("succeeded"), false},
		{"the remote does not answer", &lineRemote{lineage: lineage{err: errors.New("502"), commits: line}}, built("succeeded"), false},
	}
	for _, repo := range []string{"https://gitlab.com/example/alpha", "https://github.com/example/alpha"} {
		for _, tc := range cases {
			t.Run(repo+"/"+tc.name, func(t *testing.T) {
				s := fakeService(t, seedProject("alpha", "main", repo, 0), seedServiceRepo("alpha", "web", repo), tc.seed)
				s.Remote = tc.remote
				_, err := s.Create(context.Background(), "alpha", "web", CreateBuildRequest{Branch: "main", Ref: older, TriggeredBy: "webhook"})
				if tc.skip && !errors.Is(err, ErrConflict) {
					t.Errorf("err = %v, want the older push refused", err)
				}
				if !tc.skip && err != nil {
					t.Errorf("err = %v, want a build", err)
				}
			})
		}
	}
}

// ops-1: `git push -f` back to a commit that was already built.
func TestCreate_PushBackToBuiltCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	shaA, shaB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	start := time.Now().Add(-time.Hour).UTC()
	build := func(sha, phase string, age int) seed {
		b := &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: buildCRName("alpha", "web", sha), Namespace: "kuso",
				Labels:      map[string]string{kube.LabelProject: "alpha", kube.LabelService: "alpha-web"},
				Annotations: map[string]string{annPhase: phase, annTriggeredAt: start.Add(time.Duration(age) * time.Minute).Format(time.RFC3339Nano)}},
			Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Ref: sha, Branch: "main",
				Image: &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: sha[:12]}},
		}
		if phase != "running" {
			b.Labels[LabelBuildState], b.Spec.Done = BuildStateDone, true
		}
		return seedBuild(b)
	}
	const env = "alpha-web-production"
	setup := func(t *testing.T, live, head, phaseA, phaseB string, tags ...string) *Service {
		s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 42), seedService("alpha", "web"),
			build(shaA, phaseA, 0), build(shaB, phaseB, 5),
			typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
				ObjectMeta: metav1.ObjectMeta{Name: env, Namespace: "kuso",
					Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "production"}},
				Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production", Branch: "main",
					Image: &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: live[:12]}},
			}))
		s.RepoAccess = &lineage{head: head, commits: []string{shaA, shaB}}
		reg := &fakeDeleter{digests: map[string]string{}}
		for _, tag := range tags {
			reg.digests["alpha/web:"+tag] = "sha256:" + tag
		}
		s.Images = reg
		return s
	}
	push := func(s *Service, sha string) (CreateOutcome, error) {
		return s.CreateWithOutcome(ctx, "alpha", "web", CreateBuildRequest{Branch: "main", Ref: sha, Forced: true, TriggeredBy: "webhook", TriggeredByUser: "sam"})
	}
	liveTag := func(t *testing.T, s *Service) string {
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", env)
		if err != nil {
			t.Fatal(err)
		}
		return e.Spec.Image.Tag
	}

	t.Run("redeploys the image, once", func(t *testing.T) {
		s := setup(t, shaB, shaA, "succeeded", "succeeded", shaA[:12], shaB[:12])
		out, err := push(s, shaA)
		if err != nil || !out.Existing || liveTag(t, s) != shaA[:12] {
			t.Fatalf("existing=%v err=%v live=%s, want A's image live", out.Existing, err, liveTag(t, s))
		}
		// Someone then chooses B by hand; the same push again must not undo it.
		if _, err := s.Rollback(ctx, "alpha", "web", "production", buildCRName("alpha", "web", shaB), RollbackOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := push(s, shaA); !errors.Is(err, ErrConflict) || liveTag(t, s) != shaB[:12] {
			t.Errorf("redelivery: err=%v live=%s, want it ignored", err, liveTag(t, s))
		}
	})
	t.Run("image gone builds again, once", func(t *testing.T) {
		s := setup(t, shaB, shaA, "succeeded", "succeeded", shaB[:12])
		out, err := push(s, shaA)
		if err != nil || out.Existing || out.Build.Name == buildCRName("alpha", "web", shaA) || out.Build.Spec.Image.Tag == shaA[:12] {
			t.Fatalf("out=%+v err=%v, want a build under its own name and tag", out, err)
		}
		if _, err := push(s, shaA); !errors.Is(err, ErrConflict) {
			t.Errorf("duplicate push while it builds: err=%v, want ErrConflict", err)
		}
	})
	t.Run("failed build is built again", func(t *testing.T) {
		if out, err := push(setup(t, shaB, shaA, "failed", "succeeded", shaB[:12]), shaA); err != nil || out.Existing {
			t.Errorf("out=%+v err=%v, want a new build", out, err)
		}
	})
	t.Run("a build of the abandoned commit no longer deploys", func(t *testing.T) {
		s := setup(t, shaA, shaA, "succeeded", "running", shaA[:12])
		if _, err := push(s, shaA); err != nil {
			t.Fatal(err)
		}
		b, _ := s.Kube.GetKusoBuild(ctx, "kuso", buildCRName("alpha", "web", shaB))
		if _, err := (&Poller{Svc: s}).promoteImageCount(ctx, "kuso", b); err != nil || liveTag(t, s) != shaA[:12] {
			t.Errorf("err=%v live=%s, want A still live", err, liveTag(t, s))
		}
	})
	t.Run("late delivery changes nothing", func(t *testing.T) {
		s := setup(t, shaB, shaB, "succeeded", "succeeded", shaA[:12], shaB[:12])
		if _, err := push(s, shaA); !errors.Is(err, ErrConflict) || liveTag(t, s) != shaB[:12] {
			t.Errorf("err=%v live=%s, want the late push ignored", err, liveTag(t, s))
		}
	})
	t.Run("redelivery does not undo a chosen older commit", func(t *testing.T) {
		s := setup(t, shaA, shaB, "succeeded", "succeeded", shaA[:12], shaB[:12])
		if out, err := s.CreateWithOutcome(ctx, "alpha", "web", CreateBuildRequest{Branch: "main", Ref: shaA, TriggeredBy: "user"}); err != nil || out.Existing {
			t.Fatalf("out=%+v err=%v, want a build of A", out, err)
		}
		if _, err := push(s, shaB); !errors.Is(err, ErrConflict) || liveTag(t, s) != shaA[:12] {
			t.Errorf("err=%v live=%s, want A still live", err, liveTag(t, s))
		}
		// The branch really moving is another matter.
		s.RepoAccess = &lineage{head: shaA, commits: []string{shaA, shaB}}
		if _, err := push(s, shaA); err != nil {
			t.Errorf("push back to A: %v", err)
		}
	})
	t.Run("unknown branch head is a failure, not a success", func(t *testing.T) {
		s := setup(t, shaB, "", "succeeded", "succeeded", shaA[:12], shaB[:12])
		if _, err := push(s, shaA); err == nil || errors.Is(err, ErrConflict) || liveTag(t, s) != shaB[:12] {
			t.Errorf("err=%v live=%s, want an error the delivery can be retried on", err, liveTag(t, s))
		}
	})
}
